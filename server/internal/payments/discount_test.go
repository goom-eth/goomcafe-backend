package payments_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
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

// line adds a confirmed order of quantity × price to the visit, and returns
// its item.
func (c *cafe) line(visit uuid.UUID, quantity int, price int64) uuid.UUID {
	c.t.Helper()
	c.order(visit, "confirmed")
	var id uuid.UUID
	err := c.db.QueryRow(context.Background(), `INSERT INTO order_items (order_id, position, item_id, name, quantity, unit_price_cents, state)
		SELECT o.id, 0, $2, 'Tibs', $3, $4, 'confirmed' FROM orders o
		WHERE o.visit_id = $1 AND NOT EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id) RETURNING id`, visit, c.item, quantity, price).Scan(&id)
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// less takes an item down to quantity, as the waiter app's change of a
// line does.
func (c *cafe) less(item uuid.UUID, quantity int) {
	c.t.Helper()
	c.exec(`UPDATE order_items SET quantity = $2 WHERE id = $1`, item, quantity)
}

// An item's discount never takes off more than the item costs now: when a
// confirmed line goes down after its discount (the waiter app's change of
// a line, a manager's cancel of part of it), the guest is not undercharged.
func TestAnItemsDiscountFollowsItsQuantityDown(t *testing.T) {
	c := newCafe(t)
	// The example: X 2 × 500 with 100% off, and Y 2000. The bill is 2000;
	// once X is 1, still 2000, not 1500.
	v := c.visit(c.bole, 7, 2000)
	x := c.line(v, 2, 500)
	b := c.discount(c.sara, v, map[string]any{"order_item_id": x, "percent": 100, "reason": "Burnt"}, 201)
	if b.ItemsCents != 3000 || b.DiscountCents != 1000 || b.BilledCents != 2000 {
		t.Fatalf("with the discount: %+v", b)
	}
	c.less(x, 1)
	b = c.bill(v)
	if b.ItemsCents != 2500 || b.DiscountCents != 500 || b.BilledCents != 2000 || b.DueCents != 2000 ||
		len(b.Discounts) != 1 || b.Discounts[0].AmountCents != 500 {
		t.Errorf("once X is 1: %+v", b)
	}
	// Nothing is left of X to take off; the visit has its 2000 left.
	if a := c.do(c.sara, "POST", "/visits/"+v.String()+"/discounts",
		map[string]any{"order_item_id": x, "amount_cents": 1, "reason": "x"}); a.status != 422 || a.fields()["amount_cents"] != "too_much" {
		t.Errorf("more off X: %d %s", a.status, a.body)
	}
	if b := c.discount(c.sara, v, map[string]any{"amount_cents": 2000, "reason": "A regular"}, 201); b.BilledCents != 0 {
		t.Errorf("the rest of the visit: %+v", b)
	}

	// An amount takes off at most what is left of the item, in the order the
	// discounts were given: 600 and 400 on 2 × 500, then 1 of it.
	w := c.visit(c.bole, 8, 2000)
	z := c.line(w, 2, 500)
	c.discount(c.sara, w, map[string]any{"order_item_id": z, "amount_cents": 600, "reason": "Cold"}, 201)
	c.clock.Advance(time.Second)
	c.discount(c.sara, w, map[string]any{"order_item_id": z, "amount_cents": 400, "reason": "Cold again"}, 201)
	c.less(z, 1)
	b = c.bill(w)
	if b.DiscountCents != 500 || b.BilledCents != 2000 || len(b.Discounts) != 2 ||
		b.Discounts[0].AmountCents != 500 || b.Discounts[1].AmountCents != 0 {
		t.Errorf("amounts once Z is 1: %+v", b)
	}
	// A percent is of what the item costs now: 50% of 3 × 500, then of 1.
	u := c.visit(c.bole, 9, 2000)
	y := c.line(u, 3, 500)
	if b := c.discount(c.sara, u, map[string]any{"order_item_id": y, "percent": 50, "reason": "Late"}, 201); b.DiscountCents != 750 {
		t.Errorf("50%% of 1500: %+v", b)
	}
	c.less(y, 1)
	if b := c.bill(u); b.DiscountCents != 250 || b.BilledCents != 2250 || b.Discounts[0].AmountCents != 250 {
		t.Errorf("50%% once Y is 1: %+v", b)
	}

	// Many bills at once say the same.
	ctx := context.Background()
	err := c.db.InTx(ctx, func(tx db.Tx) error {
		bills, _, err := c.payments.OwedMany(ctx, tx, []uuid.UUID{v, w, u})
		if err != nil {
			return err
		}
		for _, id := range []uuid.UUID{v, w, u} {
			one, _, err := c.payments.Owed(ctx, tx, id)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(bills[id], one) {
				t.Errorf("visit %s:\n many %+v\n  one %+v", id, bills[id], one)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A discount never takes the bill below what is paid already: 409
// already_paid, as a cancel is refused.
func TestADiscountBelowWhatIsPaidIsRefused(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.payByHand(c.dawit, v, byHand("cash", 80000, ""), 201)
	path := "/visits/" + v.String() + "/discounts"
	for _, body := range []map[string]any{
		{"amount_cents": 6001, "reason": "Waited long"},
		{"percent": 10, "reason": "A regular"},
	} {
		if a := c.do(c.sara, "POST", path, body); a.status != 409 || a.code() != payments.CodeAlreadyPaid {
			t.Errorf("%v: %d %s", body, a.status, a.body)
		}
	}
	if n := c.count(`SELECT count(*) FROM discounts`); n != 0 {
		t.Errorf("%d discounts saved", n)
	}
	if b := c.discount(c.sara, v, map[string]any{"amount_cents": 5000, "reason": "Waited long"}, 201); b.DueCents != 1000 {
		t.Errorf("what is still due: %+v", b)
	}

	// Paying together, the group's payments count.
	one, two := c.visit(c.bole, 8, 54000), c.visit(c.bole, 9, 32000)
	g := c.group(c.dawit, 201, one, two)
	c.payGroup(c.dawit, g.ID, byHand("cash", 80000, ""), 201)
	if a := c.do(c.sara, "POST", "/visits/"+two.String()+"/discounts",
		map[string]any{"amount_cents": 6001, "reason": "x"}); a.status != 409 || a.code() != payments.CodeAlreadyPaid {
		t.Errorf("in a paid group: %d %s", a.status, a.body)
	}
}
