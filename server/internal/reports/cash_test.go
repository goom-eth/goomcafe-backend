package reports_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/reports"
)

func (n *night) put(who *actor.Actor, path string, body any) answer {
	n.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		n.t.Fatal(err)
	}
	root := httpx.NewRouter()
	n.reports.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)))
	req := httptest.NewRequest("PUT", "/api/v1"+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{rr.Code, rr.Body.Bytes()}
}

// shift adds a shift of Bole, opened and closed at the times given (nil
// for neither), with Abebe at table 1.
func (n *night) shift(state string, opened, closed *time.Time) uuid.UUID {
	n.t.Helper()
	id := uuid.New()
	n.exec(`INSERT INTO shifts (id, branch_id, name, state, opened_at, closed_at) VALUES ($1, $2, 'Day', $3, $4, $5)`,
		id, n.bole, state, opened, closed)
	n.exec(`INSERT INTO shift_assignments (shift_id, branch_id, table_id, staff_id) VALUES ($1, $2, $3, $4)`,
		id, n.bole, n.t1, n.abebe)
	return id
}

func (n *night) cash(who *actor.Actor, shift uuid.UUID) reports.ShiftCash {
	n.t.Helper()
	a := n.get(who, "/shifts/"+shift.String()+"/cash")
	if a.status != 200 {
		n.t.Fatalf("the cash check: %d %s", a.status, a.body)
	}
	var out reports.ShiftCash
	a.decode(n.t, &out)
	return out
}

func ptr[T any](v T) *T { return &v }

// The test day's cash at Bole: Abebe took 200 at 10:56 (later moved to
// table 2, which changes nothing here) and 10 the day before; Bethel took
// 455 at 12:55, 5 of it rounding. Piassa's 70 is not Bole's.
func TestTheShiftCashCheck(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	day := n.shift("closed", ptr(at(10, 0)), ptr(at(13, 0)))

	// Abebe has a table; Bethel took cash. Nothing is entered yet.
	got := n.cash(n.manager, day)
	if got.ShiftID != day || got.BranchID != n.bole || got.State != "closed" || !got.OpenedAt.Equal(at(10, 0)) || !got.ClosedAt.Equal(at(13, 0)) {
		t.Errorf("the shift: %+v", got)
	}
	want := []reports.CashCheck{
		{StaffID: n.abebe, Name: "Abebe", Payments: 1, ExpectedCents: 20000},
		{StaffID: n.bethel, Name: "Bethel", Payments: 1, ExpectedCents: 45500},
	}
	if !sameCash(got.People, want) {
		t.Errorf("people:\n got %+v\nwant %+v", got.People, want)
	}

	// Abebe hands in 190: 10 short.
	path := "/shifts/" + day.String() + "/cash/" + n.abebe.String()
	a := n.put(n.manager, path, map[string]any{"handed_in_cents": 19000, "note": "  A 10 birr note short "})
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var line reports.CashCheck
	a.decode(t, &line)
	abebe := reports.CashCheck{StaffID: n.abebe, Name: "Abebe", Payments: 1, ExpectedCents: 20000,
		HandedInCents: ptr[int64](19000), DifferenceCents: ptr[int64](-1000), Note: "A 10 birr note short",
		EnteredBy: &n.testDay.manager, EnteredByName: ptr("Meron"), EnteredAt: ptr(n.clock.Now())}
	if !sameCash([]reports.CashCheck{line}, []reports.CashCheck{abebe}) {
		t.Errorf("Abebe's line: %+v", line)
	}

	// Entered again, it replaces the first. Meron, who took no cash, hands
	// in nothing, and is in the list for it.
	n.clock.Advance(time.Minute)
	if a := n.put(n.manager, path, map[string]any{"handed_in_cents": 20000}); a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if a := n.put(n.manager, "/shifts/"+day.String()+"/cash/"+n.testDay.manager.String(), map[string]any{"handed_in_cents": 0}); a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	abebe.HandedInCents, abebe.DifferenceCents, abebe.Note, abebe.EnteredAt = ptr[int64](20000), ptr[int64](0), "", ptr(n.clock.Now())
	want = []reports.CashCheck{abebe, want[1], {StaffID: n.testDay.manager, Name: "Meron",
		HandedInCents: ptr[int64](0), DifferenceCents: ptr[int64](0),
		EnteredBy: &n.testDay.manager, EnteredByName: ptr("Meron"), EnteredAt: ptr(n.clock.Now())}}
	if got := n.cash(n.manager, day); !sameCash(got.People, want) {
		t.Errorf("people:\n got %+v\nwant %+v", got.People, want)
	}

	// The log keeps each one: the amount before and after, what was
	// expected then, and the note.
	rows, err := n.db.Query(context.Background(),
		`SELECT details::text FROM audit_log WHERE action = 'cash.handed_in' AND thing_id = $1 ORDER BY seq`, day)
	if err != nil {
		t.Fatal(err)
	}
	var logged []map[string]any
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var d map[string]any
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatal(err)
		}
		logged = append(logged, d)
	}
	rows.Close()
	if len(logged) != 3 {
		t.Fatalf("%d entries: %v", len(logged), logged)
	}
	first, second := logged[0], logged[1]
	if first["staff_id"] != n.abebe.String() || first["staff_name"] != "Abebe" || first["expected_cents"] != 20000.0 ||
		first["note"] != "A 10 birr note short" ||
		!sameJSON(first["handed_in_cents"], map[string]any{"from": nil, "to": 19000.0}) ||
		!sameJSON(second["handed_in_cents"], map[string]any{"from": 19000.0, "to": 20000.0}) || second["note"] != "" {
		t.Errorf("the log: %v", logged)
	}

	// The owner reads it too; Piassa's manager does not.
	owner := &actor.Actor{StaffID: uuid.New(), Role: actor.RoleOwner}
	if got := n.cash(owner, day); len(got.People) != 3 {
		t.Errorf("the owner's: %+v", got)
	}
	piassa := &actor.Actor{StaffID: uuid.New(), Role: actor.RoleManager, BranchID: n.piassa}
	if a := n.get(piassa, "/shifts/"+day.String()+"/cash"); a.status != 404 {
		t.Errorf("Piassa's manager: %d %s", a.status, a.body)
	}
	if a := n.put(piassa, path, map[string]any{"handed_in_cents": 1}); a.status != 404 {
		t.Errorf("Piassa's manager entered: %d %s", a.status, a.body)
	}
}

// A shift still open counts up to now; one never opened has no cash.
func TestTheCashOfShiftsOpenAndNeverOpened(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	open := n.shift("open", ptr(at(12, 0)), nil)
	want := []reports.CashCheck{
		{StaffID: n.abebe, Name: "Abebe"},
		{StaffID: n.bethel, Name: "Bethel", Payments: 1, ExpectedCents: 45500},
	}
	if got := n.cash(n.manager, open); got.State != "open" || got.ClosedAt != nil || !sameCash(got.People, want) {
		t.Errorf("the open shift: %+v", got)
	}

	planned := n.shift("planned", nil, nil)
	closed := n.shift("closed", nil, ptr(at(9, 0)))
	for _, id := range []uuid.UUID{planned, closed} {
		if got := n.cash(n.manager, id); got.People == nil || len(got.People) != 0 {
			t.Errorf("a shift never opened: %+v", got)
		}
		a := n.put(n.manager, "/shifts/"+id.String()+"/cash/"+n.abebe.String(), map[string]any{"handed_in_cents": 100})
		if a.status != 409 || a.code() != apierr.CodeConflict {
			t.Errorf("cash entered for a shift never opened: %d %s", a.status, a.body)
		}
	}
}

func TestEnteringCashIsChecked(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	day := n.shift("closed", ptr(at(10, 0)), ptr(at(13, 0)))
	path := "/shifts/" + day.String() + "/cash/"

	for _, c := range []struct {
		name  string
		staff uuid.UUID
		body  any
		code  apierr.Code
	}{
		{"no amount", n.abebe, map[string]any{"note": "x"}, apierr.CodeValidationFailed},
		{"below 0", n.abebe, map[string]any{"handed_in_cents": -1}, apierr.CodeValidationFailed},
		{"past a billion birr", n.abebe, map[string]any{"handed_in_cents": 100_000_000_001}, apierr.CodeValidationFailed},
		{"a long note", n.abebe, map[string]any{"handed_in_cents": 1, "note": strings.Repeat("a", 201)}, apierr.CodeValidationFailed},
		{"Piassa's waiter", n.ch, map[string]any{"handed_in_cents": 1}, apierr.CodeNotFound},
		{"nobody", uuid.New(), map[string]any{"handed_in_cents": 1}, apierr.CodeNotFound},
	} {
		if a := n.put(n.manager, path+c.staff.String(), c.body); a.code() != c.code {
			t.Errorf("%s: %d %s, want %s", c.name, a.status, a.body, c.code)
		}
	}
	if a := n.put(n.manager, "/shifts/"+uuid.NewString()+"/cash/"+n.abebe.String(), map[string]any{"handed_in_cents": 1}); a.code() != apierr.CodeNotFound {
		t.Errorf("no such shift: %d %s", a.status, a.body)
	}
	if a := n.get(n.manager, "/shifts/"+uuid.NewString()+"/cash"); a.code() != apierr.CodeNotFound {
		t.Errorf("no such shift: %d %s", a.status, a.body)
	}
	var entered int
	if err := n.db.QueryRow(context.Background(), `SELECT count(*) FROM cash_hand_ins`).Scan(&entered); err != nil || entered != 0 {
		t.Errorf("%d entered (%v)", entered, err)
	}
}

func sameCash(got, want []reports.CashCheck) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		g, w := got[i], want[i]
		if (g.EnteredAt == nil) != (w.EnteredAt == nil) || (g.EnteredAt != nil && !g.EnteredAt.Equal(*w.EnteredAt)) {
			return false
		}
		g.EnteredAt, w.EnteredAt = nil, nil
		gj, _ := json.Marshal(g)
		wj, _ := json.Marshal(w)
		if !bytes.Equal(gj, wj) {
			return false
		}
	}
	return true
}

func sameJSON(a, b any) bool {
	aj, _ := json.Marshal(a)
	bj, _ := json.Marshal(b)
	return bytes.Equal(aj, bj)
}
