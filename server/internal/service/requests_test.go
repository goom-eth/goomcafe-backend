package service_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/passhash"
	"goomcafe.et/server/internal/service"
)

// --- Helpers ------------------------------------------------------------------------

func (c *cafe) call(p *phone, kind string, status int) answer {
	c.t.Helper()
	return c.guest(p, "POST", "/guest/calls", map[string]any{"kind": kind}, status)
}

func (c *cafe) tap(p *phone, kind string) service.GuestRequest {
	c.t.Helper()
	var r service.GuestRequest
	c.call(p, kind, 200).decode(&r)
	return r
}

// secondsLeft is the rest a refused tap reports, in its body and its header.
func secondsLeft(a answer) (int, string) {
	var body struct {
		Details struct {
			SecondsLeft int `json:"seconds_left"`
		} `json:"details"`
	}
	if err := json.Unmarshal(a.body, &body); err != nil {
		a.t.Fatal(err)
	}
	return body.Details.SecondsLeft, a.header.Get("Retry-After")
}

// phoneID is the row of a phone, by its code.
func (c *cafe) phoneID(p *phone) uuid.UUID {
	c.t.Helper()
	var id uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT id FROM guest_devices WHERE code_hash = $1`,
		passhash.SHA256(p.cookie.Value)).Scan(&id); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *cafe) requestOf(who *actor.Actor, id uuid.UUID, path string, status int) service.Request {
	c.t.Helper()
	var r service.Request
	a := c.as(who, "POST", "/requests/"+id.String()+"/"+path, nil, status)
	if status == 200 {
		a.decode(&r)
	}
	return r
}

func (c *cafe) myTables(who *actor.Actor) service.MyTables {
	c.t.Helper()
	var m service.MyTables
	c.as(who, "GET", "/me/tables", nil, 200).decode(&m)
	return m
}

// numbers is the tables of a list, by number.
func numbers(list []service.ServiceTable) []int32 {
	out := []int32{}
	for _, t := range list {
		out = append(out, t.Number)
	}
	return out
}

func (c *cafe) branchNow(who *actor.Actor) service.BranchService {
	c.t.Helper()
	var b service.BranchService
	c.as(who, "GET", "/branches/"+c.bole.String()+"/service", nil, 200).decode(&b)
	return b
}

// tablesChanged runs live service's hook, as package shifts does after a
// change of who serves which table.
func (c *cafe) tablesChanged() {
	c.t.Helper()
	err := c.db.InTx(context.Background(), func(tx db.Tx) error {
		return c.svc.TablesChanged(context.Background(), tx, c.bole)
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

// --- Calling the waiter -----------------------------------------------------------------

// "Call the waiter": the first tap reaches the table's waiter; the button
// rests two minutes; the second tap reminds; the third reaches every
// waiter. "I handled it" ends it, once.
func TestCallingTheWaiter(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	start := c.lastEvent()

	first := c.tap(p, "call")
	if first.Kind != "call" || first.Taps != 1 || first.State != "open" || first.OrderID != nil ||
		!first.RestingUntil.Equal(c.clock.Now().Add(2*time.Minute)) {
		t.Fatalf("the first tap: %+v", first)
	}

	// The button rests, and says how long.
	for _, wait := range []struct {
		after time.Duration
		left  int
	}{{0, 120}, {90 * time.Second, 30}, {29*time.Second + 500*time.Millisecond, 1}} {
		c.clock.Advance(wait.after)
		a := c.call(p, "call", 409)
		if left, header := secondsLeft(a); a.code() != service.CodeRequestResting || left != wait.left || header != strconv.Itoa(wait.left) {
			t.Errorf("a tap while resting: %s, %d seconds, Retry-After %q; want %d", a.code(), left, header, wait.left)
		}
	}
	c.clock.Advance(500 * time.Millisecond)
	if second := c.tap(p, "call"); second.ID != first.ID || second.Taps != 2 || second.State != "called_again" {
		t.Errorf("the second tap: %+v", second)
	}
	c.clock.Advance(2 * time.Minute)
	if third := c.tap(p, "call"); third.Taps != 3 || third.State != "alert" {
		t.Errorf("the third tap: %+v", third)
	}

	// The first two reach Dawit and the phone; the third, every waiter.
	got := c.eventsAfter(start)
	if !reflect.DeepEqual(kinds(got), []string{"request.opened", "request.tapped", "request.alert"}) {
		t.Fatalf("the events: %v", kinds(got))
	}
	if !reflect.DeepEqual(told(got), []string{"called", "called", "all_waiters"}) {
		t.Errorf("the waiter app is told %v", told(got))
	}
	phoneID := c.phoneID(p)
	for i, e := range got {
		if *e.Request != first.ID || !reflect.DeepEqual(e.Guests, ids(phoneID)) || e.AllWaiters != (i == 2) ||
			!reflect.DeepEqual(e.Waiters, ids(c.dawit.StaffID)) {
			t.Errorf("event %d: %+v", i, e)
		}
	}

	// The table shows it; a waiter of another branch does not find it.
	now := c.tableNow(c.dawit, 1)
	if len(now.Requests) != 1 || now.Requests[0].ID != first.ID || now.Requests[0].State != "alert" ||
		now.Requests[0].AlertAt == nil || *now.Requests[0].WaiterID != c.dawit.StaffID {
		t.Fatalf("table 1 shows %+v", now.Requests)
	}
	c.requestOf(c.hana, first.ID, "handled", 404)

	// Any person of the branch may say they handled it. Again changes nothing.
	before := c.lastEvent()
	ended := c.requestOf(c.abel, first.ID, "handled", 200)
	if ended.State != "ended" || *ended.EndReason != "handled" || *ended.EndedBy != c.abel.StaffID || ended.EndedAt == nil {
		t.Errorf("handled: %+v", ended)
	}
	if again := c.requestOf(c.dawit, first.ID, "handled", 200); !reflect.DeepEqual(again, ended) {
		t.Errorf("handled again: %+v", again)
	}
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"request.ended"}) {
		t.Errorf("the events of handling it twice: %v", got)
	}
	if now := c.tableNow(c.dawit, 1); len(now.Requests) != 0 {
		t.Errorf("table 1 still shows %+v", now.Requests)
	}

	// The next call is a new request, and needs no rest.
	if next := c.tap(p, "call"); next.ID == first.ID || next.Taps != 1 {
		t.Errorf("the next call: %+v", next)
	}

	// Anything else is refused.
	if a := c.call(p, "dance", 422); a.fields()["kind"] != "invalid" {
		t.Errorf("an unknown kind: %s", a.body)
	}
}

// "Bill please" needs an open visit, and moves it to the bill stage, once.
// A waiter may do the same for guests who asked aloud.
func TestBillPlease(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[2])
	if a := c.call(p, "bill", 409); a.code() != service.CodeVisitNotOpen {
		t.Fatalf("the bill before any order: %s", a.body)
	}
	c.as(c.dawit, "POST", "/tables/"+c.table[2].String()+"/bill", nil, 409)

	o := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.as(c.dawit, "POST", "/orders/"+o.ID.String()+"/confirm", map[string]any{}, 200)
	start := c.lastEvent()

	bill := c.tap(p, "bill")
	if bill.Kind != "bill" || bill.Taps != 1 {
		t.Errorf("bill please: %+v", bill)
	}
	v := c.visitOf(p)
	if v.Visit == nil || v.Visit.State != "bill" || len(v.Requests) != 1 || v.Requests[0].ID != bill.ID {
		t.Fatalf("the phone shows %+v", v)
	}
	asked := c.tableNow(c.dawit, 2).Visit.BillAskedAt
	if asked == nil || !asked.Equal(c.clock.Now()) {
		t.Errorf("the bill was asked at %v", asked)
	}

	// "Bill please" rests four minutes, not two.
	c.clock.Advance(2 * time.Minute)
	if left, _ := secondsLeft(c.call(p, "bill", 409)); left != 120 {
		t.Errorf("bill please two minutes on rests %d seconds more, want 120", left)
	}

	// Tapping again, or the waiter asking, changes the visit no more.
	c.clock.Advance(2 * time.Minute)
	if again := c.tap(p, "bill"); again.ID != bill.ID || again.Taps != 2 {
		t.Errorf("bill please again: %+v", again)
	}
	var table service.TableService
	c.as(c.dawit, "POST", "/tables/"+c.table[2].String()+"/bill", nil, 200).decode(&table)
	if table.Visit == nil || table.Visit.State != "bill" || !table.Visit.BillAskedAt.Equal(*asked) {
		t.Errorf("the table after asking aloud: %+v", table.Visit)
	}
	if got := c.eventsAfter(start); !reflect.DeepEqual(kinds(got), []string{"request.opened", "visit.bill", "request.tapped"}) ||
		!reflect.DeepEqual(told(got), []string{"bill_please", "changed", "called"}) {
		t.Errorf("the events: %v, the waiter app told %v", kinds(got), told(got))
	}

	// Orders are still taken after it: an extra order, which the waiter
	// confirms from the phone.
	before := c.lastEvent()
	c.sendOrder(p, order(line(c.macchiato, 1, &c.small)))
	if got := told(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"extra_order", "changed"}) {
		t.Errorf("of an extra order, the waiter app is told %v", got)
	}

	// A waiter asks aloud at a table whose visit is open.
	c.as(c.abel, "POST", "/tables/"+c.table[3].String()+"/orders", order(line(c.tibs, 1, nil)), 201)
	before = c.lastEvent()
	c.as(c.abel, "POST", "/tables/"+c.table[3].String()+"/bill", nil, 200).decode(&table)
	if table.Visit.State != "bill" || len(table.Requests) != 0 {
		t.Errorf("table 3 after asking aloud: %+v", table)
	}
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"visit.bill"}) {
		t.Errorf("the events of asking aloud: %v", got)
	}
	c.as(c.hana, "POST", "/tables/"+c.table[3].String()+"/bill", nil, 404)

	// An order's request ends with its order, not by hand.
	waiting := c.tableNow(c.dawit, 2).Requests
	if len(waiting) != 2 || waiting[1].Kind != "order" {
		t.Fatalf("table 2's requests: %+v", waiting)
	}
	c.requestOf(c.dawit, waiting[1].ID, "handled", 409)
}

// A call needs no visit, and joins the visit that opens later. A manager
// opens it here: what a waiter does at the table answers the call.
func TestACallBeforeAnyOrder(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	call := c.tap(p, "call")
	o := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.as(c.sara, "POST", "/orders/"+o.ID.String()+"/confirm", map[string]any{}, 200)
	now := c.tableNow(c.dawit, 1)
	if len(now.Requests) != 1 || now.Requests[0].ID != call.ID || now.Requests[0].VisitID == nil || *now.Requests[0].VisitID != now.Visit.ID {
		t.Errorf("the call after the visit opened: %+v", now.Requests)
	}
}

// --- The manager clears a request ---------------------------------------------------------

func TestAManagerClearsARequest(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	call := c.tap(p, "call")
	c.requestOf(c.dawit, call.ID, "clear", 403)
	c.requestOf(c.meron, call.ID, "clear", 404)

	cleared := c.requestOf(c.sara, call.ID, "clear", 200)
	if cleared.State != "ended" || *cleared.EndReason != "cleared" || *cleared.EndedBy != c.sara.StaffID {
		t.Errorf("cleared: %+v", cleared)
	}
	c.requestOf(c.sara, call.ID, "clear", 200)
	c.requestOf(c.dawit, call.ID, "handled", 200)

	// An order's request stays while its order waits: its alert ends only.
	o := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	var req uuid.UUID
	if err := c.db.QueryRow(context.Background(),
		`UPDATE requests SET taps = 3, state = 'alert', reminded_at = $2, alert_at = $2 WHERE order_id = $1 RETURNING id`,
		o.ID, c.clock.Now()).Scan(&req); err != nil {
		t.Fatal(err)
	}
	quiet := c.requestOf(c.sara, req, "clear", 200)
	if quiet.State != "called_again" || quiet.EndedAt != nil || quiet.AlertAt == nil {
		t.Errorf("an order's request, cleared: %+v", quiet)
	}
	if again := c.requestOf(c.sara, req, "clear", 200); !reflect.DeepEqual(again, quiet) {
		t.Errorf("cleared again: %+v", again)
	}

	// Two clears changed something; each is logged once.
	want := []string{
		"request.cleared " + call.ID.String() + " by " + c.sara.StaffID.String(),
		"request.cleared " + req.String() + " by " + c.sara.StaffID.String(),
	}
	if got := c.audit(); !reflect.DeepEqual(got, want) {
		t.Errorf("the log: %v", got)
	}
}

// --- Helping, and the waiter's tables ---------------------------------------------------------

// A waiter's screen: their tables, those they help at, those with no
// waiter. A helper gets the table's events; its requests stay its waiter's.
func TestHelpingAtATable(t *testing.T) {
	c := newCafe(t)
	if m := c.myTables(c.dawit); m.ShiftID == nil || !reflect.DeepEqual(numbers(m.Tables), []int32{1, 2, 4}) {
		t.Errorf("Dawit's tables: %+v", m)
	}
	if m := c.myTables(c.sara); m.ShiftID == nil || !reflect.DeepEqual(numbers(m.Tables), []int32{4}) {
		t.Errorf("Sara's tables: %+v", m)
	}
	if m := c.myTables(c.owner); m.ShiftID != nil || len(m.Tables) != 0 {
		t.Errorf("the owner's tables: %+v", m)
	}

	before := c.lastEvent()
	help := "/tables/" + c.table[1].String() + "/help"
	var table service.ServiceTable
	c.as(c.abel, "POST", help, nil, 200).decode(&table)
	if table.Number != 1 || *table.WaiterID != c.dawit.StaffID || !reflect.DeepEqual(table.HelperIDs, ids(c.abel.StaffID)) {
		t.Errorf("Abel helps at %+v", table)
	}
	c.as(c.abel, "POST", help, nil, 200)
	c.as(c.sara, "POST", help, nil, 403)
	c.as(c.owner, "POST", help, nil, 403)
	c.as(c.hana, "POST", help, nil, 404)
	if m := c.myTables(c.abel); !reflect.DeepEqual(numbers(m.Tables), []int32{1, 3, 4}) {
		t.Errorf("Abel's tables: %v", numbers(m.Tables))
	}
	got := c.eventsAfter(before)
	if !reflect.DeepEqual(kinds(got), []string{"tables.changed"}) || !reflect.DeepEqual(got[0].Waiters, ids(c.abel.StaffID)) {
		t.Errorf("the events of helping: %+v", got)
	}

	// Table 1's call goes to Dawit, and Abel hears of it.
	p, _ := c.join(nil, c.sticker[1])
	before = c.lastEvent()
	call := c.tap(p, "call")
	e := c.eventsAfter(before)[0]
	if !reflect.DeepEqual(e.Waiters, ids(c.dawit.StaffID, c.abel.StaffID)) {
		t.Errorf("the call reached %v", e.Waiters)
	}
	if now := c.tableNow(c.abel, 1); *now.Requests[0].WaiterID != c.dawit.StaffID || !reflect.DeepEqual(now.HelperIDs, ids(c.abel.StaffID)) {
		t.Errorf("table 1: %+v", now)
	}
	c.requestOf(c.abel, call.ID, "handled", 200)

	// Abel stops; stopping again changes nothing.
	before = c.lastEvent()
	c.as(c.abel, "DELETE", help, nil, 204)
	c.as(c.abel, "DELETE", help, nil, 204)
	if m := c.myTables(c.abel); !reflect.DeepEqual(numbers(m.Tables), []int32{3, 4}) {
		t.Errorf("Abel's tables after stopping: %v", numbers(m.Tables))
	}
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"tables.changed"}) {
		t.Errorf("the events of stopping twice: %v", got)
	}

	// A waiter switched off helps no more.
	c.as(c.abel, "POST", help, nil, 200)
	c.exec(`UPDATE staff SET active = false WHERE id = $1`, c.abel.StaffID)
	if now := c.tableNow(c.dawit, 1); len(now.HelperIDs) != 0 {
		t.Errorf("a switched-off waiter still helps: %v", now.HelperIDs)
	}
	c.exec(`UPDATE staff SET active = true WHERE id = $1`, c.abel.StaffID)

	// Helping ends with the shift; with none open there is nothing to help.
	c.exec(`UPDATE shifts SET state = 'closed', closed_at = $2 WHERE branch_id = $1`, c.bole, c.clock.Now())
	if m := c.myTables(c.abel); m.ShiftID != nil || len(m.Tables) != 0 {
		t.Errorf("Abel's tables with no shift: %+v", m)
	}
	if a := c.as(c.abel, "POST", help, nil, 409); a.code() != service.CodeNoOpenShift {
		t.Errorf("helping with no shift: %s", a.body)
	}
}

// --- The manager's page ------------------------------------------------------------------------

func TestTheBranchNow(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	call := c.tap(p, "call")
	c.clock.Advance(2 * time.Minute)
	c.tap(p, "call")
	c.clock.Advance(2 * time.Minute)
	c.tap(p, "call")
	q, _ := c.join(nil, c.sticker[4])
	waiting := c.sendOrder(q, order(line(c.tibs, 1, nil)))
	c.as(c.abel, "POST", "/tables/"+c.table[3].String()+"/help", nil, 200)

	b := c.branchNow(c.sara)
	if b.ShiftID == nil || !reflect.DeepEqual(numbers(b.Tables), []int32{1, 2, 3, 4}) {
		t.Fatalf("the branch: %+v", b)
	}
	one, four := b.Tables[0], b.Tables[3]
	if !one.Alert || one.OpenRequests != 1 || one.WaitingOrders != 0 || *one.WaiterID != c.dawit.StaffID {
		t.Errorf("table 1: %+v", one)
	}
	if four.Alert || four.OpenRequests != 1 || four.WaitingOrders != 1 || four.WaiterID != nil || four.VisitID != nil {
		t.Errorf("table 4: %+v", four)
	}
	want := []service.ServiceWaiter{
		{StaffID: c.abel.StaffID, Name: "Abel Girma", Tables: 1, Helping: 1, OpenRequests: 0},
		{StaffID: c.dawit.StaffID, Name: "Dawit Bekele", Tables: 2, Helping: 0, OpenRequests: 1},
	}
	if !reflect.DeepEqual(b.Waiters, want) {
		t.Errorf("the waiters: %+v", b.Waiters)
	}
	if len(b.Requests) != 2 || b.Requests[0].ID != call.ID || b.Requests[1].OrderID == nil || *b.Requests[1].OrderID != waiting.ID {
		t.Errorf("the requests: %+v", b.Requests)
	}

	// The owner sees it too; a manager of another branch does not.
	c.branchNow(c.owner)
	c.as(c.meron, "GET", "/branches/"+c.bole.String()+"/service", nil, 404)
	c.as(c.dawit, "GET", "/branches/"+c.bole.String()+"/service", nil, 403)
	c.as(c.owner, "GET", "/branches/"+uuid.NewString()+"/service", nil, 404)
}

// --- Requests follow their table -----------------------------------------------------------------

// When a manager moves a table, its open requests go to its new waiter;
// when the shift closes, to no one, which is every waiter.
func TestRequestsFollowTheirTable(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	call := c.tap(p, "call")
	waiterOf := func() *uuid.UUID {
		t.Helper()
		return c.tableNow(c.sara, 1).Requests[0].WaiterID
	}

	c.exec(`UPDATE shift_assignments SET staff_id = $1 WHERE table_id = $2`, c.abel.StaffID, c.table[1])
	before := c.lastEvent()
	c.tablesChanged()
	if w := waiterOf(); w == nil || *w != c.abel.StaffID {
		t.Errorf("the call went to %v, want Abel", w)
	}
	got := c.eventsAfter(before)
	if len(got) != 1 || got[0].Kind != "tables.changed" || !got[0].AllWaiters {
		t.Errorf("the events: %+v", got)
	}

	c.exec(`UPDATE shifts SET state = 'closed', closed_at = $2 WHERE branch_id = $1`, c.bole, c.clock.Now())
	c.tablesChanged()
	if w := waiterOf(); w != nil {
		t.Errorf("with no shift, the call goes to %v", w)
	}

	// An ended request stays as it ended.
	c.requestOf(c.sara, call.ID, "handled", 200)
	c.exec(`UPDATE shifts SET state = 'open', closed_at = NULL WHERE branch_id = $1`, c.bole)
	c.tablesChanged()
	var w *uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT waiter_id FROM requests WHERE id = $1`, call.ID).Scan(&w); err != nil {
		t.Fatal(err)
	}
	if w != nil {
		t.Errorf("an ended request moved to %v", w)
	}
}

// --- The safety net (GOO-63) --------------------------------------------------------------------

func (c *cafe) remind(p *phone, order uuid.UUID, status int) answer {
	c.t.Helper()
	return c.guest(p, "POST", "/guest/orders/"+order.String()+"/remind", nil, status)
}

func (c *cafe) endQuiet() {
	c.t.Helper()
	if err := c.svc.EndQuiet(context.Background()); err != nil {
		c.t.Fatal(err)
	}
}

// ending is how a request ended, as the database holds it.
func (c *cafe) ending(id uuid.UUID) string {
	c.t.Helper()
	var state string
	var reason *string
	var by *uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT state, end_reason, ended_by FROM requests WHERE id = $1`, id).Scan(&state, &reason, &by); err != nil {
		c.t.Fatal(err)
	}
	out := state
	if reason != nil {
		out += " " + *reason
	}
	if by != nil {
		out += " by " + by.String()
	}
	return out
}

// An order that waits: sending it was the first tap; the guest taps again
// on it after the rest. Confirming it ends its request.
func TestRemindingAnOrder(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	o := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	if a := c.remind(p, o.ID, 409); a.code() != service.CodeRequestResting {
		t.Fatalf("a reminder at once: %s", a.body)
	}

	start := c.lastEvent()
	var taps []service.GuestRequest
	for range 3 {
		c.clock.Advance(2 * time.Minute)
		var r service.GuestRequest
		c.remind(p, o.ID, 200).decode(&r)
		taps = append(taps, r)
	}
	if taps[0].Taps != 2 || taps[0].State != "called_again" || *taps[0].OrderID != o.ID || taps[0].Kind != "order" ||
		taps[1].Taps != 3 || taps[1].State != "alert" || taps[2].Taps != 4 || taps[2].State != "alert" {
		t.Errorf("the taps: %+v", taps)
	}
	got := c.eventsAfter(start)
	if !reflect.DeepEqual(kinds(got), []string{"request.tapped", "request.alert", "request.alert"}) {
		t.Fatalf("the events: %v", kinds(got))
	}
	for i, e := range got {
		if !reflect.DeepEqual(e.Guests, ids(c.phoneID(p))) || e.AllWaiters != (i > 0) || *e.Order != o.ID {
			t.Errorf("event %d: %+v", i, e)
		}
	}

	// Another phone at the table, in no visit, does not see the order; a
	// phone at another table does not either.
	q, _ := c.join(nil, c.sticker[1])
	c.remind(q, o.ID, 404)
	other, _ := c.join(nil, c.sticker[2])
	c.remind(other, o.ID, 404)
	c.remind(p, uuid.New(), 404)

	// Confirmed, it ends; a reminder after that is too late.
	c.as(c.dawit, "POST", "/orders/"+o.ID.String()+"/confirm", map[string]any{}, 200)
	c.clock.Advance(2 * time.Minute)
	if a := c.remind(p, o.ID, 409); a.code() != service.CodeOrderAlreadyHandled {
		t.Errorf("a reminder after confirming: %s", a.body)
	}

	// A phone of the visit reminds any order of it.
	second := c.sendOrder(p, order(line(c.macchiato, 1, &c.small)))
	q, _ = c.join(q, c.sticker[1])
	c.clock.Advance(2 * time.Minute)
	c.remind(q, second.ID, 200)
}

// What nobody tapped again ends five minutes after the last tap: a call or
// "bill please" counts as handled; an order's request loses its alert only.
func TestTheQuietEnd(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	call := c.tap(p, "call")
	c.as(c.abel, "POST", "/tables/"+c.table[3].String()+"/orders", order(line(c.tibs, 1, nil)), 201)
	r, _ := c.join(nil, c.sticker[3])
	bill := c.tap(r, "bill")
	s, _ := c.join(nil, c.sticker[4])
	o := c.sendOrder(s, order(line(c.tibs, 1, nil)))
	var orderRequest uuid.UUID
	for _, req := range c.visitOf(s).Requests {
		orderRequest = req.ID
	}

	c.clock.Advance(2 * time.Minute)
	c.tap(p, "call")
	c.remind(s, o.ID, 200)
	c.clock.Advance(2 * time.Minute)
	c.remind(s, o.ID, 200)

	// Four minutes after the bill's tap: nothing yet.
	start := c.lastEvent()
	c.endQuiet()
	if got := c.eventsAfter(start); len(got) != 0 {
		t.Fatalf("four minutes on: %v", kinds(got))
	}

	// Five minutes after its tap, the bill still waits: it rests four
	// minutes, so it ends three minutes after that.
	c.clock.Advance(time.Minute)
	c.endQuiet()
	if got := c.ending(bill.ID); got != "open" {
		t.Errorf("the bill, five minutes on: %s", got)
	}
	if got := c.ending(call.ID); got != "called_again" {
		t.Errorf("the call, tapped again later: %s", got)
	}

	// Seven minutes after its tap, the bill ends; the visit stays at the
	// bill. The call ends too, five minutes after its second tap.
	c.clock.Advance(2 * time.Minute)
	c.endQuiet()
	if got := c.ending(bill.ID); got != "ended quiet" {
		t.Errorf("the bill: %s", got)
	}
	if v := c.visitOf(r); v.Visit.State != "bill" || len(v.Requests) != 0 {
		t.Errorf("table 3's phone: %+v", v)
	}
	if got := c.ending(call.ID); got != "ended quiet" {
		t.Errorf("the call: %s", got)
	}

	// The order's alert ends; its request stays until the order is handled.
	c.clock.Advance(2 * time.Minute)
	c.endQuiet()
	if got := c.ending(orderRequest); got != "called_again" {
		t.Errorf("the order's request: %s", got)
	}
	if v := c.visitOf(s); len(v.Requests) != 1 || v.Requests[0].State != "called_again" {
		t.Errorf("table 4's phone: %+v", v.Requests)
	}

	// Each ending told those who see it, once.
	got := c.eventsAfter(start)
	if !reflect.DeepEqual(kinds(got), []string{"request.ended", "request.ended", "request.ended"}) {
		t.Fatalf("the events: %v", kinds(got))
	}
	if *got[0].Request != bill.ID || !reflect.DeepEqual(got[0].Guests, ids(c.phoneID(r))) || !reflect.DeepEqual(got[0].Waiters, ids(c.abel.StaffID)) {
		t.Errorf("the bill's ending: %+v", got[0])
	}
	if *got[1].Request != call.ID || !reflect.DeepEqual(got[1].Guests, ids(c.phoneID(p))) {
		t.Errorf("the call's ending: %+v", got[1])
	}
	if *got[2].Request != orderRequest || !reflect.DeepEqual(got[2].Guests, ids(c.phoneID(s))) || !got[2].AllWaiters {
		t.Errorf("the alert's ending: %+v", got[2])
	}
	before := c.lastEvent()
	c.clock.Advance(time.Hour)
	c.endQuiet()
	if got := c.eventsAfter(before); len(got) != 0 {
		t.Errorf("running again: %v", kinds(got))
	}

	// A later tap starts a new request.
	if next := c.tap(p, "call"); next.ID == call.ID || next.Taps != 1 {
		t.Errorf("the next call: %+v", next)
	}
}

// Before a table has a visit, its phones share its calls, its orders and
// their requests (the website's handoff, C5). A phone in no visit that acts while the table has one
// joins it.
func TestPhonesShareATablesCalls(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	q, _ := c.join(nil, c.sticker[1])
	both := []uuid.UUID{c.phoneID(p), c.phoneID(q)}
	if both[1].String() < both[0].String() {
		both[0], both[1] = both[1], both[0]
	}

	start := c.lastEvent()
	call := c.tap(p, "call")
	if got := c.eventsAfter(start); len(got) != 1 || !reflect.DeepEqual(got[0].Guests, both) {
		t.Errorf("the call reached %+v", got)
	}
	c.clock.Advance(2 * time.Minute)
	if again := c.tap(q, "call"); again.ID != call.ID || again.Taps != 2 {
		t.Errorf("the other phone's tap: %+v", again)
	}

	o := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	if v := c.visitOf(q); len(v.Requests) != 2 || v.Requests[0].ID != call.ID || *v.Requests[1].OrderID != o.ID ||
		len(v.Orders) != 1 || v.Orders[0].ID != o.ID || v.Orders[0].Mine {
		t.Errorf("the other phone shows %+v and %+v", v.Orders, v.Requests)
	}
	if v := c.visitOf(p); len(v.Requests) != 2 || *v.Requests[1].OrderID != o.ID {
		t.Errorf("the sender shows %+v", v.Requests)
	}

	before := c.lastEvent()
	c.requestOf(c.dawit, call.ID, "handled", 200)
	if got := c.eventsAfter(before); len(got) != 1 || !reflect.DeepEqual(got[0].Guests, both) {
		t.Errorf("the ending reached %+v", got)
	}

	// Dawit confirms: the visit opens with the phone that ordered. The
	// other joins it by asking for the bill.
	c.as(c.dawit, "POST", "/orders/"+o.ID.String()+"/confirm", map[string]any{}, 200)
	if v := c.visitOf(q); v.Visit != nil {
		t.Errorf("a phone that did nothing is in the visit: %+v", v.Visit)
	}
	c.tap(q, "bill")
	if v := c.visitOf(q); v.Visit == nil || v.Visit.State != "bill" || len(v.Orders) != 1 {
		t.Errorf("the other phone, after asking for the bill: %+v", v)
	}
}

// The waiter app's own paths (GOO-165), in its words: help at a table and
// stop, and "I handled it" on a table's third call.
func TestTheWaiterAppsPaths(t *testing.T) {
	c := newCafe(t)
	mine := "/my-tables/" + c.table[1].String()
	c.as(c.abel, "POST", mine, nil, 204)
	c.as(c.abel, "POST", mine, nil, 204)
	if m := c.myTables(c.abel); !reflect.DeepEqual(numbers(m.Tables), []int32{1, 3, 4}) {
		t.Errorf("Abel's tables: %v", numbers(m.Tables))
	}
	c.as(c.sara, "POST", mine, nil, 403)
	for _, a := range []answer{c.as(c.hana, "POST", mine, nil, 404), c.as(c.hana, "DELETE", mine, nil, 404),
		c.as(c.abel, "POST", "/my-tables/not-a-table", nil, 404)} {
		if a.code() != service.CodeNoTable {
			t.Errorf("another branch's table: %s", a.body)
		}
	}
	// Dawit's own table stays his; Abel stops helping, twice.
	if a := c.as(c.dawit, "DELETE", mine, nil, 409); a.code() != service.CodeAssignedTable {
		t.Errorf("Dawit leaves his own table: %s", a.body)
	}
	c.as(c.abel, "DELETE", mine, nil, 204)
	c.as(c.abel, "DELETE", mine, nil, 204)
	if m := c.myTables(c.abel); !reflect.DeepEqual(numbers(m.Tables), []int32{3, 4}) {
		t.Errorf("Abel's tables after: %v", numbers(m.Tables))
	}

	// Table 3: a call reaches every waiter, and so does an order's reminder.
	p, _ := c.join(nil, c.sticker[3])
	for range 3 {
		c.tap(p, "call")
		c.clock.Advance(2 * time.Minute)
	}
	o := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.exec(`UPDATE requests SET taps = 3, state = 'alert', reminded_at = $2, alert_at = $2 WHERE order_id = $1`, o.ID, c.clock.Now())
	if now := c.tableNow(c.abel, 3); len(now.Requests) != 2 || now.Requests[0].State != "alert" || now.Requests[1].State != "alert" {
		t.Fatalf("table 3: %+v", now.Requests)
	}

	// Any waiter of the branch handles it: the call ends, by them; the
	// order waits, its alert over.
	before := c.lastEvent()
	handled := "/alerts/" + c.table[3].String() + "/handled"
	c.as(c.dawit, "POST", handled, nil, 204)
	now := c.tableNow(c.abel, 3)
	if len(now.Requests) != 1 || now.Requests[0].Kind != "order" || now.Requests[0].State != "called_again" {
		t.Errorf("table 3 after: %+v", now.Requests)
	}
	var reason, by string
	if err := c.db.QueryRow(context.Background(), `SELECT end_reason, ended_by::text FROM requests WHERE table_id = $1 AND kind = 'call'`,
		c.table[3]).Scan(&reason, &by); err != nil || reason != "handled" || by != c.dawit.StaffID.String() {
		t.Errorf("the call ended %q by %s (%v)", reason, by, err)
	}
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"request.ended", "request.ended"}) {
		t.Errorf("the events: %v", got)
	}
	// Again, nothing is left to end.
	before = c.lastEvent()
	c.as(c.abel, "POST", handled, nil, 204)
	if got := c.eventsAfter(before); len(got) != 0 {
		t.Errorf("handled again: %v", kinds(got))
	}
	if a := c.as(c.hana, "POST", handled, nil, 404); a.code() != service.CodeNoTable {
		t.Errorf("another branch's alert: %s", a.body)
	}
}

// A call is over once the waiter says so, the first as the third, or does
// something at the table; "bill please" ends with the bill (19 December 2026).
func TestACallThatIsAnswered(t *testing.T) {
	c := newCafe(t)
	c.svc.UseBills(bills{})
	want := func(what string, kinds ...string) {
		t.Helper()
		got := []string{}
		for _, r := range c.tableNow(c.sara, 1).Requests {
			got = append(got, r.Kind)
		}
		if !reflect.DeepEqual(got, append([]string{}, kinds...)) {
			t.Errorf("%s: the table has %v, want %v", what, got, kinds)
		}
	}
	p, _ := c.join(nil, c.sticker[1])
	o := c.sendOrder(p, order(line(c.tibs, 1, nil)))

	// "I handled it" on a first call. The order still waits.
	c.clock.Advance(time.Second)
	c.tap(p, "call")
	want("called", "order", "call")
	before := c.lastEvent()
	c.as(c.dawit, "POST", "/alerts/"+c.table[1].String()+"/handled", nil, 204)
	want("handled", "order")
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"request.ended"}) {
		t.Errorf("the events: %v", got)
	}

	// Called again; confirming the order answers it.
	c.clock.Advance(3 * time.Minute)
	c.tap(p, "call")
	c.as(c.dawit, "POST", "/orders/"+o.ID.String()+"/confirm", map[string]any{}, 200)
	want("confirmed")

	// Called, with the bill asked for: adding a dish answers the call only.
	c.clock.Advance(3 * time.Minute)
	c.tap(p, "call")
	c.clock.Advance(time.Second)
	c.tap(p, "bill")
	c.as(c.sara, "POST", "/tables/"+c.table[1].String()+"/orders", order(line(c.tibs, 1, nil)), 201)
	want("a manager adds a dish", "call", "bill")
	c.as(c.dawit, "POST", "/tables/"+c.table[1].String()+"/orders", order(line(c.tibs, 1, nil)), 201)
	want("the waiter adds a dish", "bill")

	var by string
	var n int
	if err := c.db.QueryRow(context.Background(), `SELECT count(*), min(ended_by::text) FROM requests
		WHERE kind = 'call' AND end_reason = 'handled'`).Scan(&n, &by); err != nil || n != 3 || by != c.dawit.StaffID.String() {
		t.Errorf("%d calls handled, by %s (%v)", n, by, err)
	}
}
