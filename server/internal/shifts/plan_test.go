package shifts_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/shifts"
)

// The staff pages' standing plans (docs/WEB-LIVE-REPORTS.md, stage S).

func (c *cafe) planPath(branch uuid.UUID, shift string) string {
	return "/manage/branches/" + branch.String() + "/shifts/2026-12-10/" + shift
}

// planBody gives tables to waiters: table number → waiter.
func (c *cafe) planBody(start, end string, to map[int]*actor.Actor, allDay ...*actor.Actor) map[string]any {
	tables := map[string]any{}
	for n, w := range to {
		table := c.table[n]
		if n == 7 {
			table = c.off
		}
		tables[table.String()] = w.StaffID
	}
	ids := []uuid.UUID{}
	for _, w := range allDay {
		ids = append(ids, w.StaffID)
	}
	return map[string]any{"start": start, "end": end, "assignments": tables, "all_day": ids, "only_day": false}
}

func (c *cafe) savePlan(who *actor.Actor, shift string, body map[string]any, status int) shifts.ShiftPlan {
	c.t.Helper()
	var p shifts.ShiftPlan
	a := c.must(who, "PUT", c.planPath(c.bole, shift), body, status)
	if status == 200 {
		a.decode(&p)
	}
	return p
}

func (c *cafe) readPlan(shift string) shifts.ShiftPlan {
	c.t.Helper()
	var p shifts.ShiftPlan
	c.must(c.sara, "GET", c.planPath(c.bole, shift), nil, 200).decode(&p)
	return p
}

// tablesOfPlan is the plan's tables, as "number:waiter's login", by number.
func (c *cafe) tablesOfPlan(p shifts.ShiftPlan) []string {
	c.t.Helper()
	var list shifts.Shift
	for table, waiter := range p.Assignments {
		list.Assignments = append(list.Assignments, shifts.Assignment{TableID: table, StaffID: waiter})
	}
	out := c.tablesOf(list)
	slices.Sort(out)
	return out
}

// current is the open shift's name and tables; "" when none is open.
func (c *cafe) current() (string, []string) {
	c.t.Helper()
	var cur shifts.CurrentShift
	c.must(c.sara, "GET", "/branches/"+c.bole.String()+"/shifts/current", nil, 200).decode(&cur)
	if cur.Shift == nil {
		return "", nil
	}
	out := c.tablesOf(*cur.Shift)
	slices.Sort(out)
	return cur.Shift.Name, out
}

// at sets the clock to a time of day in Addis, on the day given.
func (c *cafe) at(day int, hhmm string) {
	c.t.Helper()
	t, err := time.ParseInLocation("15:04", hhmm, clock.CafeZone)
	if err != nil {
		c.t.Fatal(err)
	}
	c.clock.Set(time.Date(2026, 12, day, t.Hour(), t.Minute(), 0, 0, clock.CafeZone))
}

func (c *cafe) follow() {
	c.t.Helper()
	if err := c.rota.FollowPlans(context.Background()); err != nil {
		c.t.Fatal(err)
	}
}

func TestAStandingPlan(t *testing.T) {
	c := newCafe(t)
	// Never saved: the default hours, no tables, and nothing written.
	morning := c.readPlan("morning")
	if morning.Start != "07:00" || morning.End != "15:00" || len(morning.Assignments) != 0 || morning.Since != nil || morning.SavedBy != nil {
		t.Fatalf("an unsaved plan: %+v", morning)
	}
	if after := c.readPlan("afternoon"); after.Start != "15:00" || after.End != "23:00" {
		t.Fatalf("the afternoon's default hours: %+v", after)
	}
	if log := c.log(); len(log) != 0 {
		t.Fatalf("reading wrote %v", actions(log))
	}

	saved := c.savePlan(c.sara, "morning", c.planBody("06:30", "14:00", map[int]*actor.Actor{1: c.dawit, 2: c.dawit, 3: c.abel}), 200)
	if saved.Start != "06:30" || saved.End != "14:00" || saved.Shift != "morning" || saved.Date != "2026-12-10" {
		t.Fatalf("saved: %+v", saved)
	}
	if got := c.tablesOfPlan(saved); !slices.Equal(got, []string{"1:1042", "2:1042", "3:1043"}) {
		t.Fatalf("tables: %v", got)
	}
	if saved.Since == nil || *saved.Since != "2026-12-10" || saved.SavedBy == nil || *saved.SavedBy != "Sara Haile" {
		t.Fatalf("who and when: %+v", saved)
	}
	// The same plan on any day: it repeats.
	var other shifts.ShiftPlan
	c.must(c.sara, "GET", "/manage/branches/"+c.bole.String()+"/shifts/2027-01-05/morning", nil, 200).decode(&other)
	if other.Date != "2027-01-05" || other.Start != "06:30" || len(other.Assignments) != 3 {
		t.Fatalf("another day: %+v", other)
	}

	log := c.log()
	if !slices.Equal(actions(log), []string{"shift_plan.saved"}) || log[0].By != c.sara.StaffID || log[0].Thing != c.bole {
		t.Fatalf("the log: %+v", log)
	}
	if d := log[0].Details; d["shift"].(map[string]any)["to"] != "morning" || d["start"].(map[string]any)["to"] != "06:30" {
		t.Fatalf("details: %v", d)
	}
	// Saving the same again writes nothing.
	c.savePlan(c.sara, "morning", c.planBody("06:30", "14:00", map[int]*actor.Actor{1: c.dawit, 2: c.dawit, 3: c.abel}), 200)
	if n := len(c.log()); n != 1 {
		t.Fatalf("the same plan saved again: %d entries", n)
	}

	// A waiter switched off since is no longer offered.
	c.exec(`UPDATE staff SET active = false WHERE id = $1`, c.abel.StaffID)
	if got := c.tablesOfPlan(c.readPlan("morning")); !slices.Equal(got, []string{"1:1042", "2:1042"}) {
		t.Fatalf("after Abel was switched off: %v", got)
	}
}

func TestPlansAreChecked(t *testing.T) {
	c := newCafe(t)
	fields := func(body map[string]any) map[string]string {
		t.Helper()
		a := c.must(c.sara, "PUT", c.planPath(c.bole, "morning"), body, 422)
		return a.fields()
	}
	if f := fields(c.planBody("7:00", "25:00", nil)); f["start"] != "invalid" || f["end"] != "invalid" {
		t.Fatalf("times: %v", f)
	}
	if f := fields(c.planBody("15:00", "07:00", nil)); f["end"] != "not_after_start" {
		t.Fatalf("an end before the start: %v", f)
	}
	body := c.planBody("07:00", "15:00", nil)
	body["only_day"] = true
	if f := fields(body); f["only_day"] != "not_supported" {
		t.Fatalf("only_day: %v", f)
	}
	body = c.planBody("07:00", "15:00", map[int]*actor.Actor{7: c.dawit, 1: c.tigist, 2: c.sara}, c.meron)
	body["assignments"].(map[string]any)[c.piassaTable.String()] = c.hana.StaffID
	f := fields(body)
	want := map[string]string{
		"assignments." + c.off.String():         "not_found",
		"assignments." + c.piassaTable.String(): "not_found",
		"assignments." + c.table[1].String():    "not_found",
		"assignments." + c.table[2].String():    "not_a_waiter",
		"all_day.0":                             "not_found",
	}
	for k, v := range want {
		if f[k] != v {
			t.Fatalf("%s: %q, want %q (all: %v)", k, f[k], v, f)
		}
	}
	// Hours that meet the other plan's, once it is saved.
	c.savePlan(c.sara, "afternoon", c.planBody("14:00", "22:00", nil), 200)
	if f := fields(c.planBody("07:00", "15:00", nil)); f["start"] != "overlaps" {
		t.Fatalf("overlapping: %v", f)
	}
	c.savePlan(c.sara, "morning", c.planBody("07:00", "14:00", nil), 200)
	if n := len(c.log()); n != 2 {
		t.Fatalf("refused saves wrote to the log: %d entries", n)
	}
}

// A waiter who works all day has the same tables in both shifts, as the
// pages work it out (staff/src/lib/allDay.ts).
func TestWorkingAllDay(t *testing.T) {
	c := newCafe(t)
	c.savePlan(c.sara, "morning", c.planBody("07:00", "15:00", map[int]*actor.Actor{1: c.dawit, 2: c.dawit, 3: c.abel}, c.dawit), 200)
	after := c.readPlan("afternoon")
	if got := c.tablesOfPlan(after); !slices.Equal(got, []string{"1:1042", "2:1042"}) || !slices.Equal(after.AllDay, []uuid.UUID{c.dawit.StaffID}) {
		t.Fatalf("the afternoon: %v %v", got, after.AllDay)
	}
	if after.Since == nil || after.Start != "15:00" {
		t.Fatalf("the afternoon was saved with its default hours: %+v", after)
	}
	// The afternoon gives Abel table 4; Dawit keeps his.
	c.savePlan(c.sara, "afternoon", c.planBody("15:00", "23:00", map[int]*actor.Actor{1: c.dawit, 2: c.dawit, 4: c.abel}, c.dawit), 200)
	if got := c.tablesOfPlan(c.readPlan("morning")); !slices.Equal(got, []string{"1:1042", "2:1042", "3:1043"}) {
		t.Fatalf("the morning after the afternoon: %v", got)
	}
	// Dawit no longer works all day: he keeps only the morning's tables.
	c.savePlan(c.sara, "morning", c.planBody("07:00", "15:00", map[int]*actor.Actor{1: c.dawit, 3: c.abel}), 200)
	if got := c.tablesOfPlan(c.readPlan("afternoon")); !slices.Equal(got, []string{"4:1043"}) {
		t.Fatalf("the afternoon once Dawit is not all day: %v", got)
	}
}

// A waiter who worked all day and was switched off, moved to another branch or
// made a manager is no longer offered, as with their tables: the page sends
// back what it was given, and that must save (19 December 2026).
func TestAnAllDayWaiterWhoIsGone(t *testing.T) {
	for name, gone := range map[string]string{
		"switched off": `UPDATE staff SET active = false WHERE id = $1`,
		"moved":        `UPDATE staff SET branch_id = (SELECT id FROM branches WHERE name = 'Piassa') WHERE id = $1`,
		"a manager":    `UPDATE staff SET role = 'manager' WHERE id = $1`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newCafe(t)
			c.savePlan(c.sara, "morning", c.planBody("07:00", "15:00", map[int]*actor.Actor{1: c.dawit, 2: c.abel}, c.dawit, c.abel), 200)
			c.exec(gone, c.dawit.StaffID)
			for _, shift := range []string{"morning", "afternoon"} {
				p := c.readPlan(shift)
				if !slices.Equal(p.AllDay, []uuid.UUID{c.abel.StaffID}) {
					t.Errorf("%s: all day %v, want only Abel", shift, p.AllDay)
				}
				// As the page does: what it read, with one more table for Abel.
				p.Assignments[c.table[3]] = c.abel.StaffID
				c.savePlan(c.sara, shift, map[string]any{
					"start": p.Start, "end": p.End, "assignments": p.Assignments, "all_day": p.AllDay, "only_day": false,
				}, 200)
				if got := c.tablesOfPlan(c.readPlan(shift)); !slices.Equal(got, []string{"2:1043", "3:1043"}) {
					t.Errorf("%s: %v", shift, got)
				}
			}
		})
	}
}

// The waiter app follows the open shift; the server opens and closes it as
// the plans say.
func TestTheClockFollowsThePlans(t *testing.T) {
	c := newCafe(t)
	c.savePlan(c.sara, "morning", c.planBody("07:00", "15:00", map[int]*actor.Actor{1: c.dawit, 2: c.abel}), 200)
	c.savePlan(c.sara, "afternoon", c.planBody("15:00", "23:00", map[int]*actor.Actor{1: c.abel}), 200)
	c.live.branches()
	start := len(c.log())

	c.at(11, "06:59")
	c.follow()
	if name, _ := c.current(); name != "" || len(c.log()) != start {
		t.Fatalf("before the morning: %q", name)
	}
	c.at(11, "07:00")
	c.follow()
	if name, tables := c.current(); name != "Morning" || !slices.Equal(tables, []string{"1:1042", "2:1043"}) {
		t.Fatalf("the morning: %q %v", name, tables)
	}
	got := actions(c.log()[start:])
	if !slices.Equal(got, []string{"shift.created", "shift.opened", "shift.assignments_set"}) {
		t.Fatalf("logged: %v", got)
	}
	for _, e := range c.log()[start:] {
		if e.By != c.sara.StaffID {
			t.Fatalf("%s by %s, want the manager who saved the plan", e.Action, e.By)
		}
	}
	if told := c.live.branches(); len(told) != 1 || told[0] != c.bole {
		t.Fatalf("live service told: %v", told)
	}
	// Again in the same minute: nothing.
	n := len(c.log())
	c.follow()
	if len(c.log()) != n {
		t.Fatal("following twice changed something")
	}

	// Saving the open shift's plan gives it the new tables at once.
	c.savePlan(c.sara, "morning", c.planBody("07:00", "15:00", map[int]*actor.Actor{1: c.dawit, 3: c.abel}), 200)
	if _, tables := c.current(); !slices.Equal(tables, []string{"1:1042", "3:1043"}) {
		t.Fatalf("the open shift after the plan changed: %v", tables)
	}

	c.at(11, "15:00")
	c.follow()
	if name, tables := c.current(); name != "Afternoon" || !slices.Equal(tables, []string{"1:1043"}) {
		t.Fatalf("the afternoon: %q %v", name, tables)
	}
	// A manager closes the afternoon early: it is not opened again that day.
	var cur shifts.CurrentShift
	c.must(c.sara, "GET", "/branches/"+c.bole.String()+"/shifts/current", nil, 200).decode(&cur)
	c.must(c.sara, "POST", "/shifts/"+cur.Shift.ID.String()+"/close", nil, 200)
	c.at(11, "16:00")
	c.follow()
	if name, _ := c.current(); name != "" {
		t.Fatalf("closed early, then: %q", name)
	}
	c.at(11, "23:00")
	c.follow()
	// The next morning opens again.
	c.at(12, "07:30")
	c.follow()
	if name, tables := c.current(); name != "Morning" || !slices.Equal(tables, []string{"1:1042", "3:1043"}) {
		t.Fatalf("the next morning: %q %v", name, tables)
	}
	// At its end it closes, and nothing opens until the afternoon starts.
	c.savePlan(c.sara, "afternoon", c.planBody("16:00", "23:00", map[int]*actor.Actor{1: c.abel}), 200)
	c.at(12, "15:30")
	c.follow()
	if name, _ := c.current(); name != "" {
		t.Fatalf("between the shifts: %q", name)
	}
}

// A branch with no plan is never touched: its manager's own shifts stay.
func TestNoPlanNoClock(t *testing.T) {
	c := newCafe(t)
	evening := c.plan(c.sara, c.bole, "Evening")
	c.must(c.sara, "POST", "/shifts/"+evening.ID.String()+"/open", nil, 200)
	c.at(11, "08:00")
	c.follow()
	if name, _ := c.current(); name != "Evening" {
		t.Fatalf("a manager's shift with no plan: %q", name)
	}
}

func TestWhoReachesThePlans(t *testing.T) {
	c := newCafe(t)
	bole := c.planPath(c.bole, "morning")
	body := c.planBody("07:00", "15:00", nil)
	// Another branch's manager finds nothing, before the body is read.
	c.must(c.meron, "GET", bole, nil, 404)
	c.must(c.meron, "PUT", bole, map[string]any{"start": 1}, 404)
	// A waiter may not.
	c.must(c.dawit, "GET", bole, nil, 403)
	c.must(c.dawit, "PUT", bole, body, 403)
	// The owner reaches every branch.
	c.must(c.owner, "GET", bole, nil, 200)
	c.must(c.owner, "PUT", c.planPath(c.piassa, "afternoon"), body, 200)
	// No such shift, or not a day.
	c.must(c.sara, "GET", c.planPath(c.bole, "evening"), nil, 404)
	c.must(c.sara, "GET", "/manage/branches/"+c.bole.String()+"/shifts/tomorrow/morning", nil, 400)
}
