package payments

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/money"
	"goomcafe.et/server/internal/platform/valid"
)

// A discount is a manager's or the owner's, on a visit or one of its items,
// with a reason. On a waiter's screen, a manager of the branch approves it
// there with their code and PIN, and it is the manager's. It never takes
// off more than what it applies to, never leaves the bill below what is paid
// already, and is never changed.

// discountCreate matches the DiscountCreate schema.
type discountCreate struct {
	OrderItemID *string   `json:"order_item_id"`
	AmountCents *int64    `json:"amount_cents"`
	Percent     *int64    `json:"percent"`
	Reason      string    `json:"reason"`
	Approval    *approval `json:"approval"`
}

// approval matches the Approval schema.
type approval struct {
	Code string `json:"code"`
	PIN  string `json:"pin"`
}

func discount(d paymentsdb.Discount) Discount {
	return Discount{
		ID: d.ID, OrderItemID: d.OrderItemID, AmountCents: d.AmountCents, Percent: d.Percent,
		Reason: d.Reason, GivenBy: d.GivenBy, GivenAt: d.GivenAt,
	}
}

// giveDiscount is POST /visits/{visit_id}/discounts.
func (p *Payments) giveDiscount(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := actor.Must(ctx)
	id, err := access.PathID(r, "visit_id")
	if err != nil {
		return err
	}
	var body discountCreate
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	var item *uuid.UUID
	if body.OrderItemID != nil {
		i := v.ID("order_item_id", *body.OrderItemID, "an item of the visit")
		item = &i
	}
	switch {
	case body.AmountCents == nil && body.Percent == nil:
		v.Add("amount_cents", "required", "Give amount_cents or percent.")
	case body.AmountCents != nil && body.Percent != nil:
		v.Add("percent", "invalid", "Give amount_cents or percent, not both.")
	case body.AmountCents != nil && *body.AmountCents < 1:
		v.Add("amount_cents", "out_of_range", "What it takes off, in cents: at least 1.")
	case body.Percent != nil:
		v.Range("percent", *body.Percent, 1, 100)
	}
	reason := v.Text("reason", body.Reason, maxReason)
	if reason == "" {
		v.Add("reason", "required", "Why the discount is given.")
	}
	if a := body.Approval; a != nil && (strings.TrimSpace(a.Code) == "" || a.PIN == "") {
		v.Add("approval", "required", "A manager's code and PIN.")
	}
	if err := v.Err(); err != nil {
		return err
	}

	visit, err := findVisit(ctx, paymentsdb.New(p.db), id)
	if err != nil {
		return err
	}
	givenBy := caller.StaffID
	if caller.Role == actor.RoleWaiter {
		if body.Approval == nil {
			return apierr.Forbidden("A manager of the branch approves a waiter's discount, with their code and PIN.")
		}
		givenBy, err = p.approver.Approve(r, visit.BranchID, body.Approval.Code, body.Approval.PIN)
		if err != nil {
			return err
		}
	}

	err = p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		pe, err := lockOwn(ctx, q, visit)
		if err != nil {
			return err
		}
		switch _, err := q.PrintedReceipt(ctx, visit.ID); {
		case err == nil:
			return apierr.Conflict(apierr.CodeConflict, "This visit has a printed receipt, whose total wins: it takes no discount.")
		case !db.IsNoRows(err):
			return err
		}
		worth, err := discountWorth(ctx, q, visit.ID, item, body.AmountCents, body.Percent)
		if err != nil {
			return err
		}
		own, err := ownBill(ctx, q, visit)
		if err != nil {
			return err
		}
		if err := pe.keepsPaid(ctx, q, own, worth); err != nil {
			return err
		}
		var percent *int32
		if body.Percent != nil {
			n := int32(*body.Percent)
			percent = &n
		}
		saved, err := q.AddDiscount(ctx, paymentsdb.AddDiscountParams{
			ID: uuid.New(), BranchID: visit.BranchID, VisitID: visit.ID, OrderItemID: item, AmountCents: worth,
			Percent: percent, Reason: reason, GivenBy: givenBy, AskedBy: caller.StaffID, GivenAt: p.now(),
		})
		if err != nil {
			return err
		}
		err = p.audit.Record(ctx, tx, audit.Entry{
			Action: actionDiscount, ThingType: thingDiscount, ThingID: saved.ID, BranchID: visit.BranchID, By: givenBy,
			Details: audit.Details{
				"visit_id": visit.ID, "order_item_id": item, "amount_cents": worth, "percent": percent,
				"reason": reason, "asked_by": caller.StaffID,
			},
		})
		if err != nil {
			return err
		}
		made, err := p.billChanged(ctx, tx, pe, givenBy)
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
	return httpx.JSON(w, http.StatusCreated, out)
}

// discountWorth works out what a discount takes off: the amount, or the
// percent of what it applies to (the item, or the visit's items). It is
// refused when that is more than is left of it, after what the discounts
// given before take off now (counted); an item must be the visit's, and
// confirmed.
func discountWorth(ctx context.Context, q *paymentsdb.Queries, visit uuid.UUID, item *uuid.UUID, amount, percent *int64) (int64, error) {
	items, err := q.ItemsCents(ctx, visit)
	if err != nil {
		return 0, err
	}
	given, err := q.VisitDiscounts(ctx, visit)
	if err != nil {
		return 0, err
	}
	var all, onItem int64
	for i, worth := range counted(given) {
		all += worth
		if d := given[i].Discount; item != nil && d.OrderItemID != nil && *d.OrderItemID == *item {
			onItem += worth
		}
	}
	base, left := items, items-all
	if item != nil {
		it, err := q.VisitItem(ctx, paymentsdb.VisitItemParams{ID: *item, VisitID: visit})
		if db.IsNoRows(err) {
			return 0, apierr.Validation(apierr.Field{Field: "order_item_id", Code: "not_found", Message: "There is no such item in this visit."})
		}
		if err != nil {
			return 0, err
		}
		if it.State != "confirmed" {
			return 0, apierr.Validation(apierr.Field{Field: "order_item_id", Code: "not_confirmed", Message: "Only a confirmed item takes a discount."})
		}
		base, left = it.PriceCents, min(left, it.PriceCents-onItem)
	}
	worth, field := money.PercentOf(base, deref(percent)), "percent"
	if amount != nil {
		worth, field = *amount, "amount_cents"
	}
	if worth > left {
		return 0, apierr.Validation(apierr.Field{Field: field, Code: "too_much", Message: "More than is left of what it applies to."})
	}
	return worth, nil
}

func deref(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}
