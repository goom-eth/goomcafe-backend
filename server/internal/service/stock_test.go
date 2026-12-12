package service_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/service"
)

// stockSeen stands for package stock: it notes what live service asks of
// it, and when. What the stock does is tested in package stock, and through
// the server in package app.
type stockSeen struct {
	calls []string
	at    []time.Time
}

func (s *stockSeen) Sell(_ context.Context, _ db.Tx, lines []uuid.UUID, by uuid.UUID, at time.Time) error {
	s.calls = append(s.calls, fmt.Sprintf("sell %v by %s", lines, by))
	s.at = append(s.at, at)
	return nil
}

func (s *stockSeen) PutBack(_ context.Context, _ db.Tx, line uuid.UUID, from, to int32, by uuid.UUID, at time.Time) error {
	s.calls = append(s.calls, fmt.Sprintf("back %s %d to %d by %s", line, from, to, by))
	s.at = append(s.at, at)
	return nil
}

// TestTheStockFollowsTheLines: confirming lines sells them, once; cancelling
// some or all of a confirmed line puts that part back; nothing else moves
// the stock.
func TestTheStockFollowsTheLines(t *testing.T) {
	c := newCafe(t)
	seen := &stockSeen{}
	c.svc.UseStock(seen)
	b := bills{}
	c.svc.UseBills(b)
	expect := func(step string, want ...string) {
		t.Helper()
		if !reflect.DeepEqual(seen.calls, want) && (len(seen.calls) != 0 || len(want) != 0) {
			t.Errorf("%s: the stock was asked\n  %v\nwant\n  %v", step, seen.calls, want)
		}
		for _, at := range seen.at {
			if !at.Equal(c.clock.Now()) {
				t.Errorf("%s: at %v, not now", step, at)
			}
		}
		seen.calls, seen.at = nil, nil
	}
	sell := func(by uuid.UUID, lines ...uuid.UUID) string { return fmt.Sprintf("sell %v by %s", lines, by) }
	back := func(line uuid.UUID, from, to int, by uuid.UUID) string {
		return fmt.Sprintf("back %s %d to %d by %s", line, from, to, by)
	}

	// A guest's order: a line that waits changes nothing; confirming sells
	// the lines confirmed, not the one refused.
	p, _ := c.join(nil, c.sticker[1])
	o := c.sendOrder(p, order(line(c.tibs, 2, nil, c.injera), line(c.macchiato, 1, &c.small)))
	tibs, macchiato := o.Items[0].ID, o.Items[1].ID
	at := func(item uuid.UUID) string {
		return "/tables/" + c.table[1].String() + "/orders/" + o.ID.String() + "/lines/" + item.String()
	}
	c.app(c.dawit, "PUT", at(tibs), "", map[string]any{"qty": 3}, 204)
	expect("a line that waits")
	c.as(c.dawit, "POST", "/orders/"+o.ID.String()+"/confirm", refuse(macchiato, "other"), 200)
	expect("confirming", sell(c.dawit.StaffID, tibs))

	// The waiter app takes some of it off, then all: each part comes back.
	c.clock.Advance(time.Minute)
	c.app(c.dawit, "PUT", at(tibs), "", map[string]any{"qty": 1}, 204)
	expect("3 tibs to 1", back(tibs, 3, 1, c.dawit.StaffID))
	c.app(c.dawit, "PUT", at(tibs), "", map[string]any{"qty": 1}, 204)
	expect("1 tibs to 1")
	// What would take the bill below what is paid is refused, and moves
	// nothing.
	visit := *c.orderOf(1, o.ID).VisitID
	b[visit] = 100
	c.app(c.dawit, "PUT", at(tibs), "", map[string]any{"qty": 0}, 409)
	expect("refused as paid")
	delete(b, visit)
	c.app(c.dawit, "PUT", at(tibs), "", map[string]any{"qty": 0}, 204)
	expect("1 tibs to 0", back(tibs, 1, 0, c.dawit.StaffID))

	// An order refused whole sells nothing.
	refused := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.as(c.dawit, "POST", "/orders/"+refused.ID.String()+"/confirm", refuse(refused.Items[0].ID, "other"), 200)
	expect("an order refused whole")

	// By mouth, the lines are sold at once; the same order again sells
	// nothing more.
	c.clock.Advance(time.Minute)
	body := order(line(c.macchiato, 3, &c.large, c.noSugar), line(c.tibs, 1, nil))
	var byMouth service.Order
	c.as(c.abel, "POST", "/tables/"+c.table[3].String()+"/orders", body, 201).decode(&byMouth)
	expect("by mouth", sell(c.abel.StaffID, byMouth.Items[0].ID, byMouth.Items[1].ID))
	c.as(c.abel, "POST", "/tables/"+c.table[3].String()+"/orders", body, 200)
	expect("by mouth again")

	// A manager cancels one of 3: that part comes back. More than it has
	// moves nothing. Then the rest: all of it comes back. Cancelled, it is
	// not cancelled again.
	c.clock.Advance(time.Minute)
	cancel := "/order-items/" + byMouth.Items[0].ID.String() + "/cancel"
	c.as(c.sara, "POST", cancel, map[string]any{"reason": "Spilt", "quantity": 4}, 422)
	expect("4 of 3")
	c.as(c.sara, "POST", cancel, map[string]any{"reason": "One spilt", "quantity": 1}, 200)
	expect("a manager cancels one of 3", back(byMouth.Items[0].ID, 3, 2, c.sara.StaffID))
	c.as(c.sara, "POST", cancel, map[string]any{"reason": "Spilt"}, 200)
	expect("a manager cancels the rest", back(byMouth.Items[0].ID, 2, 0, c.sara.StaffID))
	c.as(c.sara, "POST", cancel, map[string]any{"reason": "Spilt"}, 409)
	expect("cancelled again")
}
