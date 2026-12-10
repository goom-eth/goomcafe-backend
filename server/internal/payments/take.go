package payments

import (
	"context"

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
// last: payment.made, and the visit's settling.
func (p *Payments) take(ctx context.Context, tx db.Tx, v visit, pay paymentsdb.AddPaymentParams) (paymentsdb.Payment, []events.Event, error) {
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
	made := []events.Event{{Kind: eventPaymentMade, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}}
	if b.DueCents == split.Sales {
		settled, err := p.service.Settle(ctx, tx, v.ID, pay.TakenBy)
		if err != nil {
			return row, nil, err
		}
		made = append(made, settled...)
	}
	return row, made, nil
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
