package payments

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/money"
)

// visit is a visit as paying reads it, with its table's number.
type visit = paymentsdb.GetVisitRow

// payable reports whether a visit in this state may still be paid.
func payable(state string) bool { return state == visitOpen || state == visitBill }

func noSuchVisit() error { return apierr.NotFound("There is no such visit in your branch.") }

func alreadySettled() error {
	return apierr.Conflict(CodeVisitAlreadySettled, "This visit is already paid, or was closed unpaid.")
}

// findVisit reads a visit of the caller's branch.
func findVisit(ctx context.Context, q *paymentsdb.Queries, id uuid.UUID) (visit, error) {
	v, err := q.GetVisit(ctx, id)
	if db.IsNoRows(err) {
		return v, noSuchVisit()
	}
	if err != nil {
		return v, err
	}
	if err := access.RequireBranch(ctx, v.BranchID); err != nil {
		return v, noSuchVisit()
	}
	return v, nil
}

func (p *Payments) getBill(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := access.PathID(r, "visit_id")
	if err != nil {
		return err
	}
	var out Bill
	err = p.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		v, err := findVisit(ctx, q, id)
		if err != nil {
			return err
		}
		out, err = workOut(ctx, q, v)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// readBill works out a visit's bill as it is now, in a snapshot.
func (p *Payments) readBill(ctx context.Context, id uuid.UUID) (Bill, error) {
	var out Bill
	err := p.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		v, err := q.GetVisit(ctx, id)
		if err != nil {
			return err
		}
		out, err = workOut(ctx, q, v)
		return err
	})
	return out, err
}

// workOut works out a visit's bill: its own (ownBill), and the group it
// pays with, if any. Once that group is settled, the visit owes nothing.
func workOut(ctx context.Context, q *paymentsdb.Queries, v visit) (Bill, error) {
	b, err := ownBill(ctx, q, v)
	if err != nil {
		return b, err
	}
	switch g, err := q.GroupOf(ctx, v.ID); {
	case err == nil:
		b.PayGroupID = &g.ID
		if g.State == groupSettled {
			b.DueCents = 0
		}
	case !db.IsNoRows(err):
		return Bill{}, err
	}
	return b, nil
}

// ownBill works out a visit's own bill from what the database holds:
//
//	billed = the printed receipt's total, plus the items confirmed after it   (with a printed receipt)
//	      or the confirmed items that are not cancelled, less the discounts  (without one)
//	due    = billed, less the sales part of each payment, never below 0
//
// The discounts that count are on the whole visit, or on an item that is
// not cancelled. With a printed receipt, its total wins, and they are not
// counted: discount_cents is then 0. A group's payments are not the visit's.
func ownBill(ctx context.Context, q *paymentsdb.Queries, v visit) (Bill, error) {
	items, err := q.ItemsCents(ctx, v.ID)
	if err != nil {
		return Bill{}, err
	}
	rate, err := q.VATRate(ctx)
	if err != nil {
		return Bill{}, err
	}
	rows, err := q.VisitPayments(ctx, v.ID)
	if err != nil {
		return Bill{}, err
	}
	given, err := q.VisitDiscounts(ctx, v.ID)
	if err != nil {
		return Bill{}, err
	}
	b := billOf(v, items, given)
	switch r, err := q.PrintedReceipt(ctx, v.ID); {
	case err == nil:
		after, err := q.ItemsCentsAfter(ctx, paymentsdb.ItemsCentsAfterParams{VisitID: v.ID, After: r.SavedAt})
		if err != nil {
			return Bill{}, err
		}
		printedOn(&b, r, after)
	case !db.IsNoRows(err):
		return Bill{}, err
	}
	paidOn(&b, rate, rows)
	return b, nil
}

// billOf is a visit's bill from its items and discounts, before a printed
// receipt and the payments.
func billOf(v visit, items int64, given []paymentsdb.Discount) Bill {
	b := Bill{
		VisitID: v.ID, TableID: v.TableID, TableNumber: v.TableNumber, State: v.State,
		ItemsCents: items, Discounts: make([]Discount, len(given)),
	}
	for i, d := range given {
		b.Discounts[i] = discount(d)
		b.DiscountCents += d.AmountCents
	}
	b.BilledCents = max(0, items-b.DiscountCents)
	return b
}

// printedOn bills a visit by its printed receipt: its total, and what was
// confirmed after it was saved; discounts were in the receipt.
func printedOn(b *Bill, r paymentsdb.PrintedReceipt, after int64) {
	b.PrintedReceipt, b.AfterReceiptCents, b.BilledCents = printedReceipt(r), after, r.TotalCents+after
	b.DiscountCents = 0
}

// paidOn finishes a bill: its VAT, its payments (oldest first) and what is
// still due.
func paidOn(b *Bill, rate int32, rows []paymentsdb.Payment) {
	b.VATCents = money.VATPart(b.BilledCents, rate)
	b.Payments = make([]Payment, len(rows))
	for i, row := range rows {
		b.Payments[i] = payment(row)
		b.PaidCents += row.SalesCents
	}
	b.DueCents = max(0, b.BilledCents-b.PaidCents)
}
