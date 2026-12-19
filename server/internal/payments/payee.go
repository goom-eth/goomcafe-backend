package payments

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/money"
)

// A payment pays a payee: a visit alone, or a pay group, whose open visits
// of one branch are paid as one. The group holds its payments; each visit
// keeps its own bill. Every way of taking money works on a payee, so that
// both are paid the same way: split against what the payee owes, and at 0
// all its visits are settled at once.

// payee is a visit alone, or a pay group with its visits.
type payee struct {
	branchID uuid.UUID
	group    *paymentsdb.PayGroup // nil: the visit alone
	visits   []visit              // the visit, or the group's, in order
}

// finder reads the payee a request names, of the caller's branch.
type finder func(context.Context, *paymentsdb.Queries, *http.Request) (payee, error)

func alone(v visit) payee { return payee{branchID: v.BranchID, visits: []visit{v}} }

// visitID and groupID are where the payee's payments and tries go: one of
// the two is nil.
func (pe payee) visitID() *uuid.UUID {
	if pe.group != nil {
		return nil
	}
	return &pe.visits[0].ID
}

func (pe payee) groupID() *uuid.UUID {
	if pe.group == nil {
		return nil
	}
	return &pe.group.ID
}

// sameAs reports whether two payees of one visit are the same: both the
// visit alone, or both one group.
func (pe payee) sameAs(other payee) bool {
	if pe.group == nil || other.group == nil {
		return pe.group == other.group
	}
	return pe.group.ID == other.group.ID
}

// visitPayee is the visit of the path.
func visitPayee(ctx context.Context, q *paymentsdb.Queries, r *http.Request) (payee, error) {
	id, err := access.PathID(r, "visit_id")
	if err != nil {
		return payee{}, err
	}
	v, err := findVisit(ctx, q, id)
	return alone(v), err
}

// groupPayee is the pay group of the path.
func groupPayee(ctx context.Context, q *paymentsdb.Queries, r *http.Request) (payee, error) {
	id, err := access.PathID(r, "pay_group_id")
	if err != nil {
		return payee{}, err
	}
	return findGroup(ctx, q, id)
}

func noSuchGroup() error { return apierr.NotFound("There is no such pay group in your branch.") }

func inPayGroup() error {
	return apierr.Conflict(CodeVisitInPayGroup, "This table pays with its group: pay through the group.")
}

// findGroup reads a pay group of the caller's branch, with its visits.
func findGroup(ctx context.Context, q *paymentsdb.Queries, id uuid.UUID) (payee, error) {
	pe, err := groupByID(ctx, q, id)
	if db.IsNoRows(err) {
		return pe, noSuchGroup()
	}
	if err != nil {
		return pe, err
	}
	if err := access.RequireBranch(ctx, pe.branchID); err != nil {
		return pe, noSuchGroup()
	}
	return pe, nil
}

// groupByID reads a pay group, with its visits.
func groupByID(ctx context.Context, q *paymentsdb.Queries, id uuid.UUID) (payee, error) {
	g, err := q.GetGroup(ctx, id)
	if err != nil {
		return payee{}, err
	}
	rows, err := q.GroupVisits(ctx, g.ID)
	if err != nil {
		return payee{}, err
	}
	pe := payee{branchID: g.BranchID, group: &g, visits: make([]visit, len(rows))}
	for i, row := range rows {
		pe.visits[i] = visit(row)
	}
	return pe, nil
}

// payeeOf is who pays a visit now: its open group, or the visit alone.
func payeeOf(ctx context.Context, q *paymentsdb.Queries, v visit) (payee, error) {
	g, err := q.GroupOf(ctx, v.ID)
	switch {
	case db.IsNoRows(err):
		return alone(v), nil
	case err != nil:
		return payee{}, err
	case g.State != groupOpen:
		return alone(v), nil
	}
	return groupByID(ctx, q, g.ID)
}

// lock locks the payee's tables, in the order of their IDs, as every
// change of a table's visit does first.
func (pe payee) lock(ctx context.Context, q *paymentsdb.Queries) error {
	tables := make([]uuid.UUID, len(pe.visits))
	for i, v := range pe.visits {
		tables[i] = v.TableID
	}
	_, err := q.LockTables(ctx, tables)
	return err
}

// refusal is why the payee may not be paid now, or nil: a visit that is
// closed, or that pays with its group; a group that is closed, or was
// undone. Checked early, then again with the tables locked.
func (pe payee) refusal(ctx context.Context, q *paymentsdb.Queries) error {
	if pe.group == nil {
		v := pe.visits[0]
		state, err := q.VisitState(ctx, v.ID)
		if err != nil {
			return err
		}
		if !payable(state) {
			return alreadySettled()
		}
		switch g, err := q.GroupOf(ctx, v.ID); {
		case err == nil && g.State == groupOpen:
			return inPayGroup()
		case err != nil && !db.IsNoRows(err):
			return err
		}
		return nil
	}
	g, err := q.GetGroup(ctx, pe.group.ID)
	if err != nil {
		return err
	}
	switch g.State {
	case groupOpen:
		return nil
	case groupUndone:
		return apierr.Conflict(apierr.CodeConflict, "This pay group was undone: its tables pay alone.")
	default:
		return apierr.Conflict(CodeVisitAlreadySettled, "This pay group is already paid, or was closed unpaid.")
	}
}

// lockPayable locks the payee's tables and refuses what may not be paid.
func lockPayable(ctx context.Context, q *paymentsdb.Queries, pe payee) error {
	if err := pe.lock(ctx, q); err != nil {
		return err
	}
	return pe.refusal(ctx, q)
}

// lockOwn locks a visit for a change of what it owes other than a payment:
// its table, or its open group's tables, since the group's total changes
// too. It returns who pays the visit; a visit that is closed is refused.
func lockOwn(ctx context.Context, q *paymentsdb.Queries, v visit) (payee, error) {
	pe, err := payeeOf(ctx, q, v)
	if err != nil {
		return pe, err
	}
	if err := pe.lock(ctx, q); err != nil {
		return pe, err
	}
	// A group made or undone while this waited for the lock.
	now, err := payeeOf(ctx, q, v)
	if err != nil {
		return pe, err
	}
	if !now.sameAs(pe) {
		if err := now.lock(ctx, q); err != nil {
			return pe, err
		}
		pe = now
	}
	state, err := q.VisitState(ctx, v.ID)
	if err != nil {
		return pe, err
	}
	if !payable(state) {
		return pe, alreadySettled()
	}
	return pe, nil
}

// owes works out what the payee owes now, and whether anything was paid
// toward it.
func (pe payee) owes(ctx context.Context, q *paymentsdb.Queries) (due int64, paid bool, err error) {
	if pe.group == nil {
		b, err := ownBill(ctx, q, pe.visits[0])
		return b.DueCents, len(b.Payments) > 0, err
	}
	g, err := workOutGroup(ctx, q, pe)
	return g.DueCents, len(g.Payments) > 0 || g.paidBefore, err
}

// keepsPaid refuses a change that takes less off the bill of the visit
// whose own bill is own, when that would leave it below what is paid toward
// it already: its own payments, or its group's. 409 already_paid, as live
// service refuses a cancel. The caller holds the tables' locks.
func (pe payee) keepsPaid(ctx context.Context, q *paymentsdb.Queries, own Bill, less int64) error {
	refused := apierr.Conflict(CodeAlreadyPaid, "The bill would be less than what is paid already.")
	if len(own.Payments) > 0 && less > own.DueCents {
		return refused
	}
	if pe.group == nil {
		return nil
	}
	g, err := workOutGroup(ctx, q, pe)
	if err != nil {
		return err
	}
	if len(g.Payments) > 0 && less > g.DueCents {
		return refused
	}
	return nil
}

// take writes a payment of the payee, whose tables the caller locked: its
// amount is split against what is due, and at 0 the payee is settled, by
// the payment's taker. It returns the events, for the caller to record
// last: the payment's on each visit (payment.made, or payment.moved for the
// row of a move that puts it on a visit), and the settling.
func (p *Payments) take(ctx context.Context, tx db.Tx, pe payee, pay paymentsdb.AddPaymentParams, kind string) (paymentsdb.Payment, []events.Event, error) {
	q := paymentsdb.New(tx)
	due, _, err := pe.owes(ctx, q)
	if err != nil {
		return paymentsdb.Payment{}, nil, err
	}
	split := money.SplitPayment(pay.AmountCents, due)
	pay.VisitID, pay.PayGroupID = pe.visitID(), pe.groupID()
	pay.SalesCents, pay.RoundingCents, pay.TipCents = split.Sales, split.Rounding, split.Tip
	row, err := q.AddPayment(ctx, pay)
	if err != nil {
		return row, nil, err
	}
	made, err := p.told(ctx, tx, pe, kind)
	if err != nil {
		return row, nil, err
	}
	if due == split.Sales {
		settled, err := p.settle(ctx, tx, pe, pay.TakenBy)
		if err != nil {
			return row, nil, err
		}
		made = append(made, settled...)
		return row, made, nil
	}
	// Paid in part: the waiter was at the tables all the same.
	for _, v := range pe.visits {
		calls, err := p.service.Answered(ctx, tx, v.TableID)
		if err != nil {
			return row, nil, err
		}
		made = append(made, calls...)
	}
	return row, made, nil
}

// billChanged returns the events of a change of what a payee owes other
// than a payment: bill.changed on each visit; and when it was paid in part
// and now owes nothing, its settling, by the one who made the change. The
// caller holds the tables' locks.
func (p *Payments) billChanged(ctx context.Context, tx db.Tx, pe payee, by uuid.UUID) ([]events.Event, error) {
	made, err := p.told(ctx, tx, pe, eventBillChanged)
	if err != nil {
		return nil, err
	}
	due, paid, err := pe.owes(ctx, paymentsdb.New(tx))
	if err != nil {
		return nil, err
	}
	if due == 0 && paid {
		settled, err := p.settle(ctx, tx, pe, by)
		if err != nil {
			return nil, err
		}
		made = append(made, settled...)
	}
	return made, nil
}

// settle settles every visit of the payee, by by, and a group with them.
func (p *Payments) settle(ctx context.Context, tx db.Tx, pe payee, by uuid.UUID) ([]events.Event, error) {
	var made []events.Event
	for _, v := range pe.visits {
		settled, err := p.service.Settle(ctx, tx, v.ID, by)
		if err != nil {
			return nil, err
		}
		made = append(made, settled...)
	}
	if pe.group != nil {
		if err := paymentsdb.New(tx).CloseGroup(ctx, paymentsdb.CloseGroupParams{State: groupSettled, ID: pe.group.ID}); err != nil {
			return nil, err
		}
	}
	return made, nil
}

// told returns an event of this kind on each visit of the payee, to who is
// told about it.
func (p *Payments) told(ctx context.Context, tx db.Tx, pe payee, kind string) ([]events.Event, error) {
	made := make([]events.Event, len(pe.visits))
	for i, v := range pe.visits {
		to, err := p.service.Audience(ctx, tx, v.TableID, v.ID)
		if err != nil {
			return nil, err
		}
		made[i] = events.Event{Kind: kind, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}
	}
	return made, nil
}

// record writes the events, in order.
func (p *Payments) record(ctx context.Context, tx db.Tx, list []events.Event) error {
	for _, e := range list {
		if err := p.events.Record(ctx, tx, e); err != nil {
			return err
		}
	}
	return nil
}

// left reads what the payee of a payment or a try owes now, and whether it
// is settled. One of visit and group is nil.
func (p *Payments) left(ctx context.Context, visitID, groupID *uuid.UUID) (due int64, settled bool, err error) {
	err = p.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		if groupID != nil {
			pe, err := groupByID(ctx, q, *groupID)
			if err != nil {
				return err
			}
			g, err := workOutGroup(ctx, q, pe)
			due, settled = g.DueCents, g.State == groupSettled
			return err
		}
		v, err := q.GetVisit(ctx, *visitID)
		if err != nil {
			return err
		}
		b, err := workOut(ctx, q, v)
		due, settled = b.DueCents, b.State == visitSettled
		return err
	})
	return due, settled, err
}
