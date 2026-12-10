package payments

import (
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
)

// MyDay matches the MyDay schema: the payments the caller took in their
// branch's open shift, or its last one. The amounts by each way add up to
// the sales and the tips; the rounding, the cafe's, counts with the sales.
type MyDay struct {
	ShiftID          *uuid.UUID `json:"shift_id"`
	Payments         int32      `json:"payments"`
	BankCheckedCents int64      `json:"bank_checked_cents"`
	CashCents        int64      `json:"cash_cents"`
	NotCheckedCents  int64      `json:"not_checked_cents"`
	SalesCents       int64      `json:"sales_cents"`
	TipsCents        int64      `json:"tips_cents"`
}

// myDay is GET /me/day.
func (p *Payments) myDay(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	if a.Role == actor.RoleOwner {
		return apierr.Forbidden("The owner has no branch, and so no shift: read the reports.")
	}
	out := MyDay{}
	err := p.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		shift, err := q.CountedShift(ctx, a.BranchID)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		day, err := q.MyDay(ctx, paymentsdb.MyDayParams{TakenBy: a.StaffID, BranchID: a.BranchID, Since: *shift.OpenedAt, Until: shift.ClosedAt})
		if err != nil {
			return err
		}
		out = MyDay{
			ShiftID: &shift.ID, Payments: day.Payments, BankCheckedCents: day.BankCheckedCents, CashCents: day.CashCents,
			NotCheckedCents: day.NotCheckedCents, SalesCents: day.SalesCents, TipsCents: day.TipsCents,
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
