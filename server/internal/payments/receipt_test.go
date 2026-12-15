package payments_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/actor"
)

func printed(number string, total int64, read *int64) map[string]any {
	return map[string]any{"number": number, "total_cents": total, "read_total_cents": read}
}

func (c *cafe) savePrinted(who *actor.Actor, visit uuid.UUID, body map[string]any, status int) payments.Bill {
	c.t.Helper()
	c.clock.Advance(time.Second)
	a := c.do(who, "PUT", "/visits/"+visit.String()+"/printed-receipt", body)
	if a.status != status {
		c.t.Fatalf("printed receipt: %d %s", a.status, a.body)
	}
	var out payments.Bill
	if status == 200 {
		a.decode(&out)
	}
	return out
}

// The plan's example: 760 printed on an order of 860 changes what is due,
// and records −100.
func Test760PrintedOn860(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 48000, 38000)
	read := int64(76000)
	b := c.savePrinted(c.dawit, v, printed("004512", 76000, &read), 200)
	r := b.PrintedReceipt
	if r == nil || r.Number != "004512" || r.TotalCents != 76000 || r.OrderCents != 86000 || r.DifferenceCents != -10000 ||
		r.Edited || r.SavedBy != c.dawit.StaffID || !r.SavedAt.Equal(c.clock.Now()) {
		t.Fatalf("printed receipt = %+v", r)
	}
	if b.ItemsCents != 86000 || b.BilledCents != 76000 || b.DueCents != 76000 || b.AfterReceiptCents != 0 || b.VATCents != 9913 {
		t.Errorf("bill = %+v", b)
	}
	var action, details string
	if err := c.db.QueryRow(context.Background(), `SELECT action, details::text FROM audit_log ORDER BY seq DESC LIMIT 1`).Scan(&action, &details); err != nil {
		t.Fatal(err)
	}
	if action != "printed_receipt.saved" || details != `{"number": {"to": "004512", "from": null}, "total_cents": {"to": 76000, "from": null}, "difference_cents": {"to": -10000, "from": null}}` {
		t.Errorf("audit: %s %s", action, details)
	}
	if n := c.count(`SELECT count(*) FROM events WHERE kind = 'bill.changed' AND visit_id = $1`, v); n != 1 {
		t.Errorf("%d bill.changed events", n)
	}

	// Items confirmed after it are added on top.
	c.clock.Advance(time.Minute)
	c.order(v, "confirmed", 5000)
	if b := c.bill(v); b.ItemsCents != 91000 || b.AfterReceiptCents != 5000 || b.BilledCents != 81000 || b.DueCents != 81000 {
		t.Errorf("after another order: %+v", b)
	}
	// And it is paid like any bill.
	if got := c.payByHand(c.dawit, v, byHand("cash", 81000, ""), 201); !got.Settled {
		t.Errorf("paying it: %+v", got)
	}
}

func TestSavingThePrintedReceiptAgain(t *testing.T) {
	c := newCafe(t)
	v, other := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	read := int64(76000)
	c.savePrinted(c.dawit, v, printed("004512", 76000, &read), 200)
	// The waiter corrects the total the phone read: edited.
	b := c.savePrinted(c.dawit, v, printed(" 004512 ", 75000, &read), 200)
	if r := b.PrintedReceipt; r.Number != "004512" || r.TotalCents != 75000 || !r.Edited || r.DifferenceCents != -11000 || b.BilledCents != 75000 {
		t.Errorf("saved again: %+v", b)
	}
	// Typed, it has no total read.
	if r := c.savePrinted(c.dawit, v, printed("004513", 75000, nil), 200).PrintedReceipt; r.ReadTotalCents != nil || r.Edited {
		t.Errorf("typed: %+v", r)
	}
	// A number another visit of the branch has is refused; in another
	// branch it is another receipt.
	if a := c.do(c.dawit, "PUT", "/visits/"+other.String()+"/printed-receipt", printed("004513", 54000, nil)); a.status != 409 ||
		a.code() != payments.CodeReceiptNumberAlreadyUsed {
		t.Errorf("a number used: %d %s", a.status, a.body)
	}
	c.savePrinted(c.hana, c.visit(c.piassa, 1, 2000), printed("004513", 2000, nil), 200)
	if n := c.count(`SELECT count(*) FROM audit_log WHERE action = 'printed_receipt.saved'`); n != 4 {
		t.Errorf("%d saves audited, want 4", n)
	}
}

// A visit paid in part that a printed receipt brings to 0 is settled, by
// the one who saved it.
func TestAPrintedReceiptThatLeavesNothingToPay(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.payByHand(c.dawit, v, byHand("cash", 50000, ""), 201)
	b := c.savePrinted(c.sara, v, printed("004514", 50000, nil), 200)
	if b.State != "settled" || b.DueCents != 0 || c.service.by(v) != c.sara.StaffID {
		t.Errorf("bill = %+v", b)
	}
	c.savePrinted(c.sara, v, printed("004514", 40000, nil), 409)
}

func TestWhatAPrintedReceiptRefuses(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	path := "/visits/" + v.String() + "/printed-receipt"
	minus := int64(-1)
	for _, tc := range []struct {
		name string
		body map[string]any
		want map[string]string
	}{
		{"nothing", map[string]any{}, map[string]string{"number": "required", "total_cents": "required"}},
		{"spaces", printed("  ", 100, nil), map[string]string{"number": "required"}},
		{"a long number", printed("12345678901234567890123456789012345678901", 100, nil), map[string]string{"number": "too_long"}},
		{"below 0", printed("1", -1, &minus), map[string]string{"total_cents": "out_of_range", "read_total_cents": "out_of_range"}},
	} {
		if a := c.do(c.dawit, "PUT", path, tc.body); a.status != 422 || !equal(a.fields(), tc.want) {
			t.Errorf("%s: %d %s, want %v", tc.name, a.status, a.body, tc.want)
		}
	}
	if a := c.do(c.hana, "PUT", path, printed("1", 100, nil)); a.status != 404 {
		t.Errorf("another branch's visit: %d", a.status)
	}
}

// A printed receipt's total never takes the bill below what is paid
// already: 409 already_paid, on the staff pages and in the waiter app.
func TestAPrintedReceiptBelowWhatIsPaidIsRefused(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 48000, 38000)
	c.payByHand(c.dawit, v, byHand("cash", 50000, ""), 201)
	c.clock.Advance(time.Second)
	if a := c.do(c.dawit, "PUT", "/visits/"+v.String()+"/printed-receipt", printed("004512", 49999, nil)); a.status != 409 ||
		a.code() != payments.CodeAlreadyPaid {
		t.Errorf("49999 on 50000 paid: %d %s", a.status, a.body)
	}
	c.do(c.dawit, "PUT", "/tables/"+c.tableOf(v)+"/printed-receipt", map[string]any{"number": "FS-1", "total": 100}).
		refused(409, payments.CodeAlreadyPaid)
	if n := c.count(`SELECT count(*) FROM printed_receipts`); n != 0 {
		t.Errorf("%d printed receipts saved", n)
	}
	// What is paid exactly is a total it takes, and settles the bill.
	if b := c.savePrinted(c.dawit, v, printed("004512", 50000, nil), 200); b.DueCents != 0 || b.State != "settled" {
		t.Errorf("50000 on 50000 paid: %+v", b)
	}
}
