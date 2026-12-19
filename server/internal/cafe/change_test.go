package cafe_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
)

// world is a set-up cafe: Entoto Cafe, with Bole and Piassa, the owner,
// Bole's manager and a waiter of Bole.
type world struct {
	t                      *testing.T
	db                     *db.DB
	bole, piassa           uuid.UUID
	owner, manager, waiter *actor.Actor
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, db: dbtest.New(t), bole: uuid.New(), piassa: uuid.New()}
	w.owner = &actor.Actor{StaffID: uuid.New(), Role: actor.RoleOwner}
	w.manager = &actor.Actor{StaffID: uuid.New(), Role: actor.RoleManager, BranchID: w.bole}
	w.waiter = &actor.Actor{StaffID: uuid.New(), Role: actor.RoleWaiter, BranchID: w.bole}

	w.exec(`INSERT INTO cafe (name, address, languages, calendar, vat_rate_bp)
		VALUES ('Entoto Cafe', 'Bole road', ARRAY['am','en'], 'ethiopian', 1500)`)
	w.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, w.bole, w.piassa)
	w.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
		($1, NULL, 'owner',   'Almaz Tesfaye', '+251911234567', 'x'),
		($2, $4,   'manager', 'Sara Haile',    'M01',           'x'),
		($3, $4,   'waiter',  'Dawit Bekele',  '1042',          'x')`,
		w.owner.StaffID, w.manager.StaffID, w.waiter.StaffID, w.bole)
	return w
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.db.Exec(ctx(w.t), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

// ownerPassword is the one the world's owner signs in with.
const ownerPassword = "ቡና is served at nine"

type answer struct {
	status int
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

func (a answer) fields() map[string]string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

// decode reads the answer into v, refusing any field v does not have: the
// answer must be exactly the contract's schema.
func (a answer) decode(t *testing.T, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%v: %s", err, a.body)
	}
}

func (w *world) do(who *actor.Actor, method, path string, body any) answer {
	w.t.Helper()
	root := httpx.NewRouter()
	confirm := func(_ *http.Request, password string) error {
		if password != ownerPassword {
			return apierr.New(http.StatusBadRequest, "invalid_credentials", "The password is wrong.")
		}
		return nil
	}
	cafe.RegisterWith(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)), w.db, audit.New(nil), nil, nil, confirm)
	var buf bytes.Buffer
	if body != nil {
		if s, ok := body.(string); ok {
			buf.WriteString(s)
		} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
			w.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{rr.Code, rr.Body.Bytes()}
}

type entry struct {
	StaffID  uuid.UUID
	BranchID *uuid.UUID
	Action   string
	Thing    string
	ThingID  *uuid.UUID
	Details  map[string]any
}

func (w *world) entries() []entry {
	w.t.Helper()
	rows, err := w.db.Query(context.Background(),
		`SELECT staff_id, branch_id, action, thing_type, thing_id, details FROM audit_log ORDER BY seq`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var e entry
		var raw []byte
		if err := rows.Scan(&e.StaffID, &e.BranchID, &e.Action, &e.Thing, &e.ThingID, &raw); err != nil {
			w.t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &e.Details); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func change(from, to any) map[string]any { return map[string]any{"from": from, "to": to} }

// --- Who may do what ----------------------------------------------------------

func TestOnlyTheOwnerChangesTheCafeAndItsBranches(t *testing.T) {
	w := newWorld(t)
	branch := "/branches/" + w.bole.String()
	for _, c := range []struct {
		method, path string
		body         any
		waiter       int
		manager      int
	}{
		{"GET", "/cafe", nil, 200, 200},
		{"PATCH", "/cafe", map[string]any{"vat_rate_bp": 1000}, 403, 403},
		{"POST", "/branches", map[string]any{"name": "Kazanchis"}, 403, 403},
		{"PATCH", branch, map[string]any{"active": false}, 403, 403},
		{"GET", "/branch-names", nil, 403, 200},
	} {
		if a := w.do(w.waiter, c.method, c.path, c.body); a.status != c.waiter {
			t.Errorf("a waiter: %s %s = %d, want %d", c.method, c.path, a.status, c.waiter)
		}
		if a := w.do(w.manager, c.method, c.path, c.body); a.status != c.manager {
			t.Errorf("a manager: %s %s = %d, want %d", c.method, c.path, a.status, c.manager)
		}
	}
	if n := len(w.entries()); n != 0 {
		t.Errorf("%d entries for refused changes", n)
	}
}

// --- The cafe's settings --------------------------------------------------------

func TestReadTheCafe(t *testing.T) {
	w := newWorld(t)
	var got cafe.Cafe
	w.do(w.waiter, "GET", "/cafe", nil).decode(t, &got)
	want := cafe.Cafe{Name: "Entoto Cafe", Address: "Bole road", Languages: []string{"am", "en"}, Calendar: "ethiopian", VATRateBP: 1500}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("cafe = %+v, want %+v", got, want)
	}
}

func TestChangeTheCafe(t *testing.T) {
	w := newWorld(t)
	a := w.do(w.owner, "PATCH", "/cafe", map[string]any{
		"name": " Entoto Cafe ", "vat_rate_bp": 1000, "languages": []string{"en", "am"},
	})
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var got cafe.Cafe
	a.decode(t, &got)
	want := cafe.Cafe{Name: "Entoto Cafe", Address: "Bole road", Languages: []string{"en", "am"}, Calendar: "ethiopian", VATRateBP: 1000}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("cafe = %+v, want %+v", got, want)
	}

	// One entry for the whole cafe, naming what changed and nothing else.
	e := w.entries()
	if len(e) != 1 || e[0].Action != "cafe.updated" || e[0].Thing != "cafe" || e[0].BranchID != nil || e[0].ThingID != nil || e[0].StaffID != w.owner.StaffID {
		t.Fatalf("entries = %+v", e)
	}
	wantDetails := map[string]any{
		"vat_rate_bp": change(1500.0, 1000.0),
		"languages":   change([]any{"am", "en"}, []any{"en", "am"}),
	}
	if !reflect.DeepEqual(e[0].Details, wantDetails) {
		t.Errorf("details = %v, want %v", e[0].Details, wantDetails)
	}
}

func TestCafeChangesAreChecked(t *testing.T) {
	w := newWorld(t)
	for body, want := range map[string]map[string]string{
		`{}`:                                  {"": "nothing_to_change"},
		`{"name": ""}`:                        {"name": "required"},
		`{"name": null}`:                      {"name": "null_not_allowed"},
		`{"vat_rate_bp": 10001}`:              {"vat_rate_bp": "out_of_range"},
		`{"vat_rate_bp": -1}`:                 {"vat_rate_bp": "out_of_range"},
		`{"languages": []}`:                   {"languages": "required"},
		`{"languages": ["fr"]}`:               {"languages": "invalid"},
		`{"languages": ["am", "am"]}`:         {"languages": "duplicate"},
		`{"calendar": "julian"}`:              {"calendar": "invalid"},
		`{"calendar": "julian", "name": " "}`: {"calendar": "invalid", "name": "required"},
	} {
		a := w.do(w.owner, "PATCH", "/cafe", body)
		if a.status != 422 || !reflect.DeepEqual(a.fields(), want) {
			t.Errorf("%s: %d %v, want 422 %v", body, a.status, a.fields(), want)
		}
	}
	if n := len(w.entries()); n != 0 {
		t.Errorf("%d entries for refused changes", n)
	}
}

// --- Branches -------------------------------------------------------------------

func TestAddABranch(t *testing.T) {
	w := newWorld(t)
	a := w.do(w.owner, "POST", "/branches", map[string]any{"name": "  Kazanchis ", "address": "Near the Hilton"})
	if a.status != 201 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var b cafe.Branch
	a.decode(t, &b)
	if b.Name != "Kazanchis" || b.Address != "Near the Hilton" || !b.Active || b.ID == uuid.Nil {
		t.Errorf("branch = %+v", b)
	}

	// The new branch is in the whole cafe's log, not in its own.
	e := w.entries()
	if len(e) != 1 || e[0].Action != "branch.created" || e[0].BranchID != nil || *e[0].ThingID != b.ID {
		t.Fatalf("entries = %+v", e)
	}
	if want := map[string]any{"name": change(nil, "Kazanchis"), "address": change(nil, "Near the Hilton")}; !reflect.DeepEqual(e[0].Details, want) {
		t.Errorf("details = %v", e[0].Details)
	}

	// The address may be left out.
	if a := w.do(w.owner, "POST", "/branches", map[string]any{"name": "Mexico"}); a.status != 201 {
		t.Errorf("no address: %d %s", a.status, a.body)
	}
}

func TestABranchNameIsTakenWhateverItsLetters(t *testing.T) {
	w := newWorld(t)
	w.exec(`UPDATE branches SET active = false WHERE id = $1`, w.piassa)
	for _, name := range []string{"Bole", "BOLE", " bole ", "piassa"} {
		a := w.do(w.owner, "POST", "/branches", map[string]any{"name": name})
		if a.status != 409 || a.code() != cafe.CodeNameTaken {
			t.Errorf("%q: %d %s, want 409 name_taken", name, a.status, a.code())
		}
	}
	a := w.do(w.owner, "PATCH", "/branches/"+w.piassa.String(), map[string]any{"name": "Bole"})
	if a.status != 409 || a.code() != cafe.CodeNameTaken {
		t.Errorf("renamed to another's name: %d %s", a.status, a.code())
	}
	if n := len(w.entries()); n != 0 {
		t.Errorf("%d entries for refused changes", n)
	}
}

func TestChangeABranchAndSwitchItOff(t *testing.T) {
	w := newWorld(t)
	path := "/branches/" + w.piassa.String()
	a := w.do(w.owner, "PATCH", path, map[string]any{"name": "Piassa Arada", "active": false})
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var b cafe.Branch
	a.decode(t, &b)
	if b != (cafe.Branch{ID: w.piassa, Name: "Piassa Arada", Address: "", Active: false, ClosingTime: "00:00"}) {
		t.Errorf("branch = %+v", b)
	}

	// A change to a branch is in that branch's log.
	e := w.entries()
	if len(e) != 1 || e[0].Action != "branch.updated" || *e[0].BranchID != w.piassa || *e[0].ThingID != w.piassa {
		t.Fatalf("entries = %+v", e)
	}
	if want := map[string]any{"name": change("Piassa", "Piassa Arada"), "active": change(true, false)}; !reflect.DeepEqual(e[0].Details, want) {
		t.Errorf("details = %v", e[0].Details)
	}

	// Switched off: the owner still lists it; a manager cannot move a waiter
	// into it.
	var all cafe.BranchList
	w.do(w.owner, "GET", "/branches", nil).decode(t, &all)
	if len(all.Branches) != 2 || all.Branches[1].Active {
		t.Errorf("the owner's list: %+v", all.Branches)
	}
	var names cafe.BranchNameList
	w.do(w.manager, "GET", "/branch-names", nil).decode(t, &names)
	if !reflect.DeepEqual(names.Branches, []cafe.BranchName{{ID: w.bole, Name: "Bole"}}) {
		t.Errorf("branch names = %+v, want Bole only", names.Branches)
	}
}

func TestBranchChangesAreChecked(t *testing.T) {
	w := newWorld(t)
	for path, want := range map[string]int{
		"/branches/" + uuid.New().String(): 404,
		"/branches/Bole":                   404,
	} {
		if a := w.do(w.owner, "PATCH", path, map[string]any{"active": false}); a.status != want {
			t.Errorf("%s: %d, want %d", path, a.status, want)
		}
	}
	for body, want := range map[string]map[string]string{
		`{}`:                {"": "nothing_to_change"},
		`{"active": null}`:  {"active": "null_not_allowed"},
		`{"name": "  "}`:    {"name": "required"},
		`{"address": null}`: {"address": "null_not_allowed"},
	} {
		a := w.do(w.owner, "PATCH", "/branches/"+w.bole.String(), body)
		if a.status != 422 || !reflect.DeepEqual(a.fields(), want) {
			t.Errorf("%s: %d %v, want 422 %v", body, a.status, a.fields(), want)
		}
	}
	if a := w.do(w.owner, "POST", "/branches", map[string]any{"name": ""}); a.status != 422 || a.fields()["name"] != "required" {
		t.Errorf("a branch with no name: %d %v", a.status, a.fields())
	}
}

func TestSetTheClosingTime(t *testing.T) {
	w := newWorld(t)
	path := "/branches/" + w.bole.String() + "/closing-time"
	a := w.do(w.manager, "PUT", path, map[string]any{"closing_time": "23:30"})
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var b cafe.Branch
	a.decode(t, &b)
	if b != (cafe.Branch{ID: w.bole, Name: "Bole", Active: true, ClosingTime: "23:30"}) {
		t.Errorf("branch = %+v", b)
	}
	e := w.entries()
	if len(e) != 1 || e[0].Action != "branch.closing_time_set" || e[0].StaffID != w.manager.StaffID ||
		*e[0].BranchID != w.bole || e[0].Thing != "branch" || *e[0].ThingID != w.bole {
		t.Fatalf("entries = %+v", e)
	}
	if want := map[string]any{"closing_time": change("00:00", "23:30")}; !reflect.DeepEqual(e[0].Details, want) {
		t.Errorf("details = %v", e[0].Details)
	}

	// A closing time after midnight, the next morning's.
	w.do(w.owner, "PUT", path, map[string]any{"closing_time": "02:05"}).decode(t, &b)
	if b.ClosingTime != "02:05" {
		t.Errorf("closing time = %q, want 02:05", b.ClosingTime)
	}
	var all cafe.BranchList
	w.do(w.owner, "GET", "/branches", nil).decode(t, &all)
	if all.Branches[0].ClosingTime != "02:05" || all.Branches[1].ClosingTime != "00:00" {
		t.Errorf("branches = %+v", all.Branches)
	}
}

func TestClosingTimesAreChecked(t *testing.T) {
	w := newWorld(t)
	bole := "/branches/" + w.bole.String() + "/closing-time"
	for _, c := range []struct {
		who  *actor.Actor
		path string
		want int
	}{
		{w.waiter, bole, 403},
		{w.manager, "/branches/" + w.piassa.String() + "/closing-time", 404},
		{w.owner, "/branches/" + uuid.New().String() + "/closing-time", 404},
	} {
		if a := w.do(c.who, "PUT", c.path, map[string]any{"closing_time": "22:00"}); a.status != c.want {
			t.Errorf("%s as %s: %d, want %d", c.path, c.who.Role, a.status, c.want)
		}
	}
	for _, body := range []string{`{"closing_time": "24:00"}`, `{"closing_time": "7:00"}`, `{"closing_time": "22:60"}`, `{}`} {
		a := w.do(w.manager, "PUT", bole, body)
		if a.status != 422 || a.fields()["closing_time"] != "invalid" {
			t.Errorf("%s: %d %v, want 422 closing_time invalid", body, a.status, a.fields())
		}
	}
	if n := len(w.entries()); n != 0 {
		t.Errorf("%d entries for refused changes", n)
	}
}

// --- Deleting a branch (19 December 2026) -------------------------------------

func TestDeleteABranch(t *testing.T) {
	w := newWorld(t)
	bole := "/branches/" + w.bole.String()
	yes := map[string]any{"password": ownerPassword}
	area, table, visit := uuid.New(), uuid.New(), uuid.New()
	w.exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $2, 'Hall')`, area, w.bole)
	w.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES ($1, $2, $3, 1, 'sticker-0000001')`, table, w.bole, area)
	w.exec(`INSERT INTO table_visits (id, branch_id, table_id, state, opened_at, opened_by) VALUES ($1, $2, $3, 'open', now(), $4)`, visit, w.bole, table, w.waiter.StaffID)
	w.exec(`INSERT INTO orders (branch_id, table_id, visit_id, source, client_id, sent_by, state, sent_at, handled_by, handled_at)
		VALUES ($1, $2, $3, 'waiter', $4, $5, 'confirmed', now(), $5, now())`, w.bole, table, visit, uuid.New(), w.waiter.StaffID)
	w.exec(`INSERT INTO shifts (branch_id, name, state, opened_at) VALUES ($1, 'Morning', 'open', now())`, w.bole)
	w.exec(`INSERT INTO banks (code, name, kind, down, position) VALUES ('cbe', 'CBE', 'bank', false, 0)`)
	w.exec(`INSERT INTO bank_accounts (position, branch_id, bank, number) VALUES (0, NULL, 'cbe', '1000'), (1, $1, 'cbe', '2000')`, w.bole)

	// Only the owner, with their password.
	if a := w.do(w.manager, "POST", bole+"/delete", yes); a.status != 403 {
		t.Errorf("a manager: %d", a.status)
	}
	if a := w.do(w.owner, "POST", bole+"/delete", map[string]any{"password": "guess"}); a.status != 400 || a.code() != "invalid_credentials" {
		t.Errorf("a wrong password: %d %s", a.status, a.body)
	}
	if a := w.do(w.owner, "POST", bole+"/delete", map[string]any{"password": ""}); a.status != 422 {
		t.Errorf("no password: %d", a.status)
	}
	// Guests are there, switched off or not; then it has a history.
	w.exec(`UPDATE branches SET active = false WHERE id = $1`, w.bole)
	if a := w.do(w.owner, "POST", bole+"/delete", yes); a.status != 409 || a.code() != cafe.CodeBranchBusy {
		t.Errorf("with an open bill: %d %s", a.status, a.body)
	}
	w.exec(`UPDATE table_visits SET state = 'settled', closed_at = now()`)
	w.exec(`UPDATE branches SET active = true WHERE id = $1`, w.bole)
	if a := w.do(w.owner, "POST", bole+"/delete", yes); a.status != 409 || a.code() != cafe.CodeSwitchOffFirst {
		t.Errorf("switched on, with a history: %d %s", a.status, a.body)
	}
	w.do(w.owner, "PATCH", bole, map[string]any{"active": false})
	if a := w.do(w.owner, "POST", bole+"/delete", yes); a.status != 204 {
		t.Fatalf("deleting: %d %s", a.status, a.body)
	}
	// Piassa never served anybody: at once.
	if a := w.do(w.owner, "POST", "/branches/"+w.piassa.String()+"/delete", yes); a.status != 204 {
		t.Fatalf("an empty branch: %d %s", a.status, a.body)
	}

	// Gone from the list; there for the history, under its name.
	var now, all cafe.BranchList
	w.do(w.owner, "GET", "/branches", nil).decode(t, &now)
	w.do(w.owner, "GET", "/branches?deleted=true", nil).decode(t, &all)
	if len(now.Branches) != 0 || len(all.Branches) != 2 || !all.Branches[0].Deleted || all.Branches[0].Name != "Bole" {
		t.Errorf("the lists: %+v; with the deleted: %+v", now.Branches, all.Branches)
	}
	var orders, people, shifts, accounts, version int
	err := w.db.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM orders WHERE branch_id = $1),
		(SELECT count(*) FROM staff WHERE branch_id = $1 AND deleted_at IS NULL), (SELECT count(*) FROM shifts WHERE state = 'open'),
		(SELECT count(*) FROM bank_accounts), (SELECT version FROM bank_account_list)`, w.bole).Scan(&orders, &people, &shifts, &accounts, &version)
	if err != nil || orders != 1 || people != 0 || shifts != 0 || accounts != 1 || version != 1 {
		t.Errorf("orders %d (kept), people %d, open shifts %d, accounts %d (the cafe's), list version %d (%v)", orders, people, shifts, accounts, version, err)
	}
	if a := w.do(w.owner, "PATCH", bole, map[string]any{"active": true}); a.status != 404 {
		t.Errorf("switching a deleted branch on: %d", a.status)
	}
	if a := w.do(w.owner, "POST", bole+"/delete", yes); a.status != 404 {
		t.Errorf("deleting it again: %d", a.status)
	}
	// Its name is free.
	if a := w.do(w.owner, "POST", "/branches", map[string]any{"name": "Bole"}); a.status != 201 {
		t.Errorf("a new Bole: %d %s", a.status, a.body)
	}
}
