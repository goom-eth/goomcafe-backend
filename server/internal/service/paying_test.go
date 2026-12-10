package service_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/db"
)

// settle settles the visit as package payments does.
func (c *cafe) settle(visit uuid.UUID, by uuid.UUID) error {
	return c.inTx(func(ctx context.Context, tx db.Tx) ([]events.Event, error) { return c.svc.Settle(ctx, tx, visit, by) })
}

// A paid visit closes: its call and "bill please" end, settled by the
// waiter who took the last payment. An order that waits keeps its request,
// and confirming it opens the table's next visit.
func TestSettlingAVisit(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[2])
	first := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.as(c.dawit, "POST", "/orders/"+first.ID.String()+"/confirm", map[string]any{}, 200)
	bill, call := c.tap(p, "bill"), c.tap(p, "call")
	waiting := c.sendOrder(p, order(line(c.macchiato, 1, &c.small)))
	visit := c.tableNow(c.dawit, 2).Visit.ID
	start := c.lastEvent()

	if err := c.settle(visit, c.abel.StaffID); err != nil {
		t.Fatal(err)
	}
	got := c.eventsAfter(start)
	if !reflect.DeepEqual(kinds(got), []string{"visit.settled", "request.ended", "request.ended"}) {
		t.Fatalf("the events: %v", kinds(got))
	}
	phone := c.phoneID(p)
	for _, e := range got {
		if !reflect.DeepEqual(e.Waiters, ids(c.dawit.StaffID)) || !reflect.DeepEqual(e.Guests, ids(phone)) {
			t.Errorf("%s goes to %v and %v", e.Kind, e.Waiters, e.Guests)
		}
	}
	by := " by " + c.abel.StaffID.String()
	if c.ending(bill.ID) != "ended settled"+by || c.ending(call.ID) != "ended settled"+by {
		t.Errorf("bill please: %s; call: %s", c.ending(bill.ID), c.ending(call.ID))
	}
	if v := c.visitOf(p); v.Visit == nil || v.Visit.State != "settled" {
		t.Errorf("the phone shows %+v", v.Visit)
	}
	table := c.tableNow(c.dawit, 2)
	if table.Visit != nil || len(table.Requests) != 1 || table.Requests[0].Kind != "order" {
		t.Errorf("table 2 after: %+v", table)
	}

	// A visit is settled once.
	if err := c.settle(visit, c.dawit.StaffID); err == nil {
		t.Error("a settled visit settled again")
	}

	// The order that waited opens the next visit.
	c.as(c.dawit, "POST", "/orders/"+waiting.ID.String()+"/confirm", map[string]any{}, 200)
	next := c.tableNow(c.dawit, 2).Visit
	if next == nil || next.ID == visit || next.State != "open" || next.TotalCents != 4000 {
		t.Errorf("the next visit: %+v", next)
	}
}

// inTx runs one of service's parts for payments, as payments does: in its
// transaction, with the events recorded last.
func (c *cafe) inTx(part func(context.Context, db.Tx) ([]events.Event, error)) error {
	ctx := context.Background()
	return c.db.InTx(ctx, func(tx db.Tx) error {
		list, err := part(ctx, tx)
		if err != nil {
			return err
		}
		for _, e := range list {
			if err := events.New(c.clock).Record(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

// A visit whose guests left without paying closes: its call and "bill
// please" end, cleared by the manager who closed it.
func TestClosingAVisitUnpaid(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[2])
	first := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.as(c.dawit, "POST", "/orders/"+first.ID.String()+"/confirm", map[string]any{}, 200)
	bill := c.tap(p, "bill")
	visit := c.tableNow(c.dawit, 2).Visit.ID
	start := c.lastEvent()

	err := c.inTx(func(ctx context.Context, tx db.Tx) ([]events.Event, error) {
		return c.svc.CloseUnpaid(ctx, tx, visit, c.abel.StaffID)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(c.eventsAfter(start)); !reflect.DeepEqual(got, []string{"visit.closed_unpaid", "request.ended"}) {
		t.Fatalf("the events: %v", got)
	}
	if c.ending(bill.ID) != "ended cleared by "+c.abel.StaffID.String() {
		t.Errorf("bill please: %s", c.ending(bill.ID))
	}
	if v := c.visitOf(p); v.Visit == nil || v.Visit.State != "closed_unpaid" {
		t.Errorf("the phone shows %+v", v.Visit)
	}
	if c.tableNow(c.dawit, 2).Visit != nil {
		t.Error("table 2 still has the visit")
	}
	err = c.inTx(func(ctx context.Context, tx db.Tx) ([]events.Event, error) {
		return c.svc.CloseUnpaid(ctx, tx, visit, c.abel.StaffID)
	})
	if err == nil {
		t.Error("a closed visit closed again")
	}
}

// A settled visit that owes again opens at the bill stage.
func TestReopeningASettledVisit(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[2])
	first := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.as(c.dawit, "POST", "/orders/"+first.ID.String()+"/confirm", map[string]any{}, 200)
	visit := c.tableNow(c.dawit, 2).Visit.ID
	reopen := func(ctx context.Context, tx db.Tx) ([]events.Event, error) { return c.svc.Reopen(ctx, tx, visit) }
	if err := c.inTx(reopen); err == nil {
		t.Error("an open visit reopened")
	}
	if err := c.settle(visit, c.dawit.StaffID); err != nil {
		t.Fatal(err)
	}
	start := c.lastEvent()
	if err := c.inTx(reopen); err != nil {
		t.Fatal(err)
	}
	if got := kinds(c.eventsAfter(start)); !reflect.DeepEqual(got, []string{"visit.reopened"}) {
		t.Errorf("the events: %v", got)
	}
	if v := c.tableNow(c.dawit, 2).Visit; v == nil || v.ID != visit || v.State != "bill" || v.ClosedAt != nil || v.BillAskedAt == nil {
		t.Errorf("table 2: %+v", v)
	}
}
