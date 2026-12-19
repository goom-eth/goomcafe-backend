package staff_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/staff"
)

// cafe is a small cafe:
//
//	the owner
//	Bole     Sara (manager, code M01), Dawit (waiter, 1042), Abel (waiter, 1043)
//	Piassa   Meron (manager, M02), Hana (waiter, 2077)
//	Closed   a branch that is switched off, with nobody in it
type cafe struct {
	t      *testing.T
	db     *db.DB
	shifts *shiftsSeen

	bole, piassa, closed                      uuid.UUID
	owner, sara, dawit, abel, meron, hana     uuid.UUID
	asOwner, asSara, asDawit, asMeron, asHana *actor.Actor
}

const oldPIN = "4821"

// shiftsSeen stands for package shifts: it notes the people it is asked to
// take off the shifts. What taking off does is tested in package shifts.
type shiftsSeen struct{ staff []uuid.UUID }

func (s *shiftsSeen) TakeStaffOff(_ context.Context, _ db.Tx, person uuid.UUID) error {
	s.staff = append(s.staff, person)
	return nil
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	c := &cafe{t: t, db: dbtest.New(t), shifts: &shiftsSeen{}}
	c.bole, c.piassa, c.closed = uuid.New(), uuid.New(), uuid.New()
	c.owner, c.sara, c.dawit, c.abel, c.meron, c.hana = uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()

	hash, err := bcrypt.GenerateFromPassword([]byte(oldPIN), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	c.exec(`INSERT INTO branches (id, name, active) VALUES ($1, 'Bole', true), ($2, 'Piassa', true), ($3, 'Closed', false)`,
		c.bole, c.piassa, c.closed)
	c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
		($1, NULL, 'owner',   'Almaz Tesfaye', '+251911234567', $7),
		($2, $8,   'manager', 'Sara Haile',    'M01',           $7),
		($3, $8,   'waiter',  'Dawit Bekele',  '1042',          $7),
		($4, $8,   'waiter',  'Abel Tadesse',  '1043',          $7),
		($5, $9,   'manager', 'Meron Ayele',   'M02',           $7),
		($6, $9,   'waiter',  'Hana Girma',    '2077',          $7)`,
		c.owner, c.sara, c.dawit, c.abel, c.meron, c.hana, string(hash), c.bole, c.piassa)

	c.asOwner = &actor.Actor{StaffID: c.owner, Role: actor.RoleOwner}
	c.asSara = &actor.Actor{StaffID: c.sara, Role: actor.RoleManager, BranchID: c.bole}
	c.asDawit = &actor.Actor{StaffID: c.dawit, Role: actor.RoleWaiter, BranchID: c.bole}
	c.asMeron = &actor.Actor{StaffID: c.meron, Role: actor.RoleManager, BranchID: c.piassa}
	c.asHana = &actor.Actor{StaffID: c.hana, Role: actor.RoleWaiter, BranchID: c.piassa}
	return c
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

type answer struct {
	status int
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

// fields returns the field codes of a validation_failed answer.
func (a answer) fields() map[string]string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

func (a answer) person(t *testing.T) staff.Staff {
	t.Helper()
	var s staff.Staff
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields() // exactly the contract's fields
	if err := dec.Decode(&s); err != nil {
		t.Fatalf("%v: %s", err, a.body)
	}
	return s
}

// do calls the staff routes as who.
func (c *cafe) do(who *actor.Actor, method, path string, body any) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	staff.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)), c.db, audit.New(nil), c.shifts)

	var buf bytes.Buffer
	if body != nil {
		if s, ok := body.(string); ok {
			buf.WriteString(s)
		} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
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

// state is what the database holds about a person.
type state struct {
	Branch  *uuid.UUID
	Name    string
	Active  bool
	Version int32
	Hash    string
}

func (c *cafe) state(id uuid.UUID) state {
	c.t.Helper()
	var s state
	err := c.db.QueryRow(context.Background(),
		`SELECT branch_id, name, active, token_version, secret_hash FROM staff WHERE id = $1`, id).
		Scan(&s.Branch, &s.Name, &s.Active, &s.Version, &s.Hash)
	if err != nil {
		c.t.Fatal(err)
	}
	return s
}

type entry struct {
	StaffID  uuid.UUID
	BranchID *uuid.UUID
	Action   string
	ThingID  *uuid.UUID
	Details  map[string]any
}

// entries reads the audit log, oldest first.
func (c *cafe) entries() []entry {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(),
		`SELECT staff_id, branch_id, action, thing_id, details FROM audit_log ORDER BY seq`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	var out []entry
	for rows.Next() {
		var e entry
		var raw []byte
		if err := rows.Scan(&e.StaffID, &e.BranchID, &e.Action, &e.ThingID, &raw); err != nil {
			c.t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &e.Details); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func id(u uuid.UUID) string { return u.String() }

// --- Who may do what ------------------------------------------------------------

// The task's "done when", first half: each role's rights, per branch. Every
// row is one request on a fresh cafe, so that one change does not hide the
// next.
func TestWhoMayDoWhat(t *testing.T) {
	type who int
	const (
		owner who = iota
		sara      // Bole's manager
		meron     // Piassa's manager
		dawit     // a waiter of Bole
	)
	type call struct {
		method, path string
		body         any
	}
	newWaiter := map[string]any{"name": "Tigist Worku", "role": "waiter", "pin": "1234"}
	newManager := map[string]any{"name": "Yonas Mekonnen", "role": "manager", "pin": "1234"}

	cases := []struct {
		name string
		call func(c *cafe) call
		want map[who]int
	}{
		{"list Bole's people", func(c *cafe) call { return call{"GET", "/branches/" + id(c.bole) + "/staff", nil} },
			map[who]int{owner: 200, sara: 200, meron: 404, dawit: 403}},
		{"add a waiter to Bole", func(c *cafe) call { return call{"POST", "/branches/" + id(c.bole) + "/staff", newWaiter} },
			map[who]int{owner: 201, sara: 201, meron: 404, dawit: 403}},
		{"add a manager to Bole", func(c *cafe) call { return call{"POST", "/branches/" + id(c.bole) + "/staff", newManager} },
			map[who]int{owner: 201, sara: 403, meron: 404, dawit: 403}},
		{"rename a waiter of Bole", func(c *cafe) call { return call{"PATCH", "/staff/" + id(c.dawit), map[string]any{"name": "Dawit B."}} },
			map[who]int{owner: 200, sara: 200, meron: 404, dawit: 403}},
		{"switch off a waiter of Bole", func(c *cafe) call { return call{"PATCH", "/staff/" + id(c.abel), map[string]any{"active": false}} },
			map[who]int{owner: 200, sara: 200, meron: 404, dawit: 403}},
		{"rename Bole's manager", func(c *cafe) call { return call{"PATCH", "/staff/" + id(c.sara), map[string]any{"name": "Sara H."}} },
			map[who]int{owner: 200, sara: 403, meron: 404, dawit: 403}},
		{"reach the owner", func(c *cafe) call { return call{"PATCH", "/staff/" + id(c.owner), map[string]any{"name": "Almaz"}} },
			map[who]int{owner: 404, sara: 404, meron: 404, dawit: 403}},
		{"a new PIN for a waiter of Bole", func(c *cafe) call {
			return call{"PUT", "/staff/" + id(c.dawit) + "/pin", map[string]any{"pin": "9999"}}
		},
			map[who]int{owner: 204, sara: 204, meron: 404, dawit: 403}},
		{"a new PIN for Bole's manager", func(c *cafe) call { return call{"PUT", "/staff/" + id(c.sara) + "/pin", map[string]any{"pin": "9999"}} },
			map[who]int{owner: 204, sara: 403, meron: 404, dawit: 403}},
		{"move a waiter of Bole to Piassa", func(c *cafe) call {
			return call{"POST", "/staff/" + id(c.dawit) + "/move", map[string]any{"branch_id": id(c.piassa)}}
		}, map[who]int{owner: 200, sara: 200, meron: 404, dawit: 403}},
		{"move Bole's manager to Piassa", func(c *cafe) call {
			return call{"POST", "/staff/" + id(c.sara) + "/move", map[string]any{"branch_id": id(c.piassa)}}
		}, map[who]int{owner: 200, sara: 403, meron: 404, dawit: 403}},
	}

	names := map[who]string{owner: "the owner", sara: "Bole's manager", meron: "Piassa's manager", dawit: "Bole's waiter"}
	fresh := make(chan struct{}, 4)
	for _, tc := range cases {
		for caller, want := range tc.want {
			t.Run(tc.name+", by "+names[caller], func(t *testing.T) {
				t.Parallel()
				// Each row makes a database. A few at a time is quick; all
				// at once, beside the other packages' tests, makes
				// PostgreSQL too slow to let anyone log in.
				fresh <- struct{}{}
				defer func() { <-fresh }()
				c := newCafe(t)
				actors := map[who]*actor.Actor{owner: c.asOwner, sara: c.asSara, meron: c.asMeron, dawit: c.asDawit}
				k := tc.call(c)
				got := c.do(actors[caller], k.method, k.path, k.body)
				if got.status != want {
					t.Fatalf("status %d, want %d (%s)", got.status, want, got.body)
				}
				// A change that is refused leaves no trace; one that is made
				// leaves exactly one entry, by the caller.
				entries := c.entries()
				switch {
				case k.method == "GET" || want >= 300:
					if len(entries) != 0 {
						t.Errorf("%d entries, want none", len(entries))
					}
				default:
					if len(entries) != 1 || entries[0].StaffID != actors[caller].StaffID {
						t.Errorf("entries %+v, want one by the caller", entries)
					}
				}
			})
		}
	}
}

// Another branch's things answer not_found whatever the address holds, so
// that nobody learns what another branch has.
func TestAnotherBranchLooksEmpty(t *testing.T) {
	c := newCafe(t)
	for _, path := range []string{
		"/branches/" + id(c.piassa) + "/staff",   // a branch that exists
		"/branches/" + id(uuid.New()) + "/staff", // one that does not
		"/branches/not-an-id/staff",
	} {
		a := c.do(c.asSara, "GET", path, nil)
		if a.status != 404 || a.code() != apierr.CodeNotFound {
			t.Errorf("Sara asks for %s: %d %s, want 404 not_found", path, a.status, a.code())
		}
	}
	// The owner reaches every branch, but not one that does not exist.
	if a := c.do(c.asOwner, "GET", "/branches/"+id(uuid.New())+"/staff", nil); a.status != 404 {
		t.Errorf("the owner asks for a branch that does not exist: %d", a.status)
	}
	if a := c.do(c.asOwner, "PATCH", "/staff/"+id(uuid.New()), map[string]any{"name": "x"}); a.status != 404 {
		t.Errorf("the owner changes nobody: %d", a.status)
	}
}

// --- The list ------------------------------------------------------------------

func TestListStaff(t *testing.T) {
	c := newCafe(t)
	c.exec(`UPDATE staff SET active = false WHERE id = $1`, c.abel)

	a := c.do(c.asSara, "GET", "/branches/"+id(c.bole)+"/staff", nil)
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var list struct {
		Staff []map[string]any `json:"staff"`
	}
	if err := json.Unmarshal(a.body, &list); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range list.Staff {
		names = append(names, p["name"].(string))
		var keys []string
		for k := range p {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if want := []string{"active", "branch_id", "code", "id", "name", "role"}; !reflect.DeepEqual(keys, want) {
			t.Errorf("a person has the fields %v, want %v", keys, want)
		}
	}
	// By name, switched off or not; the owner is in no branch's list.
	if want := []string{"Abel Tadesse", "Dawit Bekele", "Sara Haile"}; !reflect.DeepEqual(names, want) {
		t.Errorf("Bole's people: %v, want %v", names, want)
	}
	if list.Staff[0]["active"] != false {
		t.Errorf("Abel is switched off, but the list says %v", list.Staff[0]["active"])
	}

	// A branch with nobody: an empty list, not null.
	if a := c.do(c.asOwner, "GET", "/branches/"+id(c.closed)+"/staff", nil); string(a.body) != `{"staff":[]}`+"\n" {
		t.Errorf("an empty branch: %s", a.body)
	}
}

// --- Adding people -----------------------------------------------------------

func TestAddAPerson(t *testing.T) {
	c := newCafe(t)
	a := c.do(c.asSara, "POST", "/branches/"+id(c.bole)+"/staff",
		map[string]any{"name": "  Tigist Worku  ", "role": "waiter", "code": "W12", "pin": "0482"})
	if a.status != 201 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	p := a.person(t)
	if p.Name != "Tigist Worku" || p.Role != actor.RoleWaiter || p.Code != "W12" || p.BranchID != c.bole || !p.Active {
		t.Errorf("the new person = %+v", p)
	}
	// The PIN is kept as a hash, and it is the PIN that was sent.
	s := c.state(p.ID)
	if s.Hash == "0482" || bcrypt.CompareHashAndPassword([]byte(s.Hash), []byte("0482")) != nil {
		t.Error("the PIN was not kept as its hash")
	}

	entries := c.entries()
	if len(entries) != 1 || entries[0].Action != "staff.created" || *entries[0].BranchID != c.bole || *entries[0].ThingID != p.ID {
		t.Fatalf("entries = %+v", entries)
	}
	want := map[string]any{
		"name": map[string]any{"from": nil, "to": "Tigist Worku"},
		"role": map[string]any{"from": nil, "to": "waiter"},
		"code": map[string]any{"from": nil, "to": "W12"},
	}
	if !reflect.DeepEqual(entries[0].Details, want) {
		t.Errorf("details = %v, want %v (and never the PIN)", entries[0].Details, want)
	}
}

func TestACodeIsTakenForGood(t *testing.T) {
	c := newCafe(t)
	c.exec(`UPDATE staff SET active = false WHERE id = $1`, c.abel)
	for _, code := range []string{
		"1042", // Dawit's, in this branch
		"2077", // Hana's, in another branch
		"1043", // Abel's, who is switched off
		"m01",  // Sara's, in other letters
	} {
		a := c.do(c.asOwner, "POST", "/branches/"+id(c.bole)+"/staff",
			map[string]any{"name": "Somebody", "role": "waiter", "code": code, "pin": "1234"})
		if a.status != 409 || a.code() != staff.CodeLoginTaken {
			t.Errorf("code %s: %d %s, want 409 login_taken", code, a.status, a.code())
		}
	}
	if n := len(c.entries()); n != 0 {
		t.Errorf("%d entries for refused additions", n)
	}
}

// Without a code, the server makes a free one of 4 digits.
func TestTheServerMakesAFreeCode(t *testing.T) {
	c := newCafe(t)
	seen := map[string]bool{"1042": true, "1043": true, "2077": true}
	for i := range 30 {
		a := c.do(c.asSara, "POST", "/branches/"+id(c.bole)+"/staff",
			map[string]any{"name": "Waiter " + string(rune('A'+i)), "role": "waiter", "pin": "1234"})
		if a.status != 201 {
			t.Fatalf("%d %s", a.status, a.body)
		}
		code := a.person(t).Code
		if len(code) != 4 || code < "1000" || code > "9999" || !valid4(code) {
			t.Errorf("made the code %q, want 4 digits from 1000", code)
		}
		if seen[code] {
			t.Errorf("made the code %q twice", code)
		}
		seen[code] = true
	}
}

func valid4(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func TestAdditionsAreChecked(t *testing.T) {
	c := newCafe(t)
	a := c.do(c.asOwner, "POST", "/branches/"+id(c.bole)+"/staff",
		map[string]any{"name": " ", "role": "owner", "code": "W-12", "pin": "48211"})
	want := map[string]string{"name": "required", "role": "invalid", "code": "invalid", "pin": "invalid"}
	if a.status != 422 || !reflect.DeepEqual(a.fields(), want) {
		t.Errorf("%d %v, want 422 %v", a.status, a.fields(), want)
	}
	if a := c.do(c.asOwner, "POST", "/branches/"+id(c.bole)+"/staff", `{"name":"x","role":"waiter","pin":"1234","admin":true}`); a.code() != apierr.CodeInvalidJSON {
		t.Errorf("an unknown field: %s", a.code())
	}
}

// --- Changing people ---------------------------------------------------------

func TestSwitchingOffEndsEveryLoginForGood(t *testing.T) {
	c := newCafe(t)
	before := c.state(c.dawit)

	// A rename ends nothing.
	if a := c.do(c.asSara, "PATCH", "/staff/"+id(c.dawit), map[string]any{"name": "Dawit B. Bekele"}); a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if s := c.state(c.dawit); s.Version != before.Version || s.Name != "Dawit B. Bekele" {
		t.Errorf("after a rename: %+v", s)
	}

	// Switching off ends every login Dawit holds, and takes Dawit off the
	// shifts.
	a := c.do(c.asSara, "PATCH", "/staff/"+id(c.dawit), map[string]any{"active": false})
	if a.status != 200 || a.person(t).Active {
		t.Fatalf("%d %s", a.status, a.body)
	}
	off := c.state(c.dawit)
	if off.Active || off.Version != before.Version+1 {
		t.Errorf("after switching off: %+v", off)
	}

	// Switching on again does not bring the old logins back.
	if a := c.do(c.asSara, "PATCH", "/staff/"+id(c.dawit), map[string]any{"active": true}); a.status != 200 {
		t.Fatal(a.status)
	}
	if on := c.state(c.dawit); !on.Active || on.Version != off.Version {
		t.Errorf("after switching on: %+v; want the version of the switch-off", on)
	}

	var actions []string
	for _, e := range c.entries() {
		actions = append(actions, e.Action)
	}
	if want := []string{"staff.updated", "staff.updated", "staff.updated"}; !reflect.DeepEqual(actions, want) {
		t.Errorf("actions = %v", actions)
	}
	if d := c.entries()[1].Details; !reflect.DeepEqual(d, map[string]any{"active": map[string]any{"from": true, "to": false}}) {
		t.Errorf("details of the switch-off = %v", d)
	}
	// Only the switch-off takes Dawit off the shifts.
	if got := c.shifts.staff; len(got) != 1 || got[0] != c.dawit {
		t.Errorf("people taken off the shifts: %v, want Dawit once", got)
	}
}

func TestChangesAreChecked(t *testing.T) {
	c := newCafe(t)
	for body, want := range map[string]map[string]string{
		`{}`:                           {"": "nothing_to_change"},
		`{"name": null}`:               {"name": "null_not_allowed"},
		`{"name": "   "}`:              {"name": "required"},
		`{"active": null, "name": ""}`: {"active": "null_not_allowed"},
	} {
		a := c.do(c.asSara, "PATCH", "/staff/"+id(c.dawit), body)
		if a.status != 422 || !reflect.DeepEqual(a.fields(), want) {
			t.Errorf("%s: %d %v, want 422 %v", body, a.status, a.fields(), want)
		}
	}
	// The role and the code never change here.
	if a := c.do(c.asSara, "PATCH", "/staff/"+id(c.dawit), `{"role":"manager"}`); a.code() != apierr.CodeInvalidJSON {
		t.Errorf("a role change: %d %s", a.status, a.code())
	}
	if n := len(c.entries()); n != 0 {
		t.Errorf("%d entries for refused changes", n)
	}
}

func TestANewPINEndsEveryLogin(t *testing.T) {
	c := newCafe(t)
	before := c.state(c.dawit)
	a := c.do(c.asSara, "PUT", "/staff/"+id(c.dawit)+"/pin", map[string]any{"pin": "7305"})
	if a.status != 204 || len(a.body) != 0 {
		t.Fatalf("%d %q", a.status, a.body)
	}
	after := c.state(c.dawit)
	if after.Version != before.Version+1 {
		t.Errorf("version %d, want %d", after.Version, before.Version+1)
	}
	if bcrypt.CompareHashAndPassword([]byte(after.Hash), []byte("7305")) != nil {
		t.Error("the new PIN does not match")
	}
	e := c.entries()
	if len(e) != 1 || e[0].Action != "staff.pin_reset" || len(e[0].Details) != 0 {
		t.Errorf("entries = %+v; want one pin_reset with no details", e)
	}

	for _, pin := range []string{"", "123", "12345", "12a4"} {
		if a := c.do(c.asSara, "PUT", "/staff/"+id(c.dawit)+"/pin", map[string]any{"pin": pin}); a.status != 422 || a.fields()["pin"] != "invalid" {
			t.Errorf("PIN %q: %d %v", pin, a.status, a.fields())
		}
	}
}

// --- Moving people -----------------------------------------------------------

// The task's "done when", second half: a moved waiter belongs to the new
// branch only. Here: the database's side. The login's side, that the old
// token stops and the new one sees only the new branch, is tested in
// internal/app, with the real logins.
func TestMoveAWaiter(t *testing.T) {
	c := newCafe(t)
	before := c.state(c.dawit)

	a := c.do(c.asSara, "POST", "/staff/"+id(c.dawit)+"/move", map[string]any{"branch_id": id(c.piassa)})
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if p := a.person(t); p.BranchID != c.piassa {
		t.Errorf("answer: branch %s, want Piassa", p.BranchID)
	}
	after := c.state(c.dawit)
	if *after.Branch != c.piassa || after.Version != before.Version+1 {
		t.Errorf("after the move: %+v", after)
	}

	// Dawit is Piassa's now: Sara no longer sees Dawit, Meron does. Dawit
	// is taken off Bole's shifts.
	if got := c.shifts.staff; len(got) != 1 || got[0] != c.dawit {
		t.Errorf("people taken off the shifts: %v, want Dawit once", got)
	}
	if a := c.do(c.asSara, "PATCH", "/staff/"+id(c.dawit), map[string]any{"name": "x"}); a.status != 404 {
		t.Errorf("Sara changes a waiter who left: %d", a.status)
	}
	var list struct{ Staff []staff.Staff }
	_ = json.Unmarshal(c.do(c.asMeron, "GET", "/branches/"+id(c.piassa)+"/staff", nil).body, &list)
	found := false
	for _, p := range list.Staff {
		found = found || p.ID == c.dawit
	}
	if !found {
		t.Error("Meron does not see the waiter who arrived")
	}

	// One entry, in the log of the branch Dawit left, naming both.
	e := c.entries()
	if len(e) != 1 || e[0].Action != "staff.moved" || *e[0].BranchID != c.bole {
		t.Fatalf("entries = %+v", e)
	}
	if want := map[string]any{"branch_id": map[string]any{"from": id(c.bole), "to": id(c.piassa)}}; !reflect.DeepEqual(e[0].Details, want) {
		t.Errorf("details = %v, want %v", e[0].Details, want)
	}
}

func TestAMoveNeedsABranchThatIsOpen(t *testing.T) {
	c := newCafe(t)
	for name, tc := range map[string]struct {
		branch string
		code   string
	}{
		"no such branch":        {id(uuid.New()), "not_found"},
		"a switched-off one":    {id(c.closed), "switched_off"},
		"the one he is in":      {id(c.bole), "same_branch"},
		"not an ID":             {"Piassa", "invalid"},
		"an ID in another form": {"{" + id(c.piassa) + "}", "invalid"},
	} {
		a := c.do(c.asSara, "POST", "/staff/"+id(c.dawit)+"/move", map[string]any{"branch_id": tc.branch})
		if a.status != 422 || a.fields()["branch_id"] != tc.code {
			t.Errorf("%s: %d %v, want 422 branch_id %s", name, a.status, a.fields(), tc.code)
		}
	}
	if s := c.state(c.dawit); *s.Branch != c.bole {
		t.Error("a refused move moved him")
	}
	if n := len(c.entries()); n != 0 {
		t.Errorf("%d entries for refused moves", n)
	}
}

// --- Deleting (19 December 2026) --------------------------------------------------

// A person is deleted once switched off, or at once when they never did
// anything. What they did stays, under their name; their code is free.
func TestDeletingAPerson(t *testing.T) {
	c := newCafe(t)
	order := uuid.New()
	area, table, visit := uuid.New(), uuid.New(), uuid.New()
	c.exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $2, 'Hall')`, area, c.bole)
	c.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES ($1, $2, $3, 1, 'sticker-0000001')`, table, c.bole, area)
	c.exec(`INSERT INTO table_visits (id, branch_id, table_id, state, opened_at, opened_by) VALUES ($1, $2, $3, 'open', now(), $4)`, visit, c.bole, table, c.dawit)
	c.exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, sent_by, state, sent_at, handled_by, handled_at)
		VALUES ($1, $2, $3, $4, 'waiter', $5, $6, 'confirmed', now(), $6, now())`, order, c.bole, table, visit, uuid.New(), c.dawit)
	c.exec(`INSERT INTO staff_devices (staff_id, phone_id, push_token) VALUES ($1, 'phone', 'token')`, c.dawit)

	// Dawit has worked here and is switched on.
	if a := c.do(c.asSara, "DELETE", "/staff/"+id(c.dawit), nil); a.status != 409 || a.code() != staff.CodeSwitchOffFirst {
		t.Fatalf("a waiter at work: %d %s", a.status, a.body)
	}
	// Who may: a manager their waiters, the owner anybody but themselves.
	for _, tc := range []struct {
		who    *actor.Actor
		person uuid.UUID
		status int
	}{{c.asDawit, c.abel, 403}, {c.asMeron, c.abel, 404}, {c.asSara, c.sara, 403}, {c.asOwner, c.owner, 404}} {
		if a := c.do(tc.who, "DELETE", "/staff/"+id(tc.person), nil); a.status != tc.status {
			t.Errorf("%s deletes %s: %d, want %d", tc.who.Role, tc.person, a.status, tc.status)
		}
	}

	c.do(c.asSara, "PATCH", "/staff/"+id(c.dawit), map[string]any{"active": false})
	if a := c.do(c.asSara, "DELETE", "/staff/"+id(c.dawit), nil); a.status != 204 {
		t.Fatalf("switched off: %d %s", a.status, a.body)
	}
	// Abel never did anything: at once.
	if a := c.do(c.asSara, "DELETE", "/staff/"+id(c.abel), nil); a.status != 204 {
		t.Fatalf("never at work: %d %s", a.status, a.body)
	}

	var list staff.StaffList
	if err := json.Unmarshal(c.do(c.asSara, "GET", "/branches/"+id(c.bole)+"/staff", nil).body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Staff) != 1 || list.Staff[0].ID != c.sara {
		t.Errorf("Bole's people: %+v", list.Staff)
	}
	gone := "/staff/" + id(c.dawit)
	for what, a := range map[string]answer{
		"delete again": c.do(c.asOwner, "DELETE", gone, nil),
		"switch on":    c.do(c.asOwner, "PATCH", gone, map[string]any{"active": true}),
		"a new PIN":    c.do(c.asOwner, "PUT", gone+"/pin", map[string]any{"pin": "7305"}),
	} {
		if a.status != 404 {
			t.Errorf("%s: %d %s", what, a.status, a.body)
		}
	}
	// His order still names him, and his phone is signed out.
	var name string
	var phones int
	if err := c.db.QueryRow(context.Background(), `SELECT s.name, (SELECT count(*) FROM staff_devices WHERE staff_id = s.id AND (removed_at IS NULL OR push_token IS NOT NULL))
		FROM orders o JOIN staff s ON s.id = o.handled_by WHERE o.id = $1`, order).Scan(&name, &phones); err != nil || name != "Dawit Bekele" || phones != 0 {
		t.Errorf("the order's waiter is %q, %d phones still in (%v)", name, phones, err)
	}
	if !reflect.DeepEqual(c.shifts.staff, []uuid.UUID{c.dawit, c.dawit, c.abel}) {
		t.Errorf("taken off the shifts: %v", c.shifts.staff)
	}
	// The code is free for somebody else.
	a := c.do(c.asOwner, "POST", "/branches/"+id(c.bole)+"/staff", map[string]any{"name": "New Dawit", "role": "waiter", "code": "1042", "pin": "7305"})
	if a.status != 201 {
		t.Errorf("his code again: %d %s", a.status, a.body)
	}
	var deleted int
	for _, e := range c.entries() {
		if e.Action == "staff.deleted" {
			deleted++
		}
	}
	if deleted != 2 {
		t.Errorf("%d deletions in the log, want 2", deleted)
	}
}
