package payments

import (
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
		Number: r.Number, TotalCents: r.TotalCents, ReadTotalCents: r.ReadTotalCents,
		Edited:     r.ReadTotalCents != nil && *r.ReadTotalCents != r.TotalCents,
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
	by := actor.Must(ctx).StaffID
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
	err = p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		ok, err := lockPayable(ctx, q, visit)
		if err != nil {
			return err
		}
		if !ok {
			return alreadySettled()
		}
		var before *paymentsdb.PrintedReceipt
		switch r, err := q.PrintedReceipt(ctx, visit.ID); {
		case err == nil:
			before = &r
		case !db.IsNoRows(err):
			return err
		}
		items, err := q.ItemsCents(ctx, visit.ID)
		if err != nil {
			return err
		}
		saved, err := q.SavePrintedReceipt(ctx, paymentsdb.SavePrintedReceiptParams{
			VisitID: visit.ID, BranchID: visit.BranchID, Number: number, TotalCents: *body.TotalCents,
			ReadTotalCents: body.ReadTotalCents, OrderCents: items, SavedBy: by, SavedAt: p.now(),
		})
		if db.IsUnique(err, "printed_receipts_number_once") {
			return apierr.Conflict(CodeReceiptNumberAlreadyUsed, "Another visit of the branch has a printed receipt with this number.")
		}
		if err != nil {
			return err
		}
		from, to := audited(before), audited(&saved)
		err = p.audit.Record(ctx, tx, audit.Entry{
			Action: actionReceiptSaved, ThingType: thingVisit, ThingID: visit.ID, BranchID: visit.BranchID,
			Details: audit.Details{}.Change("number", from[0], to[0]).Change("total_cents", from[1], to[1]).
				Change("difference_cents", from[2], to[2]),
		})
		if err != nil {
			return err
		}
		made, err := p.billChanged(ctx, tx, visit, by)
		if err != nil {
			return err
		}
		return p.record(ctx, tx, made)
	})
	if err != nil {
		return err
	}
	out, err := p.readBill(ctx, visit.ID)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
