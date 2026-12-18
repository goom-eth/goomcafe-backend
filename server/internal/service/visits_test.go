package service_test

import (
	"context"
	"regexp"
	"testing"
	"time"
)

// How long a guest's phone sees a visit (the website's handoff of 16
// December 2026, A1), and what a confirmed order shows it (C1, C2).
func TestHowLongAPhoneSeesAVisit(t *testing.T) {
	c := newCafe(t)
	ctx := context.Background()

	// A confirmed order has its code, its number and its dish; a waiting one
	// no code and no number.
	p, _ := c.join(nil, c.sticker[1])
	sent := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	if sent.Code != nil || sent.Number != nil || sent.Items[0].ItemID != c.tibs {
		t.Errorf("a waiting order: code %v, number %v, dish %v", sent.Code, sent.Number, sent.Items[0].ItemID)
	}
	c.as(c.dawit, "POST", "/orders/"+sent.ID.String()+"/confirm", map[string]any{}, 200)
	v := c.visitOf(p)
	if v.Visit == nil || len(v.Orders) != 1 || v.Orders[0].Code == nil ||
		!regexp.MustCompile(`^[A-HJ-NP-Z]{4}$`).MatchString(*v.Orders[0].Code) || v.Orders[0].Items[0].ItemID != c.tibs ||
		v.Orders[0].Number == nil || *v.Orders[0].Number != 1 {
		t.Fatalf("the confirmed visit: %+v", v)
	}

	// Paid: the phone still sees it for two hours from the close.
	visit := *c.tableNow(c.dawit, 1).Visit
	if _, err := c.db.Exec(ctx,
		`UPDATE table_visits SET state = 'settled', closed_at = $2, closed_by = $3 WHERE id = $1`,
		visit.ID, c.clock.Now(), c.dawit.StaffID); err != nil {
		t.Fatal(err)
	}
	c.clock.Advance(2*time.Hour - time.Minute)
	if v := c.visitOf(p); v.Visit == nil || v.Visit.State != "settled" || len(v.Orders) != 1 {
		t.Errorf("an hour and 59 minutes after Paid: %+v", v)
	}
	c.guest(p, "GET", "/guest/visit", nil, 200)
	c.clock.Advance(time.Minute)
	if v := c.visitOf(p); v.Visit != nil || len(v.Orders) != 0 || len(v.Requests) != 0 {
		t.Errorf("two hours after Paid: %+v", v)
	}
	// Opening the sticker again shows an empty table too.
	if _, again := c.join(p, c.sticker[1]); again.Visit != nil || len(again.Orders) != 0 {
		t.Errorf("opening the sticker two hours after Paid: %+v", again)
	}

	// A bill never closed: the visit is shown while things happen in it,
	// and is over for guests six hours after the last.
	q, _ := c.join(nil, c.sticker[2])
	o := c.sendOrder(q, order(line(c.tibs, 1, nil)))
	c.as(c.dawit, "POST", "/orders/"+o.ID.String()+"/confirm", map[string]any{}, 200)
	c.clock.Advance(3 * time.Hour)
	c.tap(q, "call")
	c.clock.Advance(6*time.Hour - time.Minute)
	if v := c.visitOf(q); v.Visit == nil || len(v.Orders) != 1 {
		t.Errorf("five hours 59 minutes after the last tap: %+v", v)
	}
	c.clock.Advance(time.Minute)
	if v := c.visitOf(q); v.Visit != nil || len(v.Orders) != 0 {
		t.Errorf("six hours after the last tap: %+v", v)
	}
	// A new phone at that table starts in no visit, and sees nothing of it.
	r, fresh := c.join(nil, c.sticker[2])
	if fresh.Visit != nil || len(fresh.Orders) != 0 {
		t.Errorf("a new phone at a table left open: %+v", fresh)
	}
	if v := c.visitOf(r); v.Visit != nil || len(v.Orders) != 0 {
		t.Errorf("the new phone reads: %+v", v)
	}
	// The staff still see the open bill.
	if now := c.tableNow(c.dawit, 2); now.Visit == nil || now.Visit.State != "open" {
		t.Errorf("the staff's table: %+v", now.Visit)
	}
}
