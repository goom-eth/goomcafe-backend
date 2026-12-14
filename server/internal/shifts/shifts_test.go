package shifts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/shifts"
)

// cafe is a cafe of two branches:
//
//	the owner
//	Bole     Sara (manager); Dawit, Abel (waiters); Tigist (waiter, switched off)
//	         tables 1 to 6, and table 7, switched off
//	Piassa   Meron (manager), Hana (waiter); table 1
type cafe struct {
	t     *testing.T
	db    *db.DB
	clock *clock.Fake
	rota  *shifts.Shifts
	live  *liveService

	bole, piassa                                  uuid.UUID
	owner, sara, dawit, abel, tigist, meron, hana *actor.Actor
	table                                         map[int]uuid.UUID // Bole's, by number
	off, piassaTable                              uuid.UUID
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	database := dbtest.New(t)
	clk := clock.NewFake(time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC))
	live := &liveService{}
	c := &cafe{
		t: t, db: database, clock: clk, rota: shifts.New(database, audit.New(clk), clk, live), live: live,
		bole: uuid.New(), piassa: uuid.New(), table: map[int]uuid.UUID{},
	}
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa)
	person := func(role actor.Role, branch uuid.UUID, name, login string, active bool) *actor.Actor {
		a := &actor.Actor{StaffID: uuid.New(), Role: role, BranchID: branch}
		var b *uuid.UUID
		if branch != uuid.Nil {
			b = &branch
		}
		c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash, active) VALUES ($1, $2, $3, $4, $5, 'x', $6)`,
			a.StaffID, b, string(role), name, login, active)
		return a
	}
	c.owner = person(actor.RoleOwner, uuid.Nil, "Almaz Tesfaye", "+251911234567", true)
	c.sara = person(actor.RoleManager, c.bole, "Sara Haile", "M01", true)
	c.dawit = person(actor.RoleWaiter, c.bole, "Dawit Bekele", "1042", true)
	c.abel = person(actor.RoleWaiter, c.bole, "Abel Girma", "1043", true)
	c.tigist = person(actor.RoleWaiter, c.bole, "Tigist Alemu", "1044", false)
	c.meron = person(actor.RoleManager, c.piassa, "Meron Ayele", "M02", true)
	c.hana = person(actor.RoleWaiter, c.piassa, "Hana Tadesse", "2077", true)

	hall, garden := uuid.New(), uuid.New()
	c.exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $2, 'Hall'), ($3, $4, 'Garden')`, hall, c.bole, garden, c.piassa)
	addTable := func(branch, area uuid.UUID, number int, active bool) uuid.UUID {
		id := uuid.New()
		c.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code, active) VALUES ($1, $2, $3, $4, $5, $6)`,
			id, branch, area, number, fmt.Sprintf("sticker%07d%s", number, id.String()[:8]), active)
		return id
	}
	for n := 1; n <= 6; n++ {
		c.table[n] = addTable(c.bole, hall, n, true)
	}
	c.off = addTable(c.bole, hall, 7, false)
	c.piassaTable = addTable(c.piassa, garden, 1, true)
	return c
}

// liveService stands in for live service: it remembers the branches it was
// told of, in order.
type liveService struct {
	mu   sync.Mutex
	told []uuid.UUID
}

func (l *liveService) TablesChanged(_ context.Context, tx db.Tx, branch uuid.UUID) error {
	if tx == nil {
		return errors.New("told outside a transaction")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.told = append(l.told, branch)
	return nil
}

// branches returns the branches told of since the last call.
func (l *liveService) branches() []uuid.UUID {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.told
	l.told = nil
	return out
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

type answer struct {
	t      *testing.T
	status int
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

// fields is every field error: field → code.
func (a answer) fields() map[string]string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

func (a answer) decode(v any) {
	a.t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

func (c *cafe) do(who *actor.Actor, method, path string, body any) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	api := access.NewRouter(root.Group("/api/v1"), accesstest.As(who))
	c.rota.Register(api)
	c.rota.RegisterManage(api)
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{c.t, rr.Code, rr.Body.Bytes()}
}

func (c *cafe) must(who *actor.Actor, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.do(who, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

func (c *cafe) plan(who *actor.Actor, branch uuid.UUID, name string) shifts.Shift {
	c.t.Helper()
	var s shifts.Shift
	c.must(who, "POST", "/branches/"+branch.String()+"/shifts", map[string]any{"name": name}, 201).decode(&s)
	return s
}

// assign gives tables to waiters: table number → waiter.
func assign(c *cafe, to map[int]*actor.Actor) map[string]any {
	list := []map[string]any{}
	for n := 1; n <= 7; n++ {
		if w, ok := to[n]; ok {
			table := c.table[n]
			if n == 7 {
				table = c.off
			}
			list = append(list, map[string]any{"table_id": table, "staff_id": w.StaffID})
		}
	}
	return map[string]any{"assignments": list}
}

func (c *cafe) set(who *actor.Actor, shift uuid.UUID, to map[int]*actor.Actor, status int) shifts.Shift {
	c.t.Helper()
	var s shifts.Shift
	a := c.must(who, "PUT", "/shifts/"+shift.String()+"/assignments", assign(c, to), status)
	if status == 200 {
		a.decode(&s)
	}
	return s
}

// tablesOf is the shift's tables, as "number:waiter's login".
func (c *cafe) tablesOf(s shifts.Shift) []string {
	c.t.Helper()
	out := []string{}
	for _, a := range s.Assignments {
		var n int
		var login string
		if err := c.db.QueryRow(context.Background(), `SELECT t.number, s.login FROM tables t, staff s WHERE t.id = $1 AND s.id = $2`,
			a.TableID, a.StaffID).Scan(&n, &login); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%d:%s", n, login))
	}
	return out
}

type entry struct {
	Action  string
	Thing   uuid.UUID
	By      uuid.UUID
	Branch  uuid.UUID
	Details map[string]any
}

// log is the audit log, oldest first.
func (c *cafe) log() []entry {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(), `SELECT action, thing_id, staff_id, branch_id, details FROM audit_log ORDER BY seq`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.Action, &e.Thing, &e.By, &e.Branch, &e.Details); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func actions(log []entry) []string {
	var out []string
	for _, e := range log {
		out = append(out, e.Action)
	}
	return out
}

// GOO-153's "done when": assigning T1–T6 to a waiter for a shift is saved
// and logged.
func TestAssigningTablesToAWaiter(t *testing.T) {
	c := newCafe(t)
	evening := c.plan(c.sara, c.bole, " Evening ")
	if evening.Name != "Evening" || evening.State != "planned" || evening.OpenedAt != nil || evening.ClosedAt != nil || len(evening.Assignments) != 0 {
		t.Errorf("the planned shift: %+v", evening)
	}

	all := map[int]*actor.Actor{1: c.dawit, 2: c.dawit, 3: c.dawit, 4: c.dawit, 5: c.dawit, 6: c.dawit}
	got := c.set(c.sara, evening.ID, all, 200)
	want := []string{"1:1042", "2:1042", "3:1042", "4:1042", "5:1042", "6:1042"}
	if tables := c.tablesOf(got); !reflect.DeepEqual(tables, want) {
		t.Errorf("the answer holds %v, want %v", tables, want)
	}
	var read shifts.Shift
	c.must(c.sara, "GET", "/shifts/"+evening.ID.String(), nil, 200).decode(&read)
	if tables := c.tablesOf(read); !reflect.DeepEqual(tables, want) {
		t.Errorf("read again: %v", tables)
	}

	log := c.log()
	if a := actions(log); !reflect.DeepEqual(a, []string{"shift.created", "shift.assignments_set"}) {
		t.Fatalf("the log: %v", a)
	}
	set := log[1]
	if set.Thing != evening.ID || set.By != c.sara.StaffID || set.Branch != c.bole || len(set.Details) != 6 {
		t.Errorf("the entry: %+v", set)
	}
	if d := set.Details[c.table[1].String()]; !reflect.DeepEqual(d, map[string]any{"from": nil, "to": c.dawit.StaffID.String()}) {
		t.Errorf("table 1 in the entry: %v", d)
	}

	// During service, table 3 moves to Abel: the entry names table 3 only.
	all[3] = c.abel
	c.set(c.sara, evening.ID, all, 200)
	if d := c.log()[2].Details; !reflect.DeepEqual(d, map[string]any{
		c.table[3].String(): map[string]any{"from": c.dawit.StaffID.String(), "to": c.abel.StaffID.String()},
	}) {
		t.Errorf("moving table 3: %v", d)
	}
	// An empty list takes every table from every waiter.
	if got := c.set(c.sara, evening.ID, map[int]*actor.Actor{}, 200); len(got.Assignments) != 0 {
		t.Errorf("after an empty list: %v", c.tablesOf(got))
	}
	if d := c.log()[3].Details; len(d) != 6 || d[c.table[3].String()] == nil {
		t.Errorf("emptying the list: %v", d)
	}
}

func TestAssignmentsAreChecked(t *testing.T) {
	c := newCafe(t)
	evening := c.plan(c.sara, c.bole, "Evening")
	path := "/shifts/" + evening.ID.String() + "/assignments"
	entry := func(table, staff any) map[string]any { return map[string]any{"table_id": table, "staff_id": staff} }

	for _, tc := range []struct {
		name string
		body any
		want map[string]string
	}{
		{"no list", map[string]any{}, map[string]string{"assignments": "required"}},
		{"not IDs", map[string]any{"assignments": []any{entry("table 1", "")}},
			map[string]string{"assignments.0.table_id": "invalid", "assignments.0.staff_id": "required"}},
		{"a table twice", map[string]any{"assignments": []any{entry(c.table[1], c.dawit.StaffID), entry(c.table[1], c.abel.StaffID)}},
			map[string]string{"assignments.1.table_id": "duplicate"}},
		{"another branch's table and waiter", map[string]any{"assignments": []any{entry(c.table[1], c.dawit.StaffID), entry(c.piassaTable, c.hana.StaffID)}},
			map[string]string{"assignments.1.table_id": "not_found", "assignments.1.staff_id": "not_found"}},
		{"a table switched off", map[string]any{"assignments": []any{entry(c.off, c.dawit.StaffID)}},
			map[string]string{"assignments.0.table_id": "not_found"}},
		{"a waiter switched off", map[string]any{"assignments": []any{entry(c.table[2], c.tigist.StaffID)}},
			map[string]string{"assignments.0.staff_id": "not_found"}},
		{"a manager", map[string]any{"assignments": []any{entry(c.table[2], c.sara.StaffID)}},
			map[string]string{"assignments.0.staff_id": "not_a_waiter"}},
	} {
		a := c.do(c.sara, "PUT", path, tc.body)
		if a.status != 422 || !reflect.DeepEqual(a.fields(), tc.want) {
			t.Errorf("%s: %d %v, want 422 %v", tc.name, a.status, a.fields(), tc.want)
		}
	}
	if a := actions(c.log()); len(a) != 1 {
		t.Errorf("a refused list was logged: %v", a)
	}
}

func TestOpeningAndClosing(t *testing.T) {
	c := newCafe(t)
	current := func(who *actor.Actor) *shifts.Shift {
		t.Helper()
		var cur shifts.CurrentShift
		c.must(who, "GET", "/branches/"+c.bole.String()+"/shifts/current", nil, 200).decode(&cur)
		return cur.Shift
	}
	if current(c.dawit) != nil {
		t.Error("a current shift before any was opened")
	}

	evening := c.plan(c.sara, c.bole, "Evening")
	c.set(c.sara, evening.ID, map[int]*actor.Actor{1: c.dawit, 2: c.abel}, 200)
	path := "/shifts/" + evening.ID.String()
	var opened shifts.Shift
	c.must(c.sara, "POST", path+"/open", nil, 200).decode(&opened)
	if opened.State != "open" || opened.OpenedAt == nil || !opened.OpenedAt.Equal(c.clock.Now()) || len(opened.Assignments) != 2 {
		t.Errorf("the opened shift: %+v", opened)
	}
	c.must(c.sara, "POST", path+"/open", nil, 200) // open already: the same answer
	// The waiter app reads it.
	if cur := current(c.dawit); cur == nil || cur.ID != evening.ID || !reflect.DeepEqual(c.tablesOf(*cur), []string{"1:1042", "2:1043"}) {
		t.Errorf("Dawit reads %+v", cur)
	}

	// One open shift per branch; Piassa has its own.
	night := c.plan(c.sara, c.bole, "Night")
	if a := c.do(c.sara, "POST", "/shifts/"+night.ID.String()+"/open", nil); a.status != 409 || a.code() != shifts.CodeShiftAlreadyOpen {
		t.Errorf("a second open shift: %d %s", a.status, a.body)
	}
	piassa := c.plan(c.meron, c.piassa, "Evening")
	c.must(c.meron, "POST", "/shifts/"+piassa.ID.String()+"/open", nil, 200)

	c.clock.Advance(6 * time.Hour)
	var closed shifts.Shift
	c.must(c.sara, "POST", path+"/close", nil, 200).decode(&closed)
	if closed.State != "closed" || closed.ClosedAt == nil || !closed.ClosedAt.Equal(c.clock.Now()) || len(closed.Assignments) != 2 {
		t.Errorf("the closed shift: %+v", closed)
	}
	c.must(c.sara, "POST", path+"/close", nil, 200) // closed already: the same answer
	if current(c.dawit) != nil {
		t.Error("a current shift after it was closed")
	}

	// A closed shift is a record: it does not change.
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{"POST", path + "/open", nil},
		{"PATCH", path, map[string]any{"name": "Late evening"}},
		{"PUT", path + "/assignments", assign(c, map[int]*actor.Actor{1: c.abel})},
	} {
		if a := c.do(c.sara, call.method, call.path, call.body); a.status != 409 || a.code() != shifts.CodeShiftClosed {
			t.Errorf("%s %s on a closed shift: %d %s", call.method, call.path, a.status, a.body)
		}
	}
	// Now the night may open; a planned shift that is not needed is closed
	// without being opened.
	c.must(c.sara, "POST", "/shifts/"+night.ID.String()+"/open", nil, 200)
	spare := c.plan(c.sara, c.bole, "Spare")
	c.must(c.sara, "PATCH", "/shifts/"+spare.ID.String(), map[string]any{"name": "Spare (not needed)"}, 200)
	c.must(c.sara, "POST", "/shifts/"+spare.ID.String()+"/close", nil, 200)

	// Opening or closing twice wrote nothing.
	want := []string{
		"shift.created", "shift.assignments_set", "shift.opened",
		"shift.created", "shift.created", "shift.opened",
		"shift.closed",
		"shift.opened", "shift.created", "shift.updated", "shift.closed",
	}
	if a := actions(c.log()); !reflect.DeepEqual(a, want) {
		t.Errorf("the log: %v\nwant %v", a, want)
	}
}

func TestTheListOfShifts(t *testing.T) {
	c := newCafe(t)
	// 22 closed shifts, then one open and one planned.
	for n := range 22 {
		at := time.Date(2020, 11, 1+n, 8, 0, 0, 0, time.UTC) // long before the shifts planned now
		c.exec(`INSERT INTO shifts (branch_id, name, state, opened_at, closed_at, created_at) VALUES ($1, $2, 'closed', $3, $4, $3)`,
			c.bole, fmt.Sprintf("Day %d", n+1), at, at.Add(8*time.Hour))
	}
	open := c.plan(c.sara, c.bole, "Today")
	c.must(c.sara, "POST", "/shifts/"+open.ID.String()+"/open", nil, 200)
	c.plan(c.sara, c.bole, "Tomorrow")
	c.plan(c.meron, c.piassa, "Piassa's")

	var list shifts.ShiftList
	c.must(c.sara, "GET", "/branches/"+c.bole.String()+"/shifts", nil, 200).decode(&list)
	var names []string
	for _, s := range list.Shifts {
		names = append(names, s.Name)
	}
	want := []string{"Tomorrow", "Today"}
	for n := 22; n >= 3; n-- {
		want = append(want, fmt.Sprintf("Day %d", n))
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("the list: %v\nwant %v", names, want)
	}
}

func TestWhoReachesWhat(t *testing.T) {
	c := newCafe(t)
	evening := c.plan(c.sara, c.bole, "Evening")
	path := "/shifts/" + evening.ID.String()
	bole := "/branches/" + c.bole.String()

	// Another branch's manager finds nothing; its waiter neither.
	c.must(c.meron, "GET", bole+"/shifts", nil, 404)
	c.must(c.meron, "POST", bole+"/shifts", map[string]any{"name": "x"}, 404)
	c.must(c.meron, "GET", path, nil, 404)
	c.must(c.meron, "PATCH", path, map[string]any{"name": "x"}, 404)
	c.must(c.meron, "PUT", path+"/assignments", map[string]any{"assignments": []any{}}, 404)
	c.must(c.meron, "POST", path+"/open", nil, 404)
	c.must(c.meron, "POST", path+"/close", nil, 404)
	c.must(c.hana, "GET", bole+"/shifts/current", nil, 404)
	// A waiter reads the current shift, and nothing else.
	c.must(c.dawit, "GET", bole+"/shifts/current", nil, 200)
	c.must(c.dawit, "GET", bole+"/shifts", nil, 403)
	c.must(c.dawit, "POST", path+"/open", nil, 403)
	// The owner reaches every branch; no such shift or branch is not found.
	c.must(c.owner, "GET", path, nil, 200)
	c.must(c.owner, "GET", "/shifts/"+uuid.NewString(), nil, 404)
	c.must(c.owner, "GET", "/branches/"+uuid.NewString()+"/shifts", nil, 404)
	c.must(c.sara, "POST", bole+"/shifts", map[string]any{"name": " "}, 422)
}

// Package tables and package staff call these when a table or a person is
// switched off, or a person moves. The shifts that are not closed lose
// them; a closed shift keeps them.
func TestTakingOff(t *testing.T) {
	c := newCafe(t)
	closed := c.plan(c.sara, c.bole, "Yesterday")
	open := c.plan(c.sara, c.bole, "Today")
	planned := c.plan(c.sara, c.bole, "Tomorrow")
	for _, s := range []shifts.Shift{closed, open, planned} {
		c.set(c.sara, s.ID, map[int]*actor.Actor{1: c.dawit, 2: c.dawit, 3: c.abel}, 200)
	}
	c.must(c.sara, "POST", "/shifts/"+closed.ID.String()+"/open", nil, 200)
	c.must(c.sara, "POST", "/shifts/"+closed.ID.String()+"/close", nil, 200)
	c.must(c.sara, "POST", "/shifts/"+open.ID.String()+"/open", nil, 200)
	before := len(c.log())

	ctx := actor.With(context.Background(), *c.sara)
	takeOff := func(fn func(context.Context, db.Tx) error) {
		t.Helper()
		if err := c.db.InTx(ctx, func(tx db.Tx) error { return fn(ctx, tx) }); err != nil {
			t.Fatal(err)
		}
	}
	takeOff(func(ctx context.Context, tx db.Tx) error { return c.rota.TakeTableOff(ctx, tx, c.table[1]) })
	takeOff(func(ctx context.Context, tx db.Tx) error { return c.rota.TakeStaffOff(ctx, tx, c.abel.StaffID) })

	read := func(s shifts.Shift) []string {
		t.Helper()
		var got shifts.Shift
		c.must(c.sara, "GET", "/shifts/"+s.ID.String(), nil, 200).decode(&got)
		return c.tablesOf(got)
	}
	if got := read(closed); !reflect.DeepEqual(got, []string{"1:1042", "2:1042", "3:1043"}) {
		t.Errorf("the closed shift changed: %v", got)
	}
	for _, s := range []shifts.Shift{open, planned} {
		if got := read(s); !reflect.DeepEqual(got, []string{"2:1042"}) {
			t.Errorf("%s holds %v, want table 2 only", s.Name, got)
		}
	}

	// One entry per shift and per call, by the caller, naming what was
	// taken off.
	log := c.log()[before:]
	if a := actions(log); !reflect.DeepEqual(a, []string{"shift.assignments_set", "shift.assignments_set", "shift.assignments_set", "shift.assignments_set"}) {
		t.Fatalf("the log: %v", a)
	}
	for _, e := range log {
		if e.By != c.sara.StaffID || e.Branch != c.bole || (e.Thing != open.ID && e.Thing != planned.ID) || len(e.Details) != 1 {
			t.Errorf("an entry: %+v", e)
		}
	}
	if d := log[0].Details[c.table[1].String()]; !reflect.DeepEqual(d, map[string]any{"from": c.dawit.StaffID.String(), "to": nil}) {
		t.Errorf("table 1 taken off: %v", d)
	}

	// Nothing to take off writes nothing.
	takeOff(func(ctx context.Context, tx db.Tx) error { return c.rota.TakeTableOff(ctx, tx, c.table[6]) })
	if n := len(c.log()); n != before+4 {
		t.Errorf("taking off a table no shift has wrote %d entries", n-before-4)
	}
}

// Live service is told, in the change's transaction, whenever who serves
// which tables of an open shift changes: so that the tables' requests follow
// their waiters. A planned shift changes nobody's tables.
func TestLiveServiceIsTold(t *testing.T) {
	c := newCafe(t)
	today := c.plan(c.sara, c.bole, "Today")
	tomorrow := c.plan(c.sara, c.bole, "Tomorrow")
	c.set(c.sara, today.ID, map[int]*actor.Actor{1: c.dawit, 2: c.abel}, 200)
	c.set(c.sara, tomorrow.ID, map[int]*actor.Actor{1: c.abel}, 200)
	if got := c.live.branches(); len(got) != 0 {
		t.Errorf("planning told live service of %v", got)
	}
	bole := []uuid.UUID{c.bole}

	c.must(c.sara, "POST", "/shifts/"+today.ID.String()+"/open", nil, 200)
	if got := c.live.branches(); !reflect.DeepEqual(got, bole) {
		t.Errorf("opening: %v", got)
	}
	c.must(c.sara, "POST", "/shifts/"+today.ID.String()+"/open", nil, 200)
	c.set(c.sara, today.ID, map[int]*actor.Actor{1: c.abel, 2: c.abel}, 200)
	if got := c.live.branches(); !reflect.DeepEqual(got, bole) {
		t.Errorf("opening again, then moving table 1: %v", got)
	}

	ctx := actor.With(context.Background(), *c.sara)
	err := c.db.InTx(ctx, func(tx db.Tx) error { return c.rota.TakeStaffOff(ctx, tx, c.abel.StaffID) })
	if err != nil {
		t.Fatal(err)
	}
	if got := c.live.branches(); !reflect.DeepEqual(got, bole) {
		t.Errorf("taking Abel off both shifts: %v", got)
	}

	c.must(c.sara, "POST", "/shifts/"+tomorrow.ID.String()+"/close", nil, 200)
	if got := c.live.branches(); len(got) != 0 {
		t.Errorf("closing a planned shift: %v", got)
	}
	c.must(c.sara, "POST", "/shifts/"+today.ID.String()+"/close", nil, 200)
	if got := c.live.branches(); !reflect.DeepEqual(got, bole) {
		t.Errorf("closing the open shift: %v", got)
	}
}
