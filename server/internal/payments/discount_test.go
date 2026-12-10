package payments_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
)

func (c *cafe) discount(who *actor.Actor, visit uuid.UUID, body map[string]any, status int) payments.Bill {
	c.t.Helper()
	a := c.do(who, "POST", "/visits/"+visit.String()+"/discounts", body)
	if a.status != status {
		c.t.Fatalf("discount: %d %s", a.status, a.body)
	}
	var out payments.Bill
	if status == 201 {
		a.decode(&out)
	}
	return out
}

var saraApproves = map[string]any{"code": "M01", "pin": "7342"}

// The last audit entry: who, and its details.
func (c *cafe) lastAudit(action string) (uuid.UUID, map[string]any) {
	c.t.Helper()
	var by uuid.UUID
	var raw []byte
	err := c.db.QueryRow(context.Background(), `SELECT staff_id, details FROM audit_log WHERE action = $1 ORDER BY seq DESC LIMIT 1`, action).
		Scan(&by, &raw)
	if err != nil {
		c.t.Fatalf("%s: %v", action, err)
	}
	var details map[string]any
	if err := json.Unmarshal(raw, &details); err != nil {
		c.t.Fatal(err)
	}
	return by, details
}

// The plan's "done when": a waiter's discount is refused; a manager's is
// logged with its reason.
func TestAWaitersDiscountIsRefused(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	body := map[string]any{"percent": 10, "reason": "A regular"}
	if a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/discounts", body); a.status != 403 || a.code() != apierr.CodeForbidden {
		t.Errorf("a waiter's discount: %d %s", a.status, a.body)
	}
	body["approval"] = map[string]any{"code": "M01", "pin": "0000"}
	if a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/discounts", body); a.status != 403 || a.code() != "approval_invalid" {
		t.Errorf("a wrong approval: %d %s", a.status, a.body)
	}
	if n := c.count(`SELECT count(*) FROM discounts`); n != 0 {
		t.Errorf("%d discounts saved", n)
	}
}

func TestAManagersDiscountIsLoggedWithItsReason(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	b := c.discount(c.sara, v, map[string]any{"percent": 10, "reason": "A regular"}, 201)
	if len(b.Discounts) != 1 || b.DiscountCents != 8600 || b.BilledCents != 77400 || b.DueCents != 77400 || b.VATCents != 10096 {
		t.Fatalf("bill = %+v", b)
	}
	d := b.Discounts[0]
	if d.AmountCents != 8600 || d.Percent == nil || *d.Percent != 10 || d.OrderItemID != nil || d.Reason != "A regular" ||
		d.GivenBy != c.sara.StaffID || !d.GivenAt.Equal(c.clock.Now()) {
		t.Errorf("discount = %+v", d)
	}
	by, details := c.lastAudit("discount.given")
	if by != c.sara.StaffID || details["reason"] != "A regular" || details["amount_cents"] != float64(8600) || details["percent"] != float64(10) {
		t.Errorf("audit: %v %v", by, details)
	}
	if n := c.count(`SELECT count(*) FROM events WHERE kind = 'bill.changed' AND visit_id = $1`, v); n != 1 {
		t.Errorf("%d bill.changed events", n)
	}
	// The owner gives one too.
	if b := c.discount(c.owner, v, map[string]any{"amount_cents": 400, "reason": "Birthday"}, 201); b.DiscountCents != 9000 || b.DueCents != 77000 {
		t.Errorf("the owner's: %+v", b)
	}
}

// On a waiter's screen, the manager approves with their code and PIN, and
// the discount is the manager's.
func TestADiscountApprovedOnAWaitersScreen(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	b := c.discount(c.dawit, v, map[string]any{"amount_cents": 6000, "reason": "Waited long", "approval": saraApproves}, 201)
	if b.Discounts[0].GivenBy != c.sara.StaffID || b.DueCents != 80000 {
		t.Errorf("bill = %+v", b)
	}
	by, details := c.lastAudit("discount.given")
	if by != c.sara.StaffID || details["asked_by"] != c.dawit.StaffID.String() {
		t.Errorf("audit: %v %v", by, details)
	}
	// Sara's approval does not work at Piassa.
	other := c.visit(c.piassa, 1, 2000)
	if a := c.do(c.hana, "POST", "/visits/"+other.String()+"/discounts",
		map[string]any{"amount_cents": 100, "reason": "x", "approval": saraApproves}); a.status != 403 || a.code() != "approval_invalid" {
		t.Errorf("at Piassa: %d %s", a.status, a.body)
	}
}

func TestADiscountOnAnItem(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 48000, 38000)
	var item, cold uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT i.id FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE o.visit_id = $1 AND i.unit_price_cents = 48000`, v).Scan(&item); err != nil {
		t.Fatal(err)
	}
	if err := c.db.QueryRow(context.Background(), `SELECT i.id FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE o.visit_id = $1 AND i.unit_price_cents = 38000`, v).Scan(&cold); err != nil {
		t.Fatal(err)
	}
	half := map[string]any{"order_item_id": item, "percent": 50, "reason": "The tibs came cold"}
	if b := c.discount(c.sara, v, half, 201); b.DiscountCents != 24000 || *b.Discounts[0].OrderItemID != item {
		t.Errorf("half: %+v", b)
	}
	// Half again is the rest of it; then nothing is left of the item.
	if b := c.discount(c.sara, v, half, 201); b.DiscountCents != 48000 || b.DueCents != 38000 {
		t.Errorf("half again: %+v", b)
	}
	if a := c.do(c.sara, "POST", "/visits/"+v.String()+"/discounts", half); a.status != 422 || a.fields()["percent"] != "too_much" {
		t.Errorf("a third half: %d %s", a.status, a.body)
	}
	// The whole visit has 38000 left.
	if a := c.do(c.sara, "POST", "/visits/"+v.String()+"/discounts",
		map[string]any{"amount_cents": 38001, "reason": "x"}); a.status != 422 || a.fields()["amount_cents"] != "too_much" {
		t.Errorf("more than the visit: %d %s", a.status, a.body)
	}
	// A cancelled item's discount no longer counts.
	c.discount(c.sara, v, map[string]any{"order_item_id": cold, "amount_cents": 1000, "reason": "Cold"}, 201)
	c.exec(`UPDATE order_items SET state = 'cancelled', cancelled_by = $2, cancelled_at = now(), cancel_reason = 'Sent back'
		WHERE id = $1`, cold, c.sara.StaffID)
	if b := c.bill(v); b.ItemsCents != 48000 || b.DiscountCents != 48000 || len(b.Discounts) != 2 || b.DueCents != 0 {
		t.Errorf("after cancelling: %+v", b)
	}
}

// A discount that leaves a visit paid in part owing nothing settles it, by
// the manager who gave it.
func TestADiscountThatLeavesNothingToPay(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.payByHand(c.dawit, v, byHand("cash", 80000, ""), 201)
	b := c.discount(c.dawit, v, map[string]any{"amount_cents": 6000, "reason": "Waited long", "approval": saraApproves}, 201)
	if b.State != "settled" || b.DueCents != 0 || c.service.by(v) != c.sara.StaffID {
		t.Errorf("bill = %+v", b)
	}
}

func TestWhatADiscountRefuses(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	path := "/visits/" + v.String() + "/discounts"
	for _, tc := range []struct {
		name string
		body map[string]any
		want map[string]string
	}{
		{"nothing", map[string]any{}, map[string]string{"amount_cents": "required", "reason": "required"}},
		{"both", map[string]any{"amount_cents": 100, "percent": 10, "reason": "x"}, map[string]string{"percent": "invalid"}},
		{"0 cents", map[string]any{"amount_cents": 0, "reason": "x"}, map[string]string{"amount_cents": "out_of_range"}},
		{"101%", map[string]any{"percent": 101, "reason": "x"}, map[string]string{"percent": "out_of_range"}},
		{"an empty approval", map[string]any{"percent": 10, "reason": "x", "approval": map[string]any{"code": " ", "pin": ""}},
			map[string]string{"approval": "required"}},
		{"another visit's item", map[string]any{"order_item_id": uuid.New(), "percent": 10, "reason": "x"},
			map[string]string{"order_item_id": "not_found"}},
	} {
		if a := c.do(c.sara, "POST", path, tc.body); a.status != 422 || !equal(a.fields(), tc.want) {
			t.Errorf("%s: %d %s, want %v", tc.name, a.status, a.body, tc.want)
		}
	}

	waiting := c.visit(c.bole, 8, 1000)
	c.order(waiting, "waiting", 2000)
	var item uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT i.id FROM order_items i JOIN orders o ON o.id = i.order_id
		WHERE o.visit_id = $1 AND i.state = 'waiting'`, waiting).Scan(&item); err != nil {
		t.Fatal(err)
	}
	if a := c.do(c.sara, "POST", "/visits/"+waiting.String()+"/discounts",
		map[string]any{"order_item_id": item, "percent": 10, "reason": "x"}); a.status != 422 || a.fields()["order_item_id"] != "not_confirmed" {
		t.Errorf("a waiting item: %d %s", a.status, a.body)
	}

	ten := map[string]any{"percent": 10, "reason": "x"}
	c.savePrinted(c.dawit, v, printed("004512", 86000, nil), 200)
	if a := c.do(c.sara, "POST", path, ten); a.status != 409 || a.code() != apierr.CodeConflict {
		t.Errorf("with a printed receipt: %d %s", a.status, a.body)
	}
	settled := c.visit(c.bole, 9, 1000)
	c.payByHand(c.dawit, settled, byHand("cash", 1000, ""), 201)
	if a := c.do(c.sara, "POST", "/visits/"+settled.String()+"/discounts", ten); a.status != 409 || a.code() != payments.CodeVisitAlreadySettled {
		t.Errorf("a settled visit: %d %s", a.status, a.body)
	}
	if a := c.do(c.hana, "POST", path, ten); a.status != 404 {
		t.Errorf("another branch's visit: %d", a.status)
	}
}
