package service_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/service"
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

// A dish moved to another table keeps its number, and the table shows both; what
// that table orders next has the table's own (19 December 2026).
func TestAMovedDishKeepsItsNumber(t *testing.T) {
	c := newCafe(t)
	c.svc.UseBills(bills{})
	// Each a moment after what came before it.
	send := func(p *phone) service.GuestOrder {
		t.Helper()
		c.clock.Advance(time.Second)
		return c.sendOrder(p, order(line(c.tibs, 2, nil)))
	}
	numbersAt := func(n int) []int {
		t.Helper()
		var out []int
		rows, err := c.db.Query(context.Background(), `SELECT o.day_number FROM orders o JOIN table_visits v ON v.id = o.visit_id
			WHERE v.table_id = $1 AND v.state IN ('open', 'bill') ORDER BY o.sent_at, o.id`, c.table[n])
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var got int
			if err := rows.Scan(&got); err != nil {
				t.Fatal(err)
			}
			out = append(out, got)
		}
		return out
	}
	want := func(what string, table int, numbers ...int) {
		t.Helper()
		if got := numbersAt(table); !slices.Equal(got, numbers) {
			t.Errorf("%s: table %d has %v, want %v", what, table, got, numbers)
		}
	}
	confirm := func(order uuid.UUID) {
		t.Helper()
		c.as(c.dawit, "POST", "/orders/"+order.String()+"/confirm", map[string]any{}, 200)
	}
	move := func(from, to int, order uuid.UUID) {
		t.Helper()
		// One of its two dishes, by the manager.
		c.clock.Advance(time.Second)
		err := c.svc.MoveItems(actor.With(context.Background(), *c.sara), c.sara.StaffID, c.table[from], c.table[to],
			[]service.Moved{{Order: order, Line: 0, Quantity: 1}})
		if err != nil {
			t.Fatal(err)
		}
	}
	one, _ := c.join(nil, c.sticker[1])
	two, _ := c.join(nil, c.sticker[2])
	a, b := send(one), send(two)
	confirm(a.ID)
	confirm(b.ID)

	move(1, 2, a.ID)
	want("after the move", 1, 1)
	want("after the move", 2, 2, 1)

	// Both tables order again: each has its own number.
	more, again := send(two), send(one)
	confirm(more.ID)
	confirm(again.ID)
	want("table 2 orders again", 2, 2, 1, 2)
	want("table 1 orders again", 1, 1, 1)

	// To a free table: it shows the dish's, and its own guests get a new one.
	move(1, 4, again.ID)
	want("a free table with a dish moved to it", 4, 1)
	four, _ := c.join(nil, c.sticker[4])
	own := send(four)
	confirm(own.ID)
	want("its own guests order", 4, 1, 3)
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
