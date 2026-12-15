package payments

import (
	"context"
	"errors"
	"net/http"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// The printed receipt is optional: when the cafe's own till prints one, the
// waiter scans it, and from then on its total is what is billed, with the
// items confirmed afterwards on top. The bill keeps the order's total at
// that moment, and the difference.

// maxReceiptNumber is the longest receipt number, as printed.
const maxReceiptNumber = 40

// printedReceiptSave matches the PrintedReceiptSave schema.
type printedReceiptSave struct {
	Number         string `json:"number"`
	TotalCents     *int64 `json:"total_cents"`
	ReadTotalCents *int64 `json:"read_total_cents"`
}

func printedReceipt(r paymentsdb.PrintedReceipt) *PrintedReceipt {
	return &PrintedReceipt{
		Number: r.Number, TotalCents: r.TotalCents, ReadTotalCents: r.ReadTotalCents, Edited: r.Edited,
		OrderCents: r.OrderCents, DifferenceCents: r.TotalCents - r.OrderCents,
		SavedBy: r.SavedBy, SavedAt: r.SavedAt,
	}
}

// audited is what the audit log keeps of a printed receipt: its number,
// its total and its difference from the order. Before the first, none.
func audited(r *paymentsdb.PrintedReceipt) [3]any {
	if r == nil {
		return [3]any{}
	}
	return [3]any{r.Number, r.TotalCents, r.TotalCents - r.OrderCents}
}

// savePrintedReceipt is PUT /visits/{visit_id}/printed-receipt. Saving
// again replaces it, until the visit closes; each save is audited.
func (p *Payments) savePrintedReceipt(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := access.PathID(r, "visit_id")
	if err != nil {
		return err
	}
	var body printedReceiptSave
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	number := v.Text("number", body.Number, maxReceiptNumber)
	if number == "" {
		v.Add("number", "required", "This field is required.")
	}
	switch {
	case body.TotalCents == nil:
		v.Add("total_cents", "required", "This field is required.")
	case *body.TotalCents < 0:
		v.Add("total_cents", "out_of_range", "The total, in cents: 0 or more.")
	}
	if body.ReadTotalCents != nil && *body.ReadTotalCents < 0 {
		v.Add("read_total_cents", "out_of_range", "The total read, in cents: 0 or more.")
	}
	if err := v.Err(); err != nil {
		return err
	}

	visit, err := findVisit(ctx, paymentsdb.New(p.db), id)
	if err != nil {
		return err
	}
	read := body.ReadTotalCents
	err = p.saveReceipt(ctx, visit, receiptSave{
		number: number, total: *body.TotalCents, read: read, edited: read != nil && *read != *body.TotalCents,
	})
	if errors.Is(err, errNumberUsed) {
		return apierr.Conflict(CodeReceiptNumberAlreadyUsed, "Another visit of the branch has a printed receipt with this number.")
	}
	if err != nil {
		return err
	}
	out, err := p.readBill(ctx, visit.ID)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// errNumberUsed is a number another visit of the branch has on its printed
// receipt: each path refuses it in its own words.
var errNumberUsed = errors.New("payments: another visit has a printed receipt with this number")

// receiptSave is a printed receipt to save. read is the total the phone
// read, when the path says it; edited, whether the waiter changed it.
type receiptSave struct {
	number string
	total  int64
	read   *int64
	edited bool
}

// saveReceipt saves the visit's printed receipt, or replaces it, with the
// visit's tables locked. It is audited, and the payee told its bill
// changed; a bill paid in part that it brings to 0 is settled. A total that
// leaves the bill below what is paid already is refused: already_paid.
func (p *Payments) saveReceipt(ctx context.Context, v visit, save receiptSave) error {
	by := actor.Must(ctx).StaffID
	return p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		pe, err := lockOwn(ctx, q, v)
		if err != nil {
			return err
		}
		var before *paymentsdb.PrintedReceipt
		switch r, err := q.PrintedReceipt(ctx, v.ID); {
		case err == nil:
			before = &r
		case !db.IsNoRows(err):
			return err
		}
		// The receipt's total is the bill from now on: it may not be less
		// than what is paid already.
		own, err := ownBill(ctx, q, v)
		if err != nil {
			return err
		}
		if err := pe.keepsPaid(ctx, q, own, own.BilledCents-save.total); err != nil {
			return err
		}
		items, err := q.ItemsCents(ctx, v.ID)
		if err != nil {
			return err
		}
		saved, err := q.SavePrintedReceipt(ctx, paymentsdb.SavePrintedReceiptParams{
			VisitID: v.ID, BranchID: v.BranchID, Number: save.number, TotalCents: save.total, ReadTotalCents: save.read,
			Edited: save.edited, OrderCents: items, SavedBy: by, SavedAt: p.now(),
		})
		if db.IsUnique(err, "printed_receipts_number_once") {
			return errNumberUsed
		}
		if err != nil {
			return err
		}
		return p.receiptChanged(ctx, tx, pe, v, actionReceiptSaved, before, &saved)
	})
}

// clearReceipt takes the visit's printed receipt off, when it has one:
// what it owes follows its items again. It is audited, and the payee told.
func (p *Payments) clearReceipt(ctx context.Context, v visit) error {
	return p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		pe, err := lockOwn(ctx, q, v)
		if err != nil {
			return err
		}
		before, err := q.ClearPrintedReceipt(ctx, v.ID)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		return p.receiptChanged(ctx, tx, pe, v, actionReceiptCleared, &before, nil)
	})
}

// receiptChanged audits a change of the visit's printed receipt, and tells
// its payee pe; a bill paid in part that now owes nothing is settled.
func (p *Payments) receiptChanged(ctx context.Context, tx db.Tx, pe payee, v visit, action string, before, after *paymentsdb.PrintedReceipt) error {
	from, to := audited(before), audited(after)
	err := p.audit.Record(ctx, tx, audit.Entry{
		Action: action, ThingType: thingVisit, ThingID: v.ID, BranchID: v.BranchID,
		Details: audit.Details{}.Change("number", from[0], to[0]).Change("total_cents", from[1], to[1]).
			Change("difference_cents", from[2], to[2]),
	})
	if err != nil {
		return err
	}
	made, err := p.billChanged(ctx, tx, pe, actor.Must(ctx).StaffID)
	if err != nil {
		return err
	}
	return p.record(ctx, tx, made)
}
