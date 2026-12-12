package app

import (
	"context"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/reports"
	"goomcafe.et/server/internal/stock"
	"goomcafe.et/server/internal/waiterapp"
)

// stockLevels gives the waiter app's screens what the branch's stock says
// of each item (waiterapp.Stocks): the stock owns the rule.
type stockLevels struct{ s *stock.Stock }

func (l stockLevels) Levels(ctx context.Context, tx db.Tx, branch uuid.UUID, servings []waiterapp.Serving) ([]waiterapp.Stock, error) {
	in := make([]stock.Serving, len(servings))
	for i, sv := range servings {
		in[i] = stock.Serving{Item: sv.Item, Size: sv.Size, Options: sv.Options}
	}
	levels, err := l.s.Levels(ctx, tx, branch, in)
	if err != nil {
		return nil, err
	}
	out := make([]waiterapp.Stock, len(levels))
	for i, lv := range levels {
		out[i] = waiterapp.Stock{Level: lv.Level, Left: lv.Left}
	}
	return out, nil
}

// owed gives the waiter app's screens what paying works out of a visit
// (waiterapp.Money). Paying together, the bill is the group's: what its
// visits owed when it was made, less the group's own payments.
type owed struct{ p *payments.Payments }

func (o owed) Owed(ctx context.Context, tx db.Tx, visit uuid.UUID) (waiterapp.Owed, error) {
	b, g, err := o.p.Owed(ctx, tx, visit)
	if err != nil {
		return waiterapp.Owed{}, err
	}
	out := waiterapp.Owed{Items: b.ItemsCents, Billed: b.BilledCents, Paid: b.PaidCents, Payments: paid(b.Payments)}
	if r := b.PrintedReceipt; r != nil {
		out.Printed = &waiterapp.PrintedReceipt{Number: r.Number, Total: r.TotalCents, OrderCents: r.OrderCents}
	}
	if g != nil {
		out.Billed, out.Paid, out.Payments = g.BilledCents, g.PaidCents, paid(g.Payments)
		for _, v := range g.Visits {
			out.Group = append(out.Group, waiterapp.Part{TableID: v.TableID, Due: v.DueCents})
		}
	}
	return out, nil
}

// bills gives live service what paying says of a visit's bill
// (service.Bills): what it still owes, its group's when it pays together;
// and what follows a change of it.
type bills struct{ p *payments.Payments }

func (b bills) Left(ctx context.Context, tx db.Tx, visit uuid.UUID) (int64, error) {
	own, g, err := b.p.Owed(ctx, tx, visit)
	if g != nil {
		return g.DueCents, err
	}
	return own.DueCents, err
}

func (b bills) Changed(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error) {
	return b.p.BillChanged(ctx, tx, visit, by)
}

func paid(list []payments.Payment) []waiterapp.Payment {
	out := make([]waiterapp.Payment, len(list))
	for i, p := range list {
		out[i] = waiterapp.Payment{
			ID: p.ID, Kind: p.Kind, Amount: p.AmountCents, Sales: p.SalesCents, Rounding: p.RoundingCents, Tip: p.TipCents,
			Bank: p.Bank, IntoBank: p.IntoBank, Reference: p.Reference, TakenBy: p.TakenBy, TakenAt: p.TakenAt,
		}
		if p.Move != nil {
			out[i].Moved = &p.Move.PaymentID
		}
	}
	return out
}

// reportBills gives the night report what paying says of a visit's own
// bill, and of its pay group (reports.Bills).
type reportBills struct{ p *payments.Payments }

func (b reportBills) Bill(ctx context.Context, tx db.Tx, visit uuid.UUID) (reports.Bill, error) {
	bill, g, err := b.p.BillAndGroup(ctx, tx, visit)
	if err != nil {
		return reports.Bill{}, err
	}
	out := reports.Bill{Paid: bill.PaidCents, Owed: bill.DueCents}
	if g != nil {
		out.Group = &reports.Group{Paid: g.PaidCents}
		for _, v := range g.Visits {
			out.Group.Parts = append(out.Group.Parts, reports.Part{Visit: v.VisitID, Owed: v.DueCents})
		}
	}
	return out, nil
}
