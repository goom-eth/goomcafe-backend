package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func (c *cafe) number(order uuid.UUID) int {
	c.t.Helper()
	var n int
	if err := c.db.QueryRow(context.Background(), `SELECT day_number FROM orders WHERE id = $1`, order).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

// One number for a table's whole visit (decided 19 December 2026): from the
// first order until the bill is settled, at whichever table the guests sit.
func TestATableHasOneNumberUntilItsBillIsSettled(t *testing.T) {
	c := newCafe(t)
	confirm := func(order uuid.UUID) {
		t.Helper()
		c.as(c.dawit, "POST", "/orders/"+order.String()+"/confirm", map[string]any{}, 200)
	}
	want := func(what string, order uuid.UUID, n int) {
		t.Helper()
		if got := c.number(order); got != n {
			t.Errorf("%s: number %d, want %d", what, got, n)
		}
	}
	tibs := order(line(c.tibs, 1, nil))

	// Two phones at table 1, before any waiter came; then a phone at table 2.
	abebe, _ := c.join(nil, c.sticker[1])
	kebede, _ := c.join(nil, c.sticker[1])
	first, beside := c.sendOrder(abebe, tibs), c.sendOrder(kebede, order(line(c.tibs, 2, nil)))
	other, _ := c.join(nil, c.sticker[2])
	two := c.sendOrder(other, tibs)
	want("table 1, the first order", first.ID, 1)
	want("table 1, another phone before it is confirmed", beside.ID, 1)
	want("table 2", two.ID, 2)
	confirm(first.ID)
	confirm(beside.ID)
	confirm(two.ID)

	// Ordering again: the same number, waiting and once confirmed.
	again := c.sendOrder(abebe, order(line(c.tibs, 3, nil)))
	want("table 1 orders again", again.ID, 1)
	confirm(again.ID)
	if v := c.visitOf(abebe); len(v.Orders) != 3 {
		t.Fatalf("the phone sees %+v", v.Orders)
	} else {
		for _, o := range v.Orders {
			if o.Number == nil || *o.Number != 1 {
				t.Errorf("the phone sees order %s as %v, want 1", o.ID, o.Number)
			}
		}
	}

	// They change tables: the number goes with them.
	c.app(c.dawit, "POST", "/tables/"+c.table[1].String()+"/move", "", map[string]any{"to_table_id": c.table[4].String()}, 204)
	want("at table 4, what they had", first.ID, 1)
	late := c.sendOrder(abebe, order(line(c.tibs, 4, nil)))
	want("at table 4, one more", late.ID, 1)

	// Settled while one more waits: confirmed after it, that one opens a new
	// visit, with a new number.
	visit := *c.tableNow(c.sara, 4).Visit
	if err := c.settle(visit.ID, c.dawit.StaffID); err != nil {
		t.Fatal(err)
	}
	want("settled", first.ID, 1)
	if c.orderOf(4, late.ID).State == "waiting" {
		confirm(late.ID)
		want("confirmed after the bill was settled", late.ID, 3)
	}

	// The next guests of table 1.
	next, _ := c.join(nil, c.sticker[1])
	want("the next guests of table 1", c.sendOrder(next, tibs).ID, c.last())
}

// last is the newest number given today: a new table's.
func (c *cafe) last() int {
	c.t.Helper()
	var n int
	if err := c.db.QueryRow(context.Background(), `SELECT last FROM order_numbers WHERE branch_id = $1 ORDER BY day DESC LIMIT 1`, c.bole).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}
