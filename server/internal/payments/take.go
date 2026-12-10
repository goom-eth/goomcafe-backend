package payments

import (
	"context"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/money"
)

// The way every payment is taken, by any of the three ways.

// lockPayable locks the visit's table, as every change of a table does
// first, and reports whether the visit may still be paid.
func lockPayable(ctx context.Context, q *paymentsdb.Queries, v visit) (bool, error) {
	if _, err := q.LockTable(ctx, v.TableID); err != nil {
		return false, err
	}
	state, err := q.VisitState(ctx, v.ID)
	if err != nil {
		return false, err
	}
	return payable(state), nil
}

// take writes a payment of the visit, whose table the caller locked: its
// amount is split against what is due, and at 0 the visit is settled, by
// the payment's taker. It returns the events, for the caller to record
// last: the payment's (payment.made, or payment.moved for the row of a move
// that puts it on the visit), and the visit's settling.
func (p *Payments) take(ctx context.Context, tx db.Tx, v visit, pay paymentsdb.AddPaymentParams, kind string) (paymentsdb.Payment, []events.Event, error) {
	q := paymentsdb.New(tx)
	b, err := workOut(ctx, q, v)
	if err != nil {
		return paymentsdb.Payment{}, nil, err
	}
	split := money.SplitPayment(pay.AmountCents, b.DueCents)
	pay.SalesCents, pay.RoundingCents, pay.TipCents = split.Sales, split.Rounding, split.Tip
	row, err := q.AddPayment(ctx, pay)
	if err != nil {
		return row, nil, err
	}
	to, err := p.service.Audience(ctx, tx, v.TableID, v.ID)
	if err != nil {
		return row, nil, err
	}
	made := []events.Event{{Kind: kind, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}}
	if b.DueCents == split.Sales {
		settled, err := p.service.Settle(ctx, tx, v.ID, pay.TakenBy)
		if err != nil {
			return row, nil, err
		}
		made = append(made, settled...)
	}
	return row, made, nil
}

// billChanged returns the events of a change of what a visit owes other
// than a payment: bill.changed; and when the visit was paid in part and now
// owes nothing, its settling, by the one who made the change. The caller
// holds the table's lock.
func (p *Payments) billChanged(ctx context.Context, tx db.Tx, v visit, by uuid.UUID) ([]events.Event, error) {
	to, err := p.service.Audience(ctx, tx, v.TableID, v.ID)
	if err != nil {
		return nil, err
	}
	made := []events.Event{{Kind: eventBillChanged, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}}
	b, err := workOut(ctx, paymentsdb.New(tx), v)
	if err != nil {
		return nil, err
	}
	if b.DueCents == 0 && len(b.Payments) > 0 {
		settled, err := p.service.Settle(ctx, tx, v.ID, by)
		if err != nil {
			return nil, err
		}
		made = append(made, settled...)
	}
	return made, nil
}

// record writes the events, in order.
func (p *Payments) record(ctx context.Context, tx db.Tx, list []events.Event) error {
	for _, e := range list {
		if err := p.events.Record(ctx, tx, e); err != nil {
			return err
		}
	}
	return nil
}
