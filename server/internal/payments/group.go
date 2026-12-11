package payments

import (
	"context"
	"fmt"
	"net/http"
	"time"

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

// Paying together: any waiter merges open tables of the branch, which are
// then paid only through the group, by the same three ways. The merge is
// undone until the group's first payment.

// maxGroup is the most visits a group takes.
const maxGroup = 20

// payGroupCreate matches the PayGroupCreate schema.
type payGroupCreate struct {
	VisitIDs []string `json:"visit_ids"`
}

// PayGroup matches the PayGroup schema.
type PayGroup struct {
	ID          uuid.UUID       `json:"id"`
	BranchID    uuid.UUID       `json:"branch_id"`
	State       string          `json:"state"`
	Visits      []PayGroupVisit `json:"visits"`
	Payments    []Payment       `json:"payments"`
	BilledCents int64           `json:"billed_cents"`
	VATCents    int64           `json:"vat_cents"`
	PaidCents   int64           `json:"paid_cents"`
	DueCents    int64           `json:"due_cents"`
	MadeBy      uuid.UUID       `json:"made_by"`
	MadeAt      time.Time       `json:"made_at"`
	UndoneBy    *uuid.UUID      `json:"undone_by"`
	UndoneAt    *time.Time      `json:"undone_at"`

	// The visits' discounts together, for the guest's bill; and whether a
	// visit was paid in part before the group was made.
	discountCents int64
	paidBefore    bool
}

// PayGroupVisit matches the PayGroupVisit schema: a visit of a group, and
// what it owes on its own bill.
type PayGroupVisit struct {
	VisitID     uuid.UUID `json:"visit_id"`
	TableID     uuid.UUID `json:"table_id"`
	TableNumber int32     `json:"table_number"`
	DueCents    int64     `json:"due_cents"`
}

// workOutGroup works out a group's bill:
//
//	billed = what its visits owe on their own bills, together
//	due    = billed, less the sales part of each of the group's payments, never below 0
func workOutGroup(ctx context.Context, q *paymentsdb.Queries, pe payee) (PayGroup, error) {
	g := pe.group
	out := PayGroup{
		ID: g.ID, BranchID: g.BranchID, State: g.State, Visits: make([]PayGroupVisit, len(pe.visits)),
		MadeBy: g.MadeBy, MadeAt: g.MadeAt, UndoneBy: g.UndoneBy, UndoneAt: g.UndoneAt,
	}
	for i, v := range pe.visits {
		b, err := ownBill(ctx, q, v)
		if err != nil {
			return PayGroup{}, err
		}
		out.Visits[i] = PayGroupVisit{VisitID: v.ID, TableID: v.TableID, TableNumber: v.TableNumber, DueCents: b.DueCents}
		out.BilledCents += b.DueCents
		out.discountCents += b.DiscountCents
		out.paidBefore = out.paidBefore || len(b.Payments) > 0
	}
	rows, err := q.GroupPayments(ctx, g.ID)
	if err != nil {
		return PayGroup{}, err
	}
	out.Payments = make([]Payment, len(rows))
	for i, row := range rows {
		out.Payments[i] = payment(row)
		out.PaidCents += row.SalesCents
	}
	rate, err := q.VATRate(ctx)
	if err != nil {
		return PayGroup{}, err
	}
	out.VATCents = money.VATPart(out.BilledCents, rate)
	out.DueCents = max(0, out.BilledCents-out.PaidCents)
	return out, nil
}

// readGroup works out a group's bill as it is now, in a snapshot.
func (p *Payments) readGroup(ctx context.Context, id uuid.UUID) (PayGroup, error) {
	var out PayGroup
	err := p.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		pe, err := groupByID(ctx, q, id)
		if err != nil {
			return err
		}
		out, err = workOutGroup(ctx, q, pe)
		return err
	})
	return out, err
}

// getPayGroup is GET /pay-groups/{pay_group_id}.
func (p *Payments) getPayGroup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var out PayGroup
	err := p.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		pe, err := groupPayee(ctx, q, r)
		if err != nil {
			return err
		}
		out, err = workOutGroup(ctx, q, pe)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// makePayGroup is POST /pay-groups. It is audited, with who merged the
// tables, and each table is told its bill changed.
func (p *Payments) makePayGroup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	var body payGroupCreate
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	if n := len(body.VisitIDs); n < 2 || n > maxGroup {
		v.Add("visit_ids", "out_of_range", fmt.Sprintf("From 2 to %d visits.", maxGroup))
	}
	ids := make([]uuid.UUID, len(body.VisitIDs))
	seen := map[uuid.UUID]bool{}
	for i, s := range body.VisitIDs {
		field := fmt.Sprintf("visit_ids.%d", i)
		ids[i] = v.ID(field, s, "a visit")
		if seen[ids[i]] {
			v.Add(field, "duplicate", "This visit is given twice.")
		}
		seen[ids[i]] = true
	}
	if err := v.Err(); err != nil {
		return err
	}

	q := paymentsdb.New(p.db)
	pe := payee{visits: make([]visit, len(ids))}
	for i, id := range ids {
		found, err := findVisit(ctx, q, id)
		if err != nil {
			return err
		}
		pe.visits[i] = found
	}
	pe.branchID = pe.visits[0].BranchID
	for _, found := range pe.visits {
		if found.BranchID != pe.branchID {
			return apierr.Validation(apierr.Field{Field: "visit_ids", Code: "two_branches", Message: "The visits pay together in one branch."})
		}
	}

	var id uuid.UUID
	err := p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		if err := pe.lock(ctx, q); err != nil {
			return err
		}
		for _, found := range pe.visits {
			if err := alone(found).refusal(ctx, q); err != nil {
				return err
			}
		}
		var err error
		id, err = p.makeGroup(ctx, tx, pe, by)
		return err
	})
	if err != nil {
		return err
	}
	out, err := p.readGroup(ctx, id)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

// undoPayGroup is POST /pay-groups/{pay_group_id}/undo: the tables pay
// alone again, only before the group's first payment. It is audited.
func (p *Payments) undoPayGroup(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	id, err := access.PathID(r, "pay_group_id")
	if err != nil {
		return err
	}
	pe, err := findGroup(ctx, paymentsdb.New(p.db), id)
	if err != nil {
		return err
	}
	err = p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		if err := pe.lock(ctx, q); err != nil {
			return err
		}
		paid, err := q.GroupPayments(ctx, pe.group.ID)
		if err != nil {
			return err
		}
		if len(paid) > 0 {
			return apierr.Conflict(CodePayGroupAlreadyPaid, "The group has a payment, so it can no longer be undone.")
		}
		switch g, err := q.GetGroup(ctx, pe.group.ID); {
		case err != nil:
			return err
		case g.State == groupUndone:
			return apierr.Conflict(apierr.CodeConflict, "This pay group was already undone.")
		case g.State != groupOpen:
			return apierr.Conflict(apierr.CodeConflict, "This pay group is closed.")
		}
		if err := p.undoGroup(ctx, tx, *pe.group, by); err != nil {
			return err
		}
		made, err := p.told(ctx, tx, pe, eventBillChanged)
		if err != nil {
			return err
		}
		return p.record(ctx, tx, made)
	})
	if err != nil {
		return err
	}
	out, err := p.readGroup(ctx, id)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// makeGroup makes a pay group of the payee's visits, in order, whose
// tables the caller locked and found payable. It is audited, with who
// merged the tables, and each table is told its bill changed.
func (p *Payments) makeGroup(ctx context.Context, tx db.Tx, pe payee, by uuid.UUID) (uuid.UUID, error) {
	q := paymentsdb.New(tx)
	g, err := q.AddGroup(ctx, paymentsdb.AddGroupParams{ID: uuid.New(), BranchID: pe.branchID, MadeBy: by, MadeAt: p.now()})
	if err != nil {
		return uuid.Nil, err
	}
	ids := make([]uuid.UUID, len(pe.visits))
	numbers := make([]int32, len(pe.visits))
	for i, v := range pe.visits {
		err := q.AddGroupVisit(ctx, paymentsdb.AddGroupVisitParams{PayGroupID: g.ID, BranchID: pe.branchID, VisitID: v.ID, Position: int32(i)})
		if err != nil {
			return uuid.Nil, err
		}
		ids[i], numbers[i] = v.ID, v.TableNumber
	}
	pe.group = &g
	err = p.audit.Record(ctx, tx, audit.Entry{
		Action: actionGroupMade, ThingType: thingPayGroup, ThingID: g.ID, BranchID: pe.branchID,
		Details: audit.Details{"visit_ids": ids, "tables": numbers},
	})
	if err != nil {
		return uuid.Nil, err
	}
	made, err := p.told(ctx, tx, pe, eventBillChanged)
	if err != nil {
		return uuid.Nil, err
	}
	return g.ID, p.record(ctx, tx, made)
}

// undoGroup undoes an open group whose tables the caller locked, and which
// may be undone. It is audited; the caller tells the tables.
func (p *Payments) undoGroup(ctx context.Context, tx db.Tx, g paymentsdb.PayGroup, by uuid.UUID) error {
	if err := paymentsdb.New(tx).UndoGroup(ctx, paymentsdb.UndoGroupParams{UndoneBy: by, UndoneAt: p.now(), ID: g.ID}); err != nil {
		return err
	}
	return p.audit.Record(ctx, tx, audit.Entry{Action: actionGroupUndone, ThingType: thingPayGroup, ThingID: g.ID, BranchID: g.BranchID})
}
