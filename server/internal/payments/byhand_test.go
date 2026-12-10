package payments_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify/partnertest"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
)

func byHand(kind string, amount int64, bank string) map[string]any {
	body := map[string]any{"client_id": uuid.NewString(), "kind": kind, "amount_cents": amount}
	if bank != "" {
		body["bank"] = bank
	}
	return body
}

func (c *cafe) payByHand(who *actor.Actor, visit uuid.UUID, body map[string]any, status int) payments.PaymentAnswer {
	c.t.Helper()
	a := c.do(who, "POST", "/visits/"+visit.String()+"/payments", body)
	if a.status != status {
		c.t.Fatalf("pay by hand: %d %s", a.status, a.body)
	}
	var out payments.PaymentAnswer
	a.decode(&out)
	return out
}

// Cash closes a table, split like any payment, and is marked as cash.
func TestCashClosesATable(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	got := c.payByHand(c.dawit, v, byHand("cash", 87000, ""), 201)
	p := got.Payment
	if !got.Settled || got.DueCents != 0 || p.Kind != "cash" || p.Bank != nil || p.Reference != nil || p.PayerName != nil ||
		p.SalesCents != 86000 || p.RoundingCents != 1000 || p.TakenBy != c.dawit.StaffID {
		t.Errorf("cash: %+v", got)
	}
	if c.service.by(v) != c.dawit.StaffID {
		t.Error("the visit was not settled by Dawit")
	}
	if b := c.bill(v); b.State != "settled" || len(b.Payments) != 1 || b.Payments[0].Kind != "cash" {
		t.Errorf("bill = %+v", b)
	}
}

// "Paid, not checked" closes a table too, naming the bank, and is never
// marked as checked.
func TestPaidNotChecked(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	got := c.payByHand(c.dawit, v, byHand("not_checked", 90000, "telebirr"), 201)
	p := got.Payment
	if !got.Settled || p.Kind != "not_checked" || p.Bank == nil || *p.Bank != "telebirr" || p.Reference != nil ||
		p.PaidAt != nil || p.TipCents != 4000 {
		t.Errorf("not checked: %+v", got)
	}
	if n := len(c.partner.Checks()); n != 0 {
		t.Errorf("Goom Verify was asked %d times", n)
	}
}

// Two receipts and cash close a table at 0.
func TestTwoReceiptsAndCash(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.partner.Answer(partnertest.Verified(30000, "telebirr", "CK11MIX001"), partnertest.Verified(30000, "telebirr", "CK11MIX002"))
	c.check(c.dawit, v, receipt("CK11MIX001"))
	c.check(c.dawit, v, receipt("CK11MIX002"))
	c.clock.Advance(time.Minute)
	got := c.payByHand(c.dawit, v, byHand("cash", 26000, ""), 201)
	if !got.Settled || got.DueCents != 0 {
		t.Errorf("cash: %+v", got)
	}
	b := c.bill(v)
	kinds := []string{b.Payments[0].Kind, b.Payments[1].Kind, b.Payments[2].Kind}
	if b.PaidCents != 86000 || kinds[0] != "bank_checked" || kinds[1] != "bank_checked" || kinds[2] != "cash" {
		t.Errorf("bill = %+v", b)
	}
}

// Paying less leaves the visit open, showing what is left.
func TestPayingLess(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	if got := c.payByHand(c.dawit, v, byHand("cash", 50000, ""), 201); got.Settled || got.DueCents != 36000 {
		t.Errorf("cash: %+v", got)
	}
	if b := c.bill(v); b.State != "open" || b.DueCents != 36000 {
		t.Errorf("bill = %+v", b)
	}
}

// The same client_id again answers the first payment and saves nothing,
// even when the two sends cross.
func TestTheSamePaymentAgain(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	body := byHand("cash", 30000, "")
	first := c.payByHand(c.dawit, v, body, 201)
	again := c.payByHand(c.dawit, v, body, 200)
	if again.Payment.ID != first.Payment.ID || again.DueCents != 56000 {
		t.Errorf("again: %+v", again)
	}

	crossing := byHand("cash", 10000, "")
	var wg sync.WaitGroup
	ids := make([]uuid.UUID, 2)
	for i := range ids {
		wg.Go(func() {
			a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/payments", crossing)
			var out payments.PaymentAnswer
			if a.status != 200 && a.status != 201 || json.Unmarshal(a.body, &out) != nil {
				t.Errorf("%d %s", a.status, a.body)
				return
			}
			ids[i] = out.Payment.ID
		})
	}
	wg.Wait()
	if ids[0] != ids[1] || c.count(`SELECT count(*) FROM payments`) != 2 {
		t.Errorf("two sends of one payment: %v, %d payments", ids, c.count(`SELECT count(*) FROM payments`))
	}
}

func TestWhatAPaymentRefuses(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	path := "/visits/" + v.String() + "/payments"
	for _, tc := range []struct {
		name string
		body map[string]any
		want map[string]string
	}{
		{"nothing", map[string]any{}, map[string]string{"client_id": "required", "kind": "invalid", "amount_cents": "out_of_range"}},
		{"cash with a bank", byHand("cash", 1000, "telebirr"), map[string]string{"bank": "invalid"}},
		{"not checked with no bank", byHand("not_checked", 1000, ""), map[string]string{"bank": "required"}},
		{"not checked from a bank Goom Verify does not check", byHand("not_checked", 1000, "nib"), map[string]string{"bank": "unknown_bank"}},
		{"a bank check by hand", byHand("bank_checked", 1000, "telebirr"), map[string]string{"kind": "invalid"}},
		{"nothing paid", byHand("cash", 0, ""), map[string]string{"amount_cents": "out_of_range"}},
	} {
		a := c.do(c.dawit, "POST", path, tc.body)
		if a.status != 422 || a.code() != apierr.CodeValidationFailed || !equal(a.fields(), tc.want) {
			t.Errorf("%s: %d %s, want %v", tc.name, a.status, a.body, tc.want)
		}
	}
	if a := c.do(c.hana, "POST", path, byHand("cash", 1000, "")); a.status != 404 {
		t.Errorf("another branch's visit: %d", a.status)
	}
	c.payByHand(c.dawit, v, byHand("cash", 86000, ""), 201)
	if a := c.do(c.dawit, "POST", path, byHand("cash", 1000, "")); a.status != 409 || a.code() != payments.CodeVisitAlreadySettled {
		t.Errorf("a settled visit: %d %s", a.status, a.body)
	}
}

// --- My day ---------------------------------------------------------------------------

func (c *cafe) myDay(who *actor.Actor) payments.MyDay {
	c.t.Helper()
	a := c.do(who, "GET", "/me/day", nil)
	if a.status != 200 {
		c.t.Fatalf("my day: %d %s", a.status, a.body)
	}
	var out payments.MyDay
	a.decode(&out)
	return out
}

func TestMyDay(t *testing.T) {
	c := newCafe(t)
	if a := c.do(c.owner, "GET", "/me/day", nil); a.status != 403 {
		t.Errorf("the owner: %d", a.status)
	}
	if got := c.myDay(c.dawit); got != (payments.MyDay{}) {
		t.Errorf("before any shift: %+v", got)
	}

	// Paid before the shift opened: not counted.
	early := c.visit(c.bole, 1, 10000)
	c.payByHand(c.dawit, early, byHand("cash", 10000, ""), 201)
	c.clock.Advance(time.Minute)
	shift := uuid.New()
	c.exec(`INSERT INTO shifts (id, branch_id, name, state, opened_at) VALUES ($1, $2, 'Saturday', 'open', $3)`, shift, c.bole, c.clock.Now())

	// In the shift: 900 on 860 by bank, 300 cash on 400, 100 not checked;
	// and Sara's cash, which is hers.
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 40000)
	c.partner.Answer(partnertest.Verified(90000, "telebirr", "CK11DAY001"))
	c.check(c.dawit, seven, receipt("CK11DAY001"))
	c.payByHand(c.dawit, eight, byHand("cash", 30000, ""), 201)
	c.payByHand(c.dawit, eight, byHand("not_checked", 10000, "telebirr"), 201)
	c.payByHand(c.sara, c.visit(c.bole, 9, 5000), byHand("cash", 5000, ""), 201)

	want := payments.MyDay{
		ShiftID: &shift, Payments: 3, BankCheckedCents: 90000, CashCents: 30000, NotCheckedCents: 10000,
		SalesCents: 126000, TipsCents: 4000,
	}
	if got := c.myDay(c.dawit); !sameDay(got, want) {
		t.Errorf("Dawit's day = %+v, want %+v", got, want)
	}
	if got := c.myDay(c.sara); got.CashCents != 5000 || got.Payments != 1 {
		t.Errorf("Sara's day = %+v", got)
	}
	// Closed, the shift still counts, until the next one opens.
	c.clock.Advance(time.Hour)
	c.exec(`UPDATE shifts SET state = 'closed', closed_at = $1 WHERE id = $2`, c.clock.Now(), shift)
	if got := c.myDay(c.dawit); !sameDay(got, want) {
		t.Errorf("after closing = %+v", got)
	}
	// Hana's branch never had a shift.
	if got := c.myDay(c.hana); got.ShiftID != nil || got.Payments != 0 {
		t.Errorf("Hana's day = %+v", got)
	}
}

func sameDay(a, b payments.MyDay) bool {
	if (a.ShiftID == nil) != (b.ShiftID == nil) || a.ShiftID != nil && *a.ShiftID != *b.ShiftID {
		return false
	}
	a.ShiftID, b.ShiftID = nil, nil
	return a == b
}
