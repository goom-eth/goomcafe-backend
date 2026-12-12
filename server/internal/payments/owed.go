package payments

import (
	"context"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/db"
)

// Owed is what a visit owes now, read in tx, for the waiter app's screens:
// its own bill, and its open pay group's when it pays together (nil
// otherwise). app gives it to package waiterapp.
func (p *Payments) Owed(ctx context.Context, tx db.Tx, visit uuid.UUID) (Bill, *PayGroup, error) {
	q := paymentsdb.New(tx)
	v, err := q.GetVisit(ctx, visit)
	if err != nil {
		return Bill{}, nil, err
	}
	b, err := ownBill(ctx, q, v)
	if err != nil {
		return Bill{}, nil, err
	}
	pe, err := payeeOf(ctx, q, v)
	if err != nil || pe.group == nil {
		return b, nil, err
	}
	b.PayGroupID = &pe.group.ID
	g, err := workOutGroup(ctx, q, pe)
	if err != nil {
		return Bill{}, nil, err
	}
	return b, &g, nil
}

// BillAndGroup is a visit's own bill now, read in tx, and the group it pays
// or paid with: open, settled or closed unpaid, not undone; nil when it
// pays alone. app gives it to the night report, which shares a group's
// payments among its visits.
func (p *Payments) BillAndGroup(ctx context.Context, tx db.Tx, visit uuid.UUID) (Bill, *PayGroup, error) {
	q := paymentsdb.New(tx)
	v, err := q.GetVisit(ctx, visit)
	if err != nil {
		return Bill{}, nil, err
	}
	b, err := ownBill(ctx, q, v)
	if err != nil {
		return Bill{}, nil, err
	}
	g, err := q.GroupOf(ctx, v.ID)
	if db.IsNoRows(err) {
		return b, nil, nil
	}
	if err != nil {
		return Bill{}, nil, err
	}
	b.PayGroupID = &g.ID
	pe, err := groupByID(ctx, q, g.ID)
	if err != nil {
		return Bill{}, nil, err
	}
	group, err := workOutGroup(ctx, q, pe)
	if err != nil {
		return Bill{}, nil, err
	}
	return b, &group, nil
}

// BillChanged is a change of what an open visit owes made by live service,
// as when the waiter app takes a confirmed line off: the visit's payee is
// told (bill.changed), and settled, by by, when it was paid in part and
// owes nothing now. The caller holds the visit's table's lock; the
// payee's other tables are locked here. It returns the events, for the
// caller to record.
func (p *Payments) BillChanged(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error) {
	q := paymentsdb.New(tx)
	v, err := q.GetVisit(ctx, visit)
	if err != nil {
		return nil, err
	}
	pe, err := lockOwn(ctx, q, v)
	if err != nil {
		return nil, err
	}
	return p.billChanged(ctx, tx, pe, by)
}
