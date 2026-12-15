package payments_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
)

// Many visits' bills at once are what each visit's own read says: alone,
// paid in part and in full, with discounts, with a printed receipt, and
// paying together.
func TestManyBillsAtOnceAreEachBill(t *testing.T) {
	c := newCafe(t)
	plain := c.visit(c.bole, 1, 48000, 38000)
	waiting := c.visit(c.bole, 2, 26000)
	c.order(waiting, "waiting", 9000)
	part := c.visit(c.bole, 3, 86000)
	c.payByHand(c.dawit, part, byHand("cash", 50000, ""), 201)
	paid := c.visit(c.bole, 4, 30000)
	c.payByHand(c.dawit, paid, byHand("not_checked", 30000, "telebirr"), 201)
	off := c.visit(c.bole, 5, 90000)
	c.discount(c.sara, off, map[string]any{"percent": 10, "reason": "A regular"}, 201)
	receipt := c.visit(c.bole, 6, 48000, 38000)
	read := int64(76000)
	c.savePrinted(c.dawit, receipt, printed("004512", 76000, &read), 200)
	c.clock.Advance(time.Minute)
	c.order(receipt, "confirmed", 12000)
	afterReceipt := receipt
	one, two := c.visit(c.bole, 7, 54000), c.visit(c.bole, 8, 32000)
	c.group(c.dawit, 201, one, two)
	visits := []uuid.UUID{plain, waiting, part, paid, off, receipt, one, two, uuid.New()}

	ctx := context.Background()
	err := c.db.InTx(ctx, func(tx db.Tx) error {
		bills, groups, err := c.payments.OwedMany(ctx, tx, visits)
		if err != nil {
			return err
		}
		if len(bills) != len(visits)-1 {
			t.Errorf("%d bills for %d visits that exist", len(bills), len(visits)-1)
		}
		for _, v := range visits[:len(visits)-1] {
			want, wantGroup, err := c.payments.Owed(ctx, tx, v)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(bills[v], want) {
				t.Errorf("visit %s:\n many %+v\n  one %+v", v, bills[v], want)
			}
			if !reflect.DeepEqual(groups[v], wantGroup) {
				t.Errorf("visit %s's group:\n many %+v\n  one %+v", v, groups[v], wantGroup)
			}
		}
		if b := bills[afterReceipt]; b.PrintedReceipt == nil || b.AfterReceiptCents != 12000 {
			t.Errorf("the bill after its printed receipt: %+v", b)
		}
		if groups[one] == nil {
			t.Errorf("visit %s pays together, but has no group", one)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
