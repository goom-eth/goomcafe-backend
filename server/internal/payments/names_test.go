package payments_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify/partnertest"
	"goomcafe.et/server/internal/payments"
)

// The plan's "done when": a name older than 30 days is gone; the payment's
// amount, time and bank are still there.
func TestPayersNamesGoAfter30Days(t *testing.T) {
	c := newCafe(t)
	paid := func(table int, ref string) (visit, payment uuid.UUID) {
		visit = c.visit(c.bole, table, 86000)
		c.partner.Answer(partnertest.Verified(86000, "telebirr", ref))
		return visit, c.check(c.dawit, visit, receipt(ref)).Payment.ID
	}
	oldVisit, old := paid(7, "CK11OLD001")
	c.clock.Advance(20 * 24 * time.Hour)
	_, recent := paid(8, "CK11NEW001")
	c.clock.Advance(payments.KeepNames - 20*24*time.Hour + time.Minute)

	if err := c.payments.ForgetNames(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		id   uuid.UUID
		kept bool
	}{{"30 days and a minute", old, false}, {"10 days and a minute", recent, true}} {
		var name *string
		var amount int64
		var bank, reference string
		var takenAt time.Time
		err := c.db.QueryRow(context.Background(), `SELECT payer_name, amount_cents, bank, reference, taken_at FROM payments WHERE id = $1`,
			tc.id).Scan(&name, &amount, &bank, &reference, &takenAt)
		if err != nil {
			t.Fatal(err)
		}
		if (name != nil) != tc.kept || amount != 86000 || bank != "telebirr" || reference == "" || takenAt.IsZero() {
			t.Errorf("%s: name %v, %d %s %q %v", tc.name, name, amount, bank, reference, takenAt)
		}
	}
	// What the staff see follows.
	if p := c.bill(oldVisit).Payments[0]; p.PayerName != nil || p.AmountCents != 86000 {
		t.Errorf("the old payment, read: %+v", p)
	}
	// Run again, nothing changes.
	if err := c.payments.ForgetNames(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := c.count(`SELECT count(*) FROM payments WHERE payer_name IS NOT NULL`); n != 1 {
		t.Errorf("%d names kept, want 1", n)
	}
}
