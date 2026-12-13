package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/service"
)

// bills is paying, as live service sees it: what each visit still owes.
// A visit not named owes all it has.
type bills map[uuid.UUID]int64

func (b bills) Left(_ context.Context, _ db.Tx, visit uuid.UUID) (int64, error) {
	if left, ok := b[visit]; ok {
		return left, nil
	}
	return 1 << 40, nil
}

// Changed tells nobody: paying's own events are its tests'.
func (b bills) Changed(context.Context, db.Tx, uuid.UUID, uuid.UUID) ([]events.Event, error) {
	return nil, nil
}

// app calls a waiter app route with its Idempotency-Key ("" for none), and
// expects the status.
func (c *cafe) app(who *actor.Actor, method, path, key string, body any, status int) answer {
	c.t.Helper()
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
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rr := httptest.NewRecorder()
	c.handler(who).ServeHTTP(rr, req)
	a := answer{c.t, rr.Code, rr.Body.Bytes(), rr.Header()}
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

// refused expects the app's code.
func (a answer) refused(code apierr.Code) {
	a.t.Helper()
	if a.code() != code {
		a.t.Errorf("code %q, want %q: %s", a.code(), code, a.body)
	}
}

// orderOf is an order as the table's screen shows it.
func (c *cafe) orderOf(n int, id uuid.UUID) service.Order {
	c.t.Helper()
	for _, o := range c.tableNow(c.sara, n).Orders {
		if o.ID == id {
			return o
		}
	}
	c.t.Fatalf("table %d has no order %s", n, id)
	return service.Order{}
}

func TestTheAppConfirms(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	o := c.sendOrder(p, order(line(c.tibs, 2, nil), line(c.macchiato, 1, &c.small)))
	confirm := "/tables/" + c.table[1].String() + "/orders/" + o.ID.String() + "/confirm"

	// Somebody else's order, a table of another branch, a line that is not
	// the order's.
	c.app(c.dawit, "POST", "/tables/"+c.table[2].String()+"/orders/"+o.ID.String()+"/confirm", "", nil, 404).refused(service.CodeNoOrder)
	c.app(c.dawit, "POST", "/tables/"+c.table[1].String()+"/orders/not-an-order/confirm", "", nil, 404).refused(service.CodeNoOrder)
	c.app(c.hana, "POST", confirm, "", nil, 404).refused(service.CodeNoTable)
	c.app(c.dawit, "POST", confirm, "", map[string]any{"sold_out": []string{uuid.NewString()}}, 400).refused(apierr.CodeBadRequest)
	c.app(c.dawit, "POST", confirm, "", map[string]any{"sold_out": []string{"x"}}, 400).refused(apierr.CodeBadRequest)

	// The macchiato is sold out: its line is refused, and so it is on the
	// menu. The tibs are confirmed, and the visit opens.
	before := c.lastEvent()
	// The app's own key: 81 characters, past its draft's 80.
	key := "confirm-" + c.table[1].String() + "-" + o.ID.String()
	c.app(c.dawit, "POST", confirm, key, map[string]any{"sold_out": []uuid.UUID{o.Items[1].ID}}, 204)
	got := c.orderOf(1, o.ID)
	if got.State != "confirmed" || got.Items[0].State != "confirmed" || got.Items[1].State != "refused" || *got.Items[1].RefusedReason != "sold_out" {
		t.Errorf("the order: %+v", got)
	}
	var soldOut bool
	if err := c.db.QueryRow(context.Background(), `SELECT sold_out FROM menu_items WHERE id = $1`, c.macchiato).Scan(&soldOut); err != nil || !soldOut {
		t.Errorf("the macchiato is sold out: %v %v", soldOut, err)
	}
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"visit.opened", "order.confirmed", "request.ended", "menu.changed"}) {
		t.Errorf("the events: %v", got)
	}

	// The app retries with the same key: the same answer, nothing again.
	// Another action, or another waiter, finds it confirmed.
	before = c.lastEvent()
	c.app(c.dawit, "POST", confirm, key, map[string]any{"sold_out": []uuid.UUID{o.Items[1].ID}}, 204)
	if got := c.eventsAfter(before); len(got) != 0 {
		t.Errorf("the retry did more: %v", kinds(got))
	}
	c.app(c.dawit, "POST", confirm, "k-2", nil, 409).refused(service.CodeAlreadyConfirmed)
	c.app(c.dawit, "POST", confirm, "", nil, 409).refused(service.CodeAlreadyConfirmed)
	c.app(c.abel, "POST", confirm, key, nil, 409).refused(service.CodeAlreadyConfirmed)

	// With no body, nothing is sold out.
	o2 := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.app(c.abel, "POST", "/tables/"+c.table[1].String()+"/orders/"+o2.ID.String()+"/confirm", "", nil, 204)
	if got := c.orderOf(1, o2.ID); got.State != "confirmed" || *got.HandledBy != c.abel.StaffID {
		t.Errorf("the second order: %+v", got)
	}
}

func TestTheAppChangesALine(t *testing.T) {
	c := newCafe(t)
	b := bills{}
	c.svc.UseBills(b)
	p, _ := c.join(nil, c.sticker[1])
	o := c.sendOrder(p, order(line(c.tibs, 2, nil), line(c.macchiato, 1, &c.small)))
	tibs, macchiato := o.Items[0].ID, o.Items[1].ID
	at := func(order, item uuid.UUID) string {
		return "/tables/" + c.table[1].String() + "/orders/" + order.String() + "/lines/" + item.String()
	}
	qty := func(n int) map[string]any { return map[string]any{"qty": n} }

	// Before it is confirmed, any number from 1 to 99; 0 takes it off.
	before := c.lastEvent()
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(99), 204)
	c.app(c.dawit, "PUT", at(o.ID, macchiato), "", qty(0), 204)
	got := c.orderOf(1, o.ID)
	if got.State != "waiting" || got.Items[0].Quantity != 99 || got.Items[1].State != "refused" || *got.Items[1].RefusedReason != "removed" {
		t.Errorf("the order: %+v", got)
	}
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"order.changed", "order.changed"}) {
		t.Errorf("the events: %v", got)
	}
	for _, bad := range []any{qty(100), qty(-1), map[string]any{}, map[string]any{"qty": 2, "more": 1}} {
		c.app(c.dawit, "PUT", at(o.ID, tibs), "", bad, 400).refused(apierr.CodeBadRequest)
	}
	c.app(c.dawit, "PUT", at(o.ID, macchiato), "", qty(1), 404).refused(service.CodeNoOrder)
	c.app(c.dawit, "PUT", at(o.ID, uuid.New()), "", qty(1), 404).refused(service.CodeNoOrder)
	c.app(c.hana, "PUT", at(o.ID, tibs), "", qty(1), 404).refused(service.CodeNoTable)

	// Confirmed, the line only goes down. The bill follows.
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(3), 204)
	c.app(c.dawit, "POST", "/tables/"+c.table[1].String()+"/orders/"+o.ID.String()+"/confirm", "", nil, 204)
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(4), 409).refused(service.CodeAlreadyConfirmed)
	// The database keeps the same rules.
	for _, change := range []string{`quantity = 4`, `quantity = 100`, `unit_price_cents = 1`} {
		if _, err := c.db.Exec(context.Background(), `UPDATE order_items SET `+change+` WHERE id = $1`, tibs); err == nil {
			t.Errorf("the database took %s", change)
		}
	}
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(3), 204)
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(2), 204)
	got = c.orderOf(1, o.ID)
	if got.Items[0].Quantity != 2 || got.TotalCents != 2*48000 {
		t.Errorf("two tibs: %+v", got)
	}

	// What is paid stays paid: 48000 left, so one more tibs off is the
	// most.
	visit := *got.VisitID
	b[visit] = 48000 - 1
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(1), 409).refused(service.CodeAlreadyPaid)
	b[visit] = 48000
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(1), 204)

	// 0: not available, off the bill. It changes no more.
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(0), 204)
	got = c.orderOf(1, o.ID)
	if it := got.Items[0]; it.State != "cancelled" || *it.CancelledBy != c.dawit.StaffID || *it.CancelReason != "Not available" || it.Quantity != 1 {
		t.Errorf("the tibs, not available: %+v", it)
	}
	c.app(c.dawit, "PUT", at(o.ID, tibs), "", qty(1), 404).refused(service.CodeNoOrder)

	// An order that waits with its last line taken off is refused.
	o2 := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	before = c.lastEvent()
	c.app(c.abel, "PUT", at(o2.ID, o2.Items[0].ID), "", qty(0), 204)
	if got := c.orderOf(1, o2.ID); got.State != "refused" || *got.HandledBy != c.abel.StaffID {
		t.Errorf("the second order: %+v", got)
	}
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"order.refused", "request.ended"}) {
		t.Errorf("the events of the second order: %v", got)
	}
	c.app(c.abel, "PUT", at(o2.ID, o2.Items[0].ID), "", qty(1), 404).refused(service.CodeNoOrder)

	// The record keeps each change.
	var changes int
	if err := c.db.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'order_item.changed'`).Scan(&changes); err != nil || changes != 7 {
		t.Errorf("%d changes recorded (%v)", changes, err)
	}
}

func TestTheAppTakesAnOrderByMouth(t *testing.T) {
	c := newCafe(t)
	byMouth := "/tables/" + c.table[2].String() + "/by-mouth"
	lines := func(l ...map[string]any) map[string]any { return map[string]any{"lines": l} }
	l := func(item uuid.UUID, size *uuid.UUID, qty int) map[string]any {
		return map[string]any{"item_id": item, "size_id": size, "qty": qty}
	}

	before := c.lastEvent()
	c.app(c.dawit, "POST", byMouth, "k-1", lines(l(c.tibs, nil, 99), l(c.macchiato, &c.large, 1)), 204)
	c.app(c.dawit, "POST", byMouth, "k-1", lines(l(c.tibs, nil, 99), l(c.macchiato, &c.large, 1)), 204)
	now := c.tableNow(c.dawit, 2)
	if len(now.Orders) != 1 || now.Orders[0].State != "confirmed" || now.Orders[0].Source != "waiter" || now.Visit == nil ||
		now.Orders[0].Items[0].Quantity != 99 || *now.Orders[0].Items[1].SizeName != "Large" {
		t.Fatalf("table 2: %+v", now)
	}
	if got := kinds(c.eventsAfter(before)); !reflect.DeepEqual(got, []string{"visit.opened", "order.added"}) {
		t.Errorf("the events: %v", got)
	}
	// Another waiter's same key is another action.
	c.app(c.abel, "POST", byMouth, "k-1", lines(l(c.tibs, nil, 1)), 204)
	if now := c.tableNow(c.dawit, 2); len(now.Orders) != 2 {
		t.Errorf("Abel's order: %d orders", len(now.Orders))
	}

	for _, bad := range []struct {
		who    *actor.Actor
		body   any
		status int
		code   apierr.Code
	}{
		{c.dawit, lines(l(c.piassaItem, nil, 1)), 404, service.CodeNoItem},
		{c.dawit, lines(l(c.offDish, nil, 1)), 404, service.CodeNoItem},
		{c.dawit, lines(l(c.hidden, nil, 1)), 404, service.CodeNoItem},
		{c.dawit, map[string]any{"lines": []map[string]any{{"item_id": "x", "qty": 1}}}, 404, service.CodeNoItem},
		{c.dawit, lines(l(c.shiro, nil, 1)), 409, service.CodeSoldOut},
		{c.dawit, lines(l(c.macchiato, nil, 1)), 400, apierr.CodeBadRequest},
		{c.dawit, lines(l(c.macchiato, &c.offSize, 1)), 400, apierr.CodeBadRequest},
		{c.dawit, lines(l(c.tibs, nil, 100)), 400, apierr.CodeBadRequest},
		{c.dawit, lines(l(c.tibs, nil, 0)), 400, apierr.CodeBadRequest},
		{c.dawit, lines(), 400, apierr.CodeBadRequest},
		{c.hana, lines(l(c.piassaItem, nil, 1)), 404, service.CodeNoTable},
	} {
		c.app(bad.who, "POST", byMouth, "", bad.body, bad.status).refused(bad.code)
	}
}

func TestAnyWaiterMarksSoldOut(t *testing.T) {
	c := newCafe(t)
	soldOut := func(item uuid.UUID) string { return "/menu/items/" + item.String() + "/sold-out" }
	is := func(item uuid.UUID) bool {
		var v bool
		if err := c.db.QueryRow(context.Background(), `SELECT sold_out FROM menu_items WHERE id = $1`, item).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	before := c.lastEvent()
	c.app(c.abel, "PUT", soldOut(c.tibs), "", map[string]any{"sold_out": true}, 204)
	c.app(c.abel, "PUT", soldOut(c.tibs), "", map[string]any{"sold_out": true}, 204)
	if !is(c.tibs) {
		t.Error("the tibs are not sold out")
	}
	got := c.eventsAfter(before)
	if !reflect.DeepEqual(kinds(got), []string{"menu.changed"}) || !got[0].AllWaiters || !got[0].AllGuests {
		t.Errorf("the events: %+v", got)
	}
	// A guest can no longer order them.
	p, _ := c.join(nil, c.sticker[1])
	if a := c.guest(p, "POST", "/guest/orders", order(line(c.tibs, 1, nil)), 409); a.code() != service.CodeItemSoldOut {
		t.Errorf("a guest orders tibs: %s", a.body)
	}

	c.app(c.dawit, "PUT", soldOut(c.shiro), "", map[string]any{"sold_out": false}, 204)
	c.app(c.sara, "PUT", soldOut(c.tibs), "", map[string]any{"sold_out": false}, 204)
	if is(c.shiro) || is(c.tibs) {
		t.Error("shiro or tibs still sold out")
	}
	var marks int
	if err := c.db.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'menu_item.sold_out'`).Scan(&marks); err != nil || marks != 3 {
		t.Errorf("%d marks recorded (%v)", marks, err)
	}

	c.app(c.dawit, "PUT", soldOut(c.piassaItem), "", map[string]any{"sold_out": true}, 404).refused(service.CodeNoItem)
	c.app(c.dawit, "PUT", soldOut(c.offDish), "", map[string]any{"sold_out": true}, 404).refused(service.CodeNoItem)
	c.app(c.dawit, "PUT", "/menu/items/x/sold-out", "", map[string]any{"sold_out": true}, 404).refused(service.CodeNoItem)
	c.app(c.dawit, "PUT", soldOut(c.tibs), "", map[string]any{}, 400).refused(apierr.CodeBadRequest)
	c.app(c.owner, "PUT", soldOut(c.tibs), "", map[string]any{"sold_out": true}, 403)
}
