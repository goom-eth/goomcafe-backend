package payments

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// Moving a payment taken on the wrong table. The payment is not changed:
// one new row takes it off its visit, and another puts it on the other,
// split again against what that one owes, still the taker's. The visit
// that lost it opens again if it now owes; the one that got it is settled
// at 0.

// paymentMove matches the PaymentMove schema.
type paymentMove struct {
	ToVisitID string `json:"to_visit_id"`
	Reason    string `json:"reason"`
}

// PaymentMoved matches the PaymentMoved schema: the two bills after a move.
type PaymentMoved struct {
	From Bill `json:"from"`
	To   Bill `json:"to"`
}

func noSuchPayment() error { return apierr.NotFound("There is no such payment in your branch.") }

// movePayment is POST /payments/{payment_id}/move.
func (p *Payments) movePayment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	id, err := access.PathID(r, "payment_id")
	if err != nil {
		return err
	}
	var body paymentMove
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	toID := v.ID("to_visit_id", body.ToVisitID, "the visit it goes to")
	reason := v.Text("reason", body.Reason, maxReason)
	if reason == "" {
		v.Add("reason", "required", "Why the payment moves.")
	}
	if err := v.Err(); err != nil {
		return err
	}

	q := paymentsdb.New(p.db)
	pay, err := q.GetPayment(ctx, id)
	if db.IsNoRows(err) {
		return noSuchPayment()
	}
	if err != nil {
		return err
	}
	if err := access.RequireBranch(ctx, pay.BranchID); err != nil {
		return noSuchPayment()
	}
	if pay.PayGroupID != nil {
		return apierr.Conflict(apierr.CodeConflict, "This payment is a pay group's: it does not move.")
	}
	from, err := q.GetVisit(ctx, *pay.VisitID)
	if err != nil {
		return err
	}
	to, err := q.GetVisit(ctx, toID)
	switch {
	case db.IsNoRows(err) || err == nil && to.BranchID != pay.BranchID:
		return apierr.Validation(apierr.Field{Field: "to_visit_id", Code: "not_found", Message: "There is no such visit in the payment's branch."})
	case err != nil:
		return err
	case to.ID == from.ID:
		return apierr.Validation(apierr.Field{Field: "to_visit_id", Code: "same", Message: "The payment is already on this visit."})
	}

	err = p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		if _, err := q.LockTables(ctx, []uuid.UUID{from.TableID, to.TableID}); err != nil {
			return err
		}
		if pay.MovedPaymentID != nil {
			return apierr.Conflict(apierr.CodeConflict, "This row is part of a move, and does not move itself.")
		}
		switch moved, err := q.WasMoved(ctx, pay.ID); {
		case err != nil:
			return err
		case moved:
			return apierr.Conflict(apierr.CodeConflict, "This payment was already moved.")
		}
		switch _, err := q.GroupOf(ctx, from.ID); {
		case err == nil:
			return apierr.Conflict(CodeVisitInPayGroup, "The table this payment is on pays with its group.")
		case !db.IsNoRows(err):
			return err
		}
		if err := alone(to).refusal(ctx, q); err != nil {
			return err
		}

		now := p.now()
		move := paymentsdb.AddPaymentParams{
			BranchID: pay.BranchID, Kind: pay.Kind, Bank: pay.Bank, IntoBank: pay.IntoBank, Reference: pay.Reference, PaidAt: pay.PaidAt,
			TakenBy: pay.TakenBy, TakenAt: pay.TakenAt, MovedPaymentID: &pay.ID, MovedBy: &by, MovedAt: &now, MoveReason: &reason,
		}
		off := move
		off.ID, off.VisitID = uuid.New(), &from.ID
		off.AmountCents, off.SalesCents, off.RoundingCents, off.TipCents = -pay.AmountCents, -pay.SalesCents, -pay.RoundingCents, -pay.TipCents
		if _, err := q.AddPayment(ctx, off); err != nil {
			return err
		}
		lost, err := p.lostPayment(ctx, tx, from)
		if err != nil {
			return err
		}
		on := move
		on.ID, on.AmountCents = uuid.New(), pay.AmountCents
		_, got, err := p.take(ctx, tx, alone(to), on, eventPaymentMoved)
		if err != nil {
			return err
		}
		err = p.audit.Record(ctx, tx, audit.Entry{
			Action: actionMoved, ThingType: thingPayment, ThingID: pay.ID, BranchID: pay.BranchID,
			Details: audit.Details{"from_visit_id": from.ID, "to_visit_id": to.ID, "amount_cents": pay.AmountCents, "reason": reason},
		})
		if err != nil {
			return err
		}
		return p.record(ctx, tx, append(lost, got...))
	})
	if err != nil {
		return err
	}
	var out PaymentMoved
	if out.From, err = p.readBill(ctx, from.ID); err != nil {
		return err
	}
	if out.To, err = p.readBill(ctx, to.ID); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// lostPayment returns the events of a visit a payment was moved off:
// payment.moved, and when it was settled and now owes, its reopening. A
// visit whose table opened another one since cannot owe again beside it,
// and the move is refused.
func (p *Payments) lostPayment(ctx context.Context, tx db.Tx, v visit) ([]events.Event, error) {
	q := paymentsdb.New(tx)
	to, err := p.service.Audience(ctx, tx, v.TableID, v.ID)
	if err != nil {
		return nil, err
	}
	made := []events.Event{{Kind: eventPaymentMoved, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}}
	state, err := q.VisitState(ctx, v.ID)
	if err != nil || state != visitSettled {
		return made, err
	}
	b, err := workOut(ctx, q, v)
	if err != nil || b.DueCents == 0 {
		return made, err
	}
	other, err := q.OtherOpenVisit(ctx, paymentsdb.OtherOpenVisitParams{TableID: v.TableID, VisitID: v.ID})
	if err != nil {
		return nil, err
	}
	if other {
		return nil, apierr.Conflict(apierr.CodeConflict, fmt.Sprintf(
			"Table %d opened another visit since: the visit this payment leaves would owe again beside it.", v.TableNumber))
	}
	reopened, err := p.service.Reopen(ctx, tx, v.ID)
	if err != nil {
		return nil, err
	}
	return append(made, reopened...), nil
}
