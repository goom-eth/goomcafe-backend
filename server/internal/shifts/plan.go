package shifts

// The staff pages' standing plans (docs/WEB-LIVE-REPORTS.md, stage S).
//
//	GET /api/v1/manage/branches/{branch_id}/shifts/{date}/{shift}  manager  a shift's standing plan
//	PUT /api/v1/manage/branches/{branch_id}/shifts/{date}/{shift}  manager  save it
//
// A branch has one standing plan for the morning and one for the afternoon:
// their hours, which waiter has which tables, and the waiters who work all
// day (the same tables in both). A plan repeats every day until it is saved
// again; {date} is only what the pages send.
//
// The waiter app knows nothing of plans: it reads the open shift. So the
// server follows the plans by the clock (FollowPlans, a job every minute): at
// a plan's start it opens a shift for it with the plan's tables, and at its
// end it closes it. A shift a manager closed early is not opened again that
// day. A branch with no plan saved is never touched.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/shifts/shiftsdb"
)

// The plans, as the database and the contract name them.
const (
	planMorning   = "morning"
	planAfternoon = "afternoon"
)

// The audit action of a saved plan. It is in the contract.
const (
	actionPlanSaved = "shift_plan.saved"
	thingBranch     = "branch"
)

// FollowEvery is how often the server follows the plans.
const FollowEvery = time.Minute

// planNames are the names of the shifts opened for the plans.
var planNames = map[string]string{planMorning: "Morning", planAfternoon: "Afternoon"}

// defaultHours are a plan's hours until it is saved.
var defaultHours = map[string][2]int16{
	planMorning:   {7 * 60, 15 * 60},
	planAfternoon: {15 * 60, 23 * 60},
}

var (
	clockTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
	dayInPath = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

func otherPlan(shift string) string {
	if shift == planMorning {
		return planAfternoon
	}
	return planMorning
}

func hhmm(minute int16) string { return fmt.Sprintf("%02d:%02d", minute/60, minute%60) }

func minuteOf(s string) int16 {
	h, _ := strconv.Atoi(s[:2])
	m, _ := strconv.Atoi(s[3:])
	return int16(h*60 + m)
}

// RegisterManage adds the staff pages' routes of the shifts.
func (s *Shifts) RegisterManage(api *access.Router) {
	api.Get(access.Manager, "/manage/branches/{branch_id}/shifts/{date}/{shift}", s.getPlan)
	api.Put(access.Manager, "/manage/branches/{branch_id}/shifts/{date}/{shift}", s.savePlan)
}

// ShiftPlan matches the ManageShiftPlan schema in contract/openapi.yaml.
type ShiftPlan struct {
	Date  string `json:"date"`
	Shift string `json:"shift"`
	Start string `json:"start"`
	End   string `json:"end"`
	// Table to waiter.
	Assignments map[uuid.UUID]uuid.UUID `json:"assignments"`
	AllDay      []uuid.UUID             `json:"all_day"`
	OnlyDay     bool                    `json:"only_day"`
	// The day it was saved, Addis; null when never saved.
	Since   *string    `json:"since"`
	SavedBy *string    `json:"saved_by"`
	SavedAt *time.Time `json:"saved_at"`
}

// plan is a standing plan as the server keeps it. A plan never saved has
// the default hours and no tables.
type plan struct {
	shift      string
	start, end int16
	// Table to waiter, only the tables and waiters still switched on.
	tables map[uuid.UUID]uuid.UUID
	// The tables, by number.
	order  []uuid.UUID
	allDay []uuid.UUID
	saved  *shiftsdb.GetPlanRow
}

func readPlan(ctx context.Context, q *shiftsdb.Queries, branch uuid.UUID, shift string) (plan, error) {
	hours := defaultHours[shift]
	p := plan{shift: shift, start: hours[0], end: hours[1], tables: map[uuid.UUID]uuid.UUID{}, allDay: []uuid.UUID{}}
	row, err := q.GetPlan(ctx, shiftsdb.GetPlanParams{BranchID: branch, Shift: shift})
	if db.IsNoRows(err) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.start, p.end, p.allDay, p.saved = row.StartMinute, row.EndMinute, row.AllDay, &row
	list, err := q.ListPlanTables(ctx, shiftsdb.ListPlanTablesParams{BranchID: branch, Shift: shift})
	for _, t := range list {
		p.tables[t.TableID] = t.StaffID
		p.order = append(p.order, t.TableID)
	}
	return p, err
}

func (p plan) answer(date string) ShiftPlan {
	out := ShiftPlan{
		Date: date, Shift: p.shift, Start: hhmm(p.start), End: hhmm(p.end),
		Assignments: p.tables, AllDay: p.allDay,
	}
	if p.saved != nil {
		since := p.saved.SavedAt.In(clock.CafeZone).Format(time.DateOnly)
		out.Since, out.SavedBy, out.SavedAt = &since, &p.saved.SavedByName, &p.saved.SavedAt
	}
	return out
}

// lists is the plan's tables and their waiters, by table number.
func (p plan) lists() (tables, staff []uuid.UUID) {
	for _, t := range p.order {
		tables = append(tables, t)
		staff = append(staff, p.tables[t])
	}
	return tables, staff
}

// planPath is the branch, the day and the plan of the path. The branch is
// checked first: a caller who may not reach it learns nothing else.
func (s *Shifts) planPath(r *http.Request) (uuid.UUID, string, string, error) {
	branch, err := s.branchFromPath(r)
	if err != nil {
		return uuid.Nil, "", "", err
	}
	date, shift := r.PathValue("date"), r.PathValue("shift")
	if shift != planMorning && shift != planAfternoon {
		return uuid.Nil, "", "", apierr.NotFound("There is no such shift: it is morning or afternoon.")
	}
	if _, err := time.Parse(time.DateOnly, date); err != nil || !dayInPath.MatchString(date) {
		return uuid.Nil, "", "", apierr.BadRequest("The day is a date, YYYY-MM-DD.")
	}
	return branch, date, shift, nil
}

func (s *Shifts) getPlan(w http.ResponseWriter, r *http.Request) error {
	branch, date, shift, err := s.planPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out ShiftPlan
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		p, err := readPlan(ctx, shiftsdb.New(tx), branch, shift)
		out = p.answer(date)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

type planBody struct {
	Start       string            `json:"start"`
	End         string            `json:"end"`
	Assignments map[string]string `json:"assignments"`
	AllDay      []string          `json:"all_day"`
	OnlyDay     bool              `json:"only_day"`
}

// savePlan saves the standing plan of one shift. The waiters who work all
// day get the same tables in the other plan too, and the open shift of
// either plan follows at once.
func (s *Shifts) savePlan(w http.ResponseWriter, r *http.Request) error {
	branch, date, shift, err := s.planPath(r)
	if err != nil {
		return err
	}
	var req planBody
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	v.Match("start", req.Start, clockTime, "a time from 00:00 to 23:59")
	v.Match("end", req.End, clockTime, "a time from 00:00 to 23:59")
	var start, end int16
	if clockTime.MatchString(req.Start) && clockTime.MatchString(req.End) {
		start, end = minuteOf(req.Start), minuteOf(req.End)
		if end <= start {
			v.Add("end", "not_after_start", "The shift ends after it starts, on the same day.")
		}
	}
	if req.OnlyDay {
		v.Add("only_day", "not_supported", "A plan is for every day: a change for one day alone is not kept.")
	}
	if req.Assignments == nil {
		v.Add("assignments", "required", "This field is required. An empty list gives no table a waiter.")
	}
	// The tables in a fixed order, so that the same plan is written the same way.
	keys := make([]string, 0, len(req.Assignments))
	for k := range req.Assignments {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	tables := make([]uuid.UUID, len(keys))
	staff := make([]uuid.UUID, len(keys))
	for i, k := range keys {
		tables[i] = v.ID("assignments", k, "a table")
		staff[i] = v.ID("assignments."+k, req.Assignments[k], "a waiter")
	}
	allDay := make([]uuid.UUID, 0, len(req.AllDay))
	for i, id := range req.AllDay {
		if one := v.ID(fmt.Sprintf("all_day.%d", i), id, "a waiter"); one != uuid.Nil && !slices.Contains(allDay, one) {
			allDay = append(allDay, one)
		}
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	var out ShiftPlan
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := shiftsdb.New(tx)
		if err := q.LockBranchPlans(ctx, branch); err != nil {
			return err
		}
		problems, err := checkPlan(ctx, q, branch, keys, tables, staff, allDay)
		if err != nil {
			return err
		}
		before, err := readPlan(ctx, q, branch, shift)
		if err != nil {
			return err
		}
		other, err := readPlan(ctx, q, branch, otherPlan(shift))
		if err != nil {
			return err
		}
		mirror := other.saved != nil || len(allDay) > 0
		if mirror && start < other.end && other.start < end {
			problems.Add("start", "overlaps", fmt.Sprintf(
				"The hours meet the other shift's, %s to %s.", hhmm(other.start), hhmm(other.end)))
		}
		if err := problems.Err(); err != nil {
			return err
		}

		now := s.clock.Now()
		after := plan{shift: shift, start: start, end: end, tables: map[uuid.UUID]uuid.UUID{}, allDay: allDay}
		for i, t := range tables {
			after.tables[t] = staff[i]
		}
		after.order = tables
		if err := s.writePlan(ctx, tx, branch, before, after, by, now); err != nil {
			return err
		}
		if mirror {
			if err := s.writePlan(ctx, tx, branch, other, withAllDay(other, after), by, now); err != nil {
				return err
			}
		}
		saved, err := readPlan(ctx, q, branch, shift)
		out = saved.answer(date)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// withAllDay is the other plan after `from` was saved, as the pages work it
// out: a waiter who works all day has the same tables in it; one who no
// longer does keeps only the tables of the plan where that was changed.
func withAllDay(other, from plan) plan {
	out := plan{
		shift: other.shift, start: other.start, end: other.end, saved: other.saved,
		tables: map[uuid.UUID]uuid.UUID{}, allDay: from.allDay,
	}
	gone := func(w uuid.UUID) bool {
		return slices.Contains(other.allDay, w) && !slices.Contains(from.allDay, w)
	}
	for _, t := range other.order {
		if w := other.tables[t]; !slices.Contains(from.allDay, w) && !gone(w) {
			out.tables[t] = w
		}
	}
	for _, t := range from.order {
		if w := from.tables[t]; slices.Contains(from.allDay, w) {
			out.tables[t] = w
		}
	}
	// Both lists are by number; together they are sorted again by ID, which
	// is fixed, and the database orders them by number when read.
	for t := range out.tables {
		out.order = append(out.order, t)
	}
	slices.SortFunc(out.order, compareIDs)
	return out
}

func compareIDs(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) }

// samePlan reports whether nothing would change.
func samePlan(a, b plan) bool {
	if a.saved == nil || a.start != b.start || a.end != b.end || len(a.tables) != len(b.tables) {
		return false
	}
	for t, w := range a.tables {
		if b.tables[t] != w {
			return false
		}
	}
	return sameIDs(a.allDay, b.allDay)
}

// writePlan saves a plan, logs what changed, and gives the plan's open shift
// its new tables at once. A plan that would not change is not written.
func (s *Shifts) writePlan(ctx context.Context, tx db.Tx, branch uuid.UUID, before, after plan, by uuid.UUID, now time.Time) error {
	if samePlan(before, after) {
		return nil
	}
	q := shiftsdb.New(tx)
	err := q.SavePlan(ctx, shiftsdb.SavePlanParams{
		BranchID: branch, Shift: after.shift, StartMinute: after.start, EndMinute: after.end,
		AllDay: after.allDay, SavedBy: by, SavedAt: now,
	})
	if err != nil {
		return err
	}
	if err := q.ClearPlanTables(ctx, shiftsdb.ClearPlanTablesParams{BranchID: branch, Shift: after.shift}); err != nil {
		return err
	}
	tables, staff := after.lists()
	err = q.AddPlanTables(ctx, shiftsdb.AddPlanTablesParams{
		BranchID: branch, Shift: after.shift, TableIds: tables, StaffIds: staff,
	})
	if err != nil {
		return err
	}

	d := audit.Details{}.Change("shift", nil, after.shift)
	if before.saved == nil || before.start != after.start {
		d.Change("start", savedHours(before, before.start), hhmm(after.start))
	}
	if before.saved == nil || before.end != after.end {
		d.Change("end", savedHours(before, before.end), hhmm(after.end))
	}
	for t, w := range after.tables {
		if was, ok := before.tables[t]; !ok || was != w {
			d.Change(t.String(), idOrNil(before.tables, t), w)
		}
	}
	for t, w := range before.tables {
		if _, ok := after.tables[t]; !ok {
			d.Change(t.String(), w, nil)
		}
	}
	if !sameIDs(before.allDay, after.allDay) {
		d.Change("all_day", before.allDay, after.allDay)
	}
	err = s.audit.Record(ctx, tx, audit.Entry{
		Action: actionPlanSaved, ThingType: thingBranch, ThingID: branch, BranchID: branch, Details: d, By: by,
	})
	if err != nil {
		return err
	}

	// The plan's shift, when it is open now, follows at once.
	open, err := q.GetOpenShiftPlan(ctx, branch)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	today, _ := clock.Day(now, 0)
	if open.Plan == nil || *open.Plan != after.shift || open.OpenedAt == nil || open.OpenedAt.Before(today) {
		return nil
	}
	changed, err := s.giveTables(ctx, tx, branch, open.ID, after, by)
	if err != nil || !changed {
		return err
	}
	return s.service.TablesChanged(ctx, tx, branch)
}

func savedHours(p plan, minute int16) any {
	if p.saved == nil {
		return nil
	}
	return hhmm(minute)
}

func idOrNil(m map[uuid.UUID]uuid.UUID, k uuid.UUID) any {
	if w, ok := m[k]; ok {
		return w
	}
	return nil
}

func sameIDs(a, b []uuid.UUID) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.SortFunc(x, compareIDs)
	slices.SortFunc(y, compareIDs)
	return slices.Equal(x, y)
}

// giveTables sets an open shift's assignments to the plan's, leaving out the
// tables and waiters switched off since, and reports whether they changed.
// The caller tells the screens.
func (s *Shifts) giveTables(ctx context.Context, tx db.Tx, branch, shiftID uuid.UUID, p plan, by uuid.UUID) (bool, error) {
	q := shiftsdb.New(tx)
	tables, staff := p.lists()
	// Locked as setAssignments locks them, so that switching one off waits.
	switchedOn, err := q.LockTables(ctx, shiftsdb.LockTablesParams{BranchID: branch, TableIds: tables})
	if err != nil {
		return false, err
	}
	people, err := q.LockStaff(ctx, shiftsdb.LockStaffParams{BranchID: &branch, StaffIds: staff})
	if err != nil {
		return false, err
	}
	waiter := map[uuid.UUID]bool{}
	for _, p := range people {
		waiter[p.ID] = p.Active && p.Role == "waiter"
	}
	var keepT, keepS []uuid.UUID
	for i, t := range tables {
		if slices.Contains(switchedOn, t) && waiter[staff[i]] {
			keepT, keepS = append(keepT, t), append(keepS, staff[i])
		}
	}
	before, err := q.ListAssignments(ctx, []uuid.UUID{shiftID})
	if err != nil {
		return false, err
	}
	if err := q.ClearAssignments(ctx, shiftID); err != nil {
		return false, err
	}
	err = q.AddAssignments(ctx, shiftsdb.AddAssignmentsParams{
		ShiftID: shiftID, BranchID: branch, TableIds: keepT, StaffIds: keepS,
	})
	if err != nil {
		return false, err
	}
	after := make([]Assignment, len(keepT))
	for i := range keepT {
		after[i] = Assignment{TableID: keepT[i], StaffID: keepS[i]}
	}
	d := changes(before, after)
	if len(d) == 0 {
		return false, nil
	}
	err = s.audit.Record(ctx, tx, audit.Entry{
		Action: actionAssignmentsSet, ThingType: thingShift, ThingID: shiftID, BranchID: branch, Details: d, By: by,
	})
	return err == nil, err
}

// checkPlan locks the tables and people named, and returns what is wrong: a
// table that is not of the branch or is switched off; a person who is not of
// the branch, is switched off, or is not a waiter.
func checkPlan(ctx context.Context, q *shiftsdb.Queries, branch uuid.UUID, keys []string, tables, staff, allDay []uuid.UUID) (*valid.Fields, error) {
	var v valid.Fields
	switchedOn, err := q.LockTables(ctx, shiftsdb.LockTablesParams{BranchID: branch, TableIds: tables})
	if err != nil {
		return nil, err
	}
	people, err := q.LockStaff(ctx, shiftsdb.LockStaffParams{BranchID: &branch, StaffIds: append(slices.Clone(staff), allDay...)})
	if err != nil {
		return nil, err
	}
	who := make(map[uuid.UUID]shiftsdb.LockStaffRow, len(people))
	for _, p := range people {
		who[p.ID] = p
	}
	person := func(field string, id uuid.UUID) {
		switch p, ok := who[id]; {
		case !ok || !p.Active:
			v.Add(field, "not_found", "There is no such person in this branch, or they are switched off.")
		case p.Role != "waiter":
			v.Add(field, "not_a_waiter", "Only a waiter has tables.")
		}
	}
	for i, t := range tables {
		if !slices.Contains(switchedOn, t) {
			v.Add("assignments."+keys[i], "not_found", "There is no such table in this branch, or it is switched off.")
			continue
		}
		person("assignments."+keys[i], staff[i])
	}
	for i, id := range allDay {
		person(fmt.Sprintf("all_day.%d", i), id)
	}
	return &v, nil
}

// --- Following the plans by the clock --------------------------------------------

// FollowPlans opens and closes the shifts of every branch with a plan, as
// the plans' hours say. It is a job: safe to run again, and a branch that
// fails does not stop the others.
func (s *Shifts) FollowPlans(ctx context.Context) error {
	branches, err := s.q.BranchesWithPlans(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, b := range branches {
		if err := s.followPlan(ctx, b); err != nil {
			failed = append(failed, fmt.Errorf("branch %s: %w", b, err))
		}
	}
	return errors.Join(failed...)
}

func (s *Shifts) followPlan(ctx context.Context, branch uuid.UUID) error {
	now := s.clock.Now()
	today, _ := clock.Day(now, 0)
	local := now.In(clock.CafeZone)
	minute := int16(local.Hour()*60 + local.Minute())

	return s.db.InTx(ctx, func(tx db.Tx) error {
		q := shiftsdb.New(tx)
		if err := q.LockBranchPlans(ctx, branch); err != nil {
			return err
		}
		plans := map[string]plan{}
		var want *plan
		for _, name := range []string{planMorning, planAfternoon} {
			p, err := readPlan(ctx, q, branch, name)
			if err != nil {
				return err
			}
			plans[name] = p
			if p.saved != nil && p.start <= minute && minute < p.end {
				want = &p
			}
		}

		open, err := q.GetOpenShiftPlan(ctx, branch)
		hasOpen := err == nil
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		openToday := hasOpen && open.OpenedAt != nil && !open.OpenedAt.Before(today)
		if want != nil && hasOpen && open.Plan != nil && *open.Plan == want.shift && openToday {
			return nil
		}
		// A shift opened for the plan today and closed since was closed by a
		// manager: it is not opened again.
		openFor := false
		if want != nil {
			if openFor, err = q.PlanOpenedSince(ctx, shiftsdb.PlanOpenedSinceParams{
				BranchID: branch, Plan: &want.shift, Since: today,
			}); err != nil {
				return err
			}
		}
		changed := false
		if hasOpen && (open.Plan != nil || (want != nil && !openFor)) {
			by := uuid.Nil
			if open.Plan != nil && plans[*open.Plan].saved != nil {
				by = plans[*open.Plan].saved.SavedBy
			} else if want != nil {
				by = want.saved.SavedBy
			}
			if by == uuid.Nil {
				return nil
			}
			if _, err := q.CloseShift(ctx, shiftsdb.CloseShiftParams{ID: open.ID, ClosedAt: ptr(now)}); err != nil {
				return err
			}
			err := s.audit.Record(ctx, tx, audit.Entry{
				Action: actionClosed, ThingType: thingShift, ThingID: open.ID, BranchID: branch,
				Details: audit.Details{}.Change("state", stateOpen, stateClosed), By: by,
			})
			if err != nil {
				return err
			}
			changed = true
		}
		if want != nil && !openFor {
			by := want.saved.SavedBy
			id, err := q.CreatePlanShift(ctx, shiftsdb.CreatePlanShiftParams{
				BranchID: branch, Name: planNames[want.shift], Plan: &want.shift, OpenedAt: ptr(now),
			})
			if err != nil {
				return err
			}
			for _, e := range []audit.Entry{
				{Action: actionCreated, Details: audit.Details{}.Change("name", nil, planNames[want.shift])},
				{Action: actionOpened, Details: audit.Details{}.Change("state", statePlanned, stateOpen)},
			} {
				e.ThingType, e.ThingID, e.BranchID, e.By = thingShift, id, branch, by
				if err := s.audit.Record(ctx, tx, e); err != nil {
					return err
				}
			}
			if _, err := s.giveTables(ctx, tx, branch, id, *want, by); err != nil {
				return err
			}
			changed = true
		}
		if !changed {
			return nil
		}
		return s.service.TablesChanged(ctx, tx, branch)
	})
}
