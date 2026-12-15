package payments_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify/partnertest"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
)

func (c *cafe) myDay(who *actor.Actor, day string) payments.MyDay {
	c.t.Helper()
	a := c.do(who, "GET", "/me/day"+day, nil)
	if a.status != http.StatusOK {
		c.t.Fatalf("my day: %d %s", a.status, a.body)
	}
	var out payments.MyDay
	a.decode(&out)
	return out
}

func (c *cafe) myPayments(who *actor.Actor, day string) []payments.DayPayment {
	c.t.Helper()
	a := c.do(who, "GET", "/me/payments"+day, nil)
	if a.status != http.StatusOK {
		c.t.Fatalf("my payments: %d %s", a.status, a.body)
	}
	var out []payments.DayPayment
	a.decode(&out)
	return out
}

// Dawit's day at Bole, 20:00 in Addis Ababa: two tables he confirmed and
// settled, one more he paid in part, and the cash Sara moved; a guest who
// waited 90 seconds for him, and one who had to call him again.
func TestMyDay(t *testing.T) {
	c := newCafe(t)
	c.do(c.owner, "GET", "/me/day", nil).refused(http.StatusForbidden, apierr.CodeForbidden)
	c.do(c.dawit, "GET", "/me/day?day=tomorrow", nil).refused(http.StatusBadRequest, apierr.CodeBadRequest)
	if got := c.myDay(c.dawit, ""); got.Sales != 0 || got.Recent == nil || len(got.Recent) != 0 || got.Stars != nil {
		t.Errorf("an empty day: %+v", got)
	}

	// 900 on 860 by bank at table 7: closed. 300 cash and 100 not checked
	// on 400 at table 8: closed. 100 cash on 200 at table 9, moved by Sara
	// to table 10.
	seven, eight, nine, ten := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 40000), c.visit(c.bole, 9, 20000), c.visit(c.bole, 10, 30000)
	c.partner.Answer(partnertest.Verified(90000, "telebirr", "CK11DAY001"))
	c.check(c.dawit, seven, receipt("CK11DAY001"))
	for _, pay := range []map[string]any{byHand("cash", 30000, ""), byHand("not_checked", 10000, "telebirr")} {
		c.clock.Advance(time.Minute)
		c.payByHand(c.dawit, eight, pay, 201)
	}
	c.clock.Advance(time.Minute)
	moved := c.payByHand(c.dawit, nine, byHand("cash", 10000, ""), 201)
	if a := c.do(c.sara, "POST", "/payments/"+moved.Payment.ID.String()+"/move", map[string]any{"to_visit_id": ten, "reason": "Paid for table 10"}); a.status != 200 {
		t.Fatalf("move: %d %s", a.status, a.body)
	}
	// Sara's own cash is hers.
	c.payByHand(c.sara, c.visit(c.bole, 11, 5000), byHand("cash", 5000, ""), 201)
	// A guest's order waited 90 seconds for Dawit; a guest called him twice.
	phone, table := uuid.New(), c.tableOf(seven)
	c.exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, seen_at) VALUES ($1, 'hash', $2, $3, 'sticker', $4)`,
		phone, c.bole, table, c.clock.Now())
	c.exec(`INSERT INTO orders (branch_id, table_id, visit_id, source, client_id, guest_device_id, state, sent_at, handled_by, handled_at)
		VALUES ($1, $2, $3, 'guest', gen_random_uuid(), $4, 'confirmed', $5, $6, $7)`,
		c.bole, table, seven, phone, c.clock.Now().Add(-90*time.Second), c.dawit.StaffID, c.clock.Now())
	c.exec(`INSERT INTO requests (branch_id, table_id, kind, waiter_id, taps, state, opened_at, last_tap_at) VALUES
		($1, $2, 'call', $4, 2, 'called_again', $5, $5), ($1, $3, 'call', $4, 1, 'open', $5, $5)`,
		c.bole, table, c.tableOf(eight), c.dawit.StaffID, c.clock.Now())

	got := c.myDay(c.dawit, "?day=today")
	// Every visit's items are Dawit's orders: 860 + 400 + 200 + 300 + 50.
	if got.Sales != 181000 || got.Tips != 4000 || got.TablesSettled != 2 || got.Stars != nil || got.Ratings != 0 ||
		got.AverageConfirmSeconds != 90 || got.CalledAgain != 1 || got.VerifiedCount != 1 || got.CashCount != 2 || got.NotCheckedCount != 1 {
		t.Errorf("Dawit's day = %+v", got)
	}
	list := c.myPayments(c.dawit, "")
	if len(list) != 4 || len(got.Recent) != 4 {
		t.Fatalf("Dawit's payments = %+v, recent %+v", list, got.Recent)
	}
	// Newest first: the cash moved is at table 10, where it went.
	first, last := list[0], list[3]
	if first.TableName != "T10" || first.Method != "cash" || first.Amount != 10000 || first.Bank != nil || *first.By != "Dawit Bekele" ||
		last.TableName != "T7" || last.Method != "checked" || *last.Bank != "telebirr" || *last.Reference != "CK11DAY001" || last.Tip != 4000 {
		t.Errorf("first %+v, last %+v", first, last)
	}
	// Who paid is the row's title in the app (0.27.2); cash has no payer.
	if last.Payer == nil || *last.Payer != "Abebe Kebede" || first.Payer != nil {
		t.Errorf("payers: first %v, last %v", first.Payer, last.Payer)
	}
	if got := c.myDay(c.sara, ""); got.CashCount != 1 || got.Sales != 0 || got.TablesSettled != 1 {
		t.Errorf("Sara's day = %+v", got)
	}

	// Past midnight in Addis Ababa, all of it is yesterday's.
	c.clock.Advance(4*time.Hour + time.Minute)
	if got := c.myDay(c.dawit, ""); got.Sales != 0 || len(got.Recent) != 0 || got.TablesSettled != 0 {
		t.Errorf("the next day = %+v", got)
	}
	if got := c.myPayments(c.dawit, "?day=yesterday"); len(got) != 4 {
		t.Errorf("yesterday's payments = %+v", got)
	}
}

// The guests' stars on My day (GOO-55): the ones given to the caller in the
// day, their average to one decimal. Yesterday's and another person's are
// not the caller's day.
func TestMyDaysStars(t *testing.T) {
	c := newCafe(t)
	seven := c.visit(c.bole, 7, 86000)
	var table uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT table_id FROM table_visits WHERE id = $1`, seven).Scan(&table); err != nil {
		t.Fatal(err)
	}
	now := c.clock.Now()
	for _, r := range []struct {
		waiter uuid.UUID
		stars  int
		at     time.Time
	}{
		{c.dawit.StaffID, 5, now}, {c.dawit.StaffID, 4, now}, {c.dawit.StaffID, 4, now.Add(-time.Hour)},
		{c.dawit.StaffID, 1, now.AddDate(0, 0, -1)}, {c.sara.StaffID, 1, now},
	} {
		phone := uuid.New()
		c.exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
			VALUES ($1, $2, $3, $4, 'sticker', $5, $6)`, phone, phone.String(), c.bole, table, seven, now)
		c.exec(`INSERT INTO ratings (branch_id, visit_id, guest_device_id, waiter_id, stars, rated_at)
			VALUES ($1, $2, $3, $4, $5, $6)`, c.bole, seven, phone, r.waiter, r.stars, r.at)
	}
	if got := c.myDay(c.dawit, ""); got.Stars == nil || *got.Stars != 4.3 || got.Ratings != 3 {
		t.Errorf("today: %v stars from %d ratings", got.Stars, got.Ratings)
	}
	if got := c.myDay(c.dawit, "?day=yesterday"); got.Stars == nil || *got.Stars != 1 || got.Ratings != 1 {
		t.Errorf("yesterday: %v stars from %d ratings", got.Stars, got.Ratings)
	}
}
