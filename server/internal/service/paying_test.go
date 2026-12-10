package service_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/db"
)

// settle settles the visit as package payments does: in its transaction,
// with the events recorded last.
func (c *cafe) settle(visit uuid.UUID, by uuid.UUID) error {
	ctx := context.Background()
	return c.db.InTx(ctx, func(tx db.Tx) error {
		list, err := c.svc.Settle(ctx, tx, visit, by)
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
