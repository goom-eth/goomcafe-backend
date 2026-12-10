package payments_test

import (
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
)

func (c *cafe) move(who *actor.Actor, payment, to uuid.UUID, status int) payments.PaymentMoved {
	c.t.Helper()
	a := c.do(who, "POST", "/payments/"+payment.String()+"/move", map[string]any{"to_visit_id": to, "reason": "Taken on table 7 for table 8"})
	if a.status != status {
		c.t.Fatalf("move: %d %s", a.status, a.body)
	}
	var out payments.PaymentMoved
	if status == 200 {
		a.decode(&out)
	}
	return out
}

// 540 taken on table 7 (860) for table 8 (540): moved, table 7 owes 860
// again and table 8 is settled, still by the waiter who took it.
func TestMovingAPayment(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	paid := c.payByHand(c.dawit, seven, byHand("cash", 54000, ""), 201).Payment
	got := c.move(c.sara, paid.ID, eight, 200)

	from, to := got.From, got.To
	if from.VisitID != seven || from.State != "open" || from.DueCents != 86000 || from.PaidCents != 0 || len(from.Payments) != 2 {
		t.Fatalf("from = %+v", from)
	}
	off := from.Payments[1]
	if off.AmountCents != -54000 || off.SalesCents != -54000 || off.Kind != "cash" || off.TakenBy != c.dawit.StaffID ||
		off.Move == nil || off.Move.PaymentID != paid.ID || off.Move.By != c.sara.StaffID || off.Move.Reason != "Taken on table 7 for table 8" ||
		from.Payments[0].Move != nil {
		t.Errorf("the row off = %+v", off)
	}
	if to.VisitID != eight || to.State != "settled" || to.DueCents != 0 || len(to.Payments) != 1 {
		t.Fatalf("to = %+v", to)
	}
	on := to.Payments[0]
	if on.AmountCents != 54000 || on.SalesCents != 54000 || on.TakenBy != c.dawit.StaffID || on.Move == nil || on.Move.PaymentID != paid.ID {
		t.Errorf("the row on = %+v", on)
	}
	if c.service.by(eight) != c.dawit.StaffID {
		t.Error("table 8 was not settled by Dawit")
	}
	by, details := c.lastAudit("payment.moved")
	if by != c.sara.StaffID || details["from_visit_id"] != seven.String() || details["to_visit_id"] != eight.String() ||
		details["reason"] != "Taken on table 7 for table 8" {
		t.Errorf("audit: %v %v", by, details)
	}
	if n := c.count(`SELECT count(*) FROM events WHERE kind = 'payment.moved'`); n != 2 {
		t.Errorf("%d payment.moved events, want one for each visit", n)
	}
}

// Split again on the visit it goes to: 900 on 860 was a tip of 40; on 540
// it is a tip of 360, still Dawit's.
func TestAMovedPaymentIsSplitAgain(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	paid := c.payByHand(c.dawit, seven, byHand("cash", 90000, ""), 201).Payment
	if paid.TipCents != 4000 {
		t.Fatalf("paid = %+v", paid)
	}
	got := c.move(c.sara, paid.ID, eight, 200)
	if off := got.From.Payments[1]; off.TipCents != -4000 || off.SalesCents != -86000 {
		t.Errorf("the row off = %+v", off)
	}
	if on := got.To.Payments[0]; on.SalesCents != 54000 || on.TipCents != 36000 || on.RoundingCents != 0 {
		t.Errorf("the row on = %+v", on)
	}
	if n := c.count(`SELECT sum(tip_cents) FROM payments WHERE taken_by = $1`, c.dawit.StaffID); n != 36000 {
		t.Errorf("Dawit's tips = %d", n)
	}
}

// A settled visit that a move leaves owing opens again, at the bill stage.
func TestAMoveReopensASettledVisit(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 86000)
	paid := c.payByHand(c.dawit, seven, byHand("cash", 86000, ""), 201).Payment
	got := c.move(c.sara, paid.ID, eight, 200)
	if got.From.State != "bill" || got.From.DueCents != 86000 || got.To.State != "settled" {
		t.Errorf("from %s owing %d; to %s", got.From.State, got.From.DueCents, got.To.State)
	}

	// Unless the table opened another visit since.
	nine, ten := c.visit(c.bole, 9, 1000), c.visit(c.bole, 10, 1000)
	paid = c.payByHand(c.dawit, nine, byHand("cash", 1000, ""), 201).Payment
	c.exec(`INSERT INTO table_visits (branch_id, table_id, opened_at, opened_by)
		SELECT branch_id, table_id, now(), $2 FROM table_visits WHERE id = $1`, nine, c.dawit.StaffID)
	if a := c.do(c.sara, "POST", "/payments/"+paid.ID.String()+"/move", map[string]any{"to_visit_id": ten, "reason": "x"}); a.status != 409 ||
		a.code() != apierr.CodeConflict {
		t.Errorf("beside a new visit: %d %s", a.status, a.body)
	}
	if n := c.count(`SELECT count(*) FROM payments WHERE moved_payment_id = $1`, paid.ID); n != 0 {
		t.Errorf("%d rows of a refused move", n)
	}
}

func TestWhatAMoveRefuses(t *testing.T) {
	c := newCafe(t)
	seven, eight, nine := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000), c.visit(c.bole, 9, 1000)
	paid := c.payByHand(c.dawit, seven, byHand("cash", 50000, ""), 201).Payment
	path := "/payments/" + paid.ID.String() + "/move"
	piassa := c.visit(c.piassa, 1, 2000)
	for _, tc := range []struct {
		name string
		body map[string]any
		want map[string]string
	}{
		{"nothing", map[string]any{}, map[string]string{"to_visit_id": "required", "reason": "required"}},
		{"another branch's visit", map[string]any{"to_visit_id": piassa, "reason": "x"}, map[string]string{"to_visit_id": "not_found"}},
		{"no such visit", map[string]any{"to_visit_id": uuid.New(), "reason": "x"}, map[string]string{"to_visit_id": "not_found"}},
		{"the same visit", map[string]any{"to_visit_id": seven, "reason": "x"}, map[string]string{"to_visit_id": "same"}},
	} {
		if a := c.do(c.sara, "POST", path, tc.body); a.status != 422 || !equal(a.fields(), tc.want) {
			t.Errorf("%s: %d %s, want %v", tc.name, a.status, a.body, tc.want)
		}
	}
	if a := c.do(c.dawit, "POST", path, map[string]any{"to_visit_id": eight, "reason": "x"}); a.status != 403 {
		t.Errorf("a waiter: %d", a.status)
	}
	other := c.payByHand(c.hana, piassa, byHand("cash", 1000, ""), 201).Payment
	if a := c.do(c.sara, "POST", "/payments/"+other.ID.String()+"/move", map[string]any{"to_visit_id": eight, "reason": "x"}); a.status != 404 {
		t.Errorf("another branch's payment: %d", a.status)
	}
	c.payByHand(c.dawit, nine, byHand("cash", 1000, ""), 201)
	if a := c.do(c.sara, "POST", path, map[string]any{"to_visit_id": nine, "reason": "x"}); a.status != 409 || a.code() != payments.CodeVisitAlreadySettled {
		t.Errorf("to a settled visit: %d %s", a.status, a.body)
	}

	got := c.move(c.sara, paid.ID, eight, 200)
	if a := c.do(c.sara, "POST", path, map[string]any{"to_visit_id": eight, "reason": "x"}); a.status != 409 || a.code() != apierr.CodeConflict {
		t.Errorf("moved again: %d %s", a.status, a.body)
	}
	row := got.To.Payments[0].ID
	if a := c.do(c.sara, "POST", "/payments/"+row.String()+"/move", map[string]any{"to_visit_id": seven, "reason": "x"}); a.status != 409 ||
		a.code() != apierr.CodeConflict {
		t.Errorf("a row of a move: %d %s", a.status, a.body)
	}
	// The owner moves payments of any branch.
	c.move(c.owner, other.ID, c.visit(c.piassa, 2, 1000), 200)
}

// --- Closing unpaid ------------------------------------------------------------------

func TestClosingUnpaid(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.payByHand(c.dawit, v, byHand("cash", 30000, ""), 201)
	path := "/visits/" + v.String() + "/close-unpaid"
	if a := c.do(c.dawit, "POST", path, map[string]any{"reason": "Left"}); a.status != 403 {
		t.Errorf("a waiter: %d", a.status)
	}
	if a := c.do(c.sara, "POST", path, map[string]any{"reason": " "}); a.status != 422 || a.fields()["reason"] != "required" {
		t.Errorf("no reason: %d %s", a.status, a.body)
	}

	a := c.do(c.sara, "POST", path, map[string]any{"reason": "The guests left while the waiter was at another table"})
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var b payments.Bill
	a.decode(&b)
	if b.State != "closed_unpaid" || b.DueCents != 56000 || b.PaidCents != 30000 {
		t.Errorf("bill = %+v", b)
	}
	by, details := c.lastAudit("visit.closed_unpaid")
	if by != c.sara.StaffID || details["due_cents"] != float64(56000) || details["reason"] != "The guests left while the waiter was at another table" {
		t.Errorf("audit: %v %v", by, details)
	}
	if a := c.do(c.sara, "POST", path, map[string]any{"reason": "Again"}); a.status != 409 || a.code() != payments.CodeVisitAlreadySettled {
		t.Errorf("again: %d %s", a.status, a.body)
	}
	if a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/payments", byHand("cash", 1000, "")); a.status != 409 {
		t.Errorf("paying it after: %d", a.status)
	}
}
