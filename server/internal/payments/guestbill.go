package payments

import (
	"net/http"

	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
)

// GuestBill matches the GuestBill schema: what the phone's visit owes, or
// its group, and the accounts to pay into.
type GuestBill struct {
	State         string         `json:"state"`
	Tables        []int32        `json:"tables"`
	BilledCents   int64          `json:"billed_cents"`
	DiscountCents int64          `json:"discount_cents"`
	VATCents      int64          `json:"vat_cents"`
	PaidCents     int64          `json:"paid_cents"`
	DueCents      int64          `json:"due_cents"`
	Accounts      []GuestAccount `json:"accounts"`
}

// GuestAccount matches the GuestAccount schema.
type GuestAccount struct {
	Bank     string `json:"bank"`
	BankName string `json:"bank_name"`
	Number   string `json:"number"`
}

// guestBill is GET /guest/bill. When the table pays with a group, the bill
// is the group's, and lists its tables. The accounts are the branch's and
// the cafe's, at banks that are not down.
func (p *Payments) guestBill(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	phone := actor.MustGuest(ctx)
	var out GuestBill
	err := p.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		id, err := q.GuestVisit(ctx, phone.PhoneID)
		if err != nil {
			return err
		}
		if id == nil {
			return apierr.Conflict(CodeVisitNotOpen, "The table has no visit yet: nothing to pay.")
		}
		v, err := q.GetVisit(ctx, *id)
		if err != nil {
			return err
		}
		b, err := workOut(ctx, q, v)
		if err != nil {
			return err
		}
		out = GuestBill{
			State: v.State, Tables: []int32{v.TableNumber}, BilledCents: b.BilledCents, DiscountCents: b.DiscountCents,
			VATCents: b.VATCents, PaidCents: b.PaidCents, DueCents: b.DueCents,
		}
		if b.PayGroupID != nil {
			pe, err := groupByID(ctx, q, *b.PayGroupID)
			if err != nil {
				return err
			}
			g, err := workOutGroup(ctx, q, pe)
			if err != nil {
				return err
			}
			out.Tables = make([]int32, len(g.Visits))
			for i, gv := range g.Visits {
				out.Tables[i] = gv.TableNumber
			}
			out.BilledCents, out.DiscountCents, out.VATCents, out.PaidCents, out.DueCents =
				g.BilledCents, g.discountCents, g.VATCents, g.PaidCents, g.DueCents
		}
		accounts, err := q.GuestAccounts(ctx, v.BranchID)
		if err != nil {
			return err
		}
		out.Accounts = make([]GuestAccount, len(accounts))
		for i, a := range accounts {
			out.Accounts[i] = GuestAccount{Bank: a.Bank, BankName: a.BankName, Number: a.Number}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
