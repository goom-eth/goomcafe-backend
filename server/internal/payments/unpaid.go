package payments

import (
	"net/http"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// closeUnpaidBody matches the CloseUnpaid schema.
type closeUnpaidBody struct {
	Reason string `json:"reason"`
}

// closeUnpaid is POST /visits/{visit_id}/close-unpaid: the guests left
// without paying. The visit is kept as closed_unpaid, with what it still
// owed, and is never counted as paid; its call and "bill please" end. A
// visit in an open pay group closes with the whole group, whose payments
// stay. Each visit closed is audited with the reason.
func (p *Payments) closeUnpaid(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	id, err := access.PathID(r, "visit_id")
	if err != nil {
		return err
	}
	var body closeUnpaidBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	reason := v.Text("reason", body.Reason, maxReason)
	if reason == "" {
		v.Add("reason", "required", "Why the visit is closed unpaid.")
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
		pe, err := lockOwn(ctx, q, visit)
		if err != nil {
			return err
		}
		var made []events.Event
		for _, v := range pe.visits {
			b, err := ownBill(ctx, q, v)
			if err != nil {
				return err
			}
			closed, err := p.service.CloseUnpaid(ctx, tx, v.ID, by)
			if err != nil {
				return err
			}
			made = append(made, closed...)
			details := audit.Details{"reason": reason, "due_cents": b.DueCents}
			if pe.group != nil {
				details["pay_group_id"] = pe.group.ID
			}
			err = p.audit.Record(ctx, tx, audit.Entry{
				Action: actionUnpaid, ThingType: thingVisit, ThingID: v.ID, BranchID: v.BranchID, Details: details,
			})
			if err != nil {
				return err
			}
		}
		if pe.group != nil {
			if err := q.CloseGroup(ctx, paymentsdb.CloseGroupParams{State: groupClosedUnpaid, ID: pe.group.ID}); err != nil {
				return err
			}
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
