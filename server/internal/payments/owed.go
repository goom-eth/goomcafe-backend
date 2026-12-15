package payments

import (
	"context"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/db"
)

// Owed is what a visit owes now, read in tx, for the waiter app's screens:
// its own bill, and its open pay group's when it pays together (nil
// otherwise). app gives it to package waiterapp.
func (p *Payments) Owed(ctx context.Context, tx db.Tx, visit uuid.UUID) (Bill, *PayGroup, error) {
	q := paymentsdb.New(tx)
	v, err := q.GetVisit(ctx, visit)
	if err != nil {
		return Bill{}, nil, err
	}
	b, err := ownBill(ctx, q, v)
	if err != nil {
		return Bill{}, nil, err
	}
	pe, err := payeeOf(ctx, q, v)
	if err != nil || pe.group == nil {
		return b, nil, err
	}
	b.PayGroupID = &pe.group.ID
	g, err := workOutGroup(ctx, q, pe)
	if err != nil {
		return Bill{}, nil, err
	}
	return b, &g, nil
}

// OwedMany is Owed of many visits, read in tx, as the staff pages' lists
// of days and weeks need it. A visit in a group is read by Owed; the
// others, nearly all, take eight queries between them. A visit that does
// not exist is left out.
func (p *Payments) OwedMany(ctx context.Context, tx db.Tx, visits []uuid.UUID) (map[uuid.UUID]Bill, map[uuid.UUID]*PayGroup, error) {
	bills, groups := map[uuid.UUID]Bill{}, map[uuid.UUID]*PayGroup{}
	if len(visits) == 0 {
		return bills, groups, nil
	}
	q := paymentsdb.New(tx)
	alone, err := q.VisitsInGroups(ctx, visits)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range alone {
		b, g, err := p.Owed(ctx, tx, id)
		if err != nil {
			return nil, nil, err
		}
		bills[id], groups[id] = b, g
	}
	rest := make([]uuid.UUID, 0, len(visits))
	for _, id := range visits {
		if _, done := bills[id]; !done {
			rest = append(rest, id)
		}
	}
	if len(rest) == 0 {
		return bills, groups, nil
	}
	rate, err := q.VATRate(ctx)
	if err != nil {
		return nil, nil, err
	}
	vs, err := q.ManyVisits(ctx, rest)
	if err != nil {
		return nil, nil, err
	}
	items, err := q.ManyItemsCents(ctx, rest)
	if err != nil {
		return nil, nil, err
	}
	paid, err := q.ManyVisitPayments(ctx, rest)
	if err != nil {
		return nil, nil, err
	}
	given, err := q.ManyVisitDiscounts(ctx, rest)
	if err != nil {
		return nil, nil, err
	}
	printed, err := q.ManyPrintedReceipts(ctx, rest)
	if err != nil {
		return nil, nil, err
	}
	after, err := q.ManyItemsCentsAfterReceipt(ctx, rest)
	if err != nil {
		return nil, nil, err
	}
	printedOf := make(map[uuid.UUID]paymentsdb.PrintedReceipt, len(printed))
	for _, r := range printed {
		printedOf[r.VisitID] = r
	}
	afterOf := make(map[uuid.UUID]int64, len(after))
	for _, a := range after {
		afterOf[a.VisitID] = a.Cents
	}
	itemsOf := make(map[uuid.UUID]int64, len(items))
	for _, i := range items {
		itemsOf[i.VisitID] = i.Cents
	}
	paidOf := map[uuid.UUID][]paymentsdb.Payment{}
	for _, row := range paid {
		paidOf[*row.VisitID] = append(paidOf[*row.VisitID], row)
	}
	givenOf := map[uuid.UUID][]paymentsdb.VisitDiscountsRow{}
	for _, d := range given {
		givenOf[d.Discount.VisitID] = append(givenOf[d.Discount.VisitID], paymentsdb.VisitDiscountsRow(d))
	}
	for _, row := range vs {
		b := billOf(visit(row), itemsOf[row.ID], givenOf[row.ID])
		if r, ok := printedOf[row.ID]; ok {
			printedOn(&b, r, afterOf[row.ID])
		}
		paidOn(&b, rate, paidOf[row.ID])
		bills[row.ID], groups[row.ID] = b, nil
	}
	return bills, groups, nil
}

// BillAndGroup is a visit's own bill now, read in tx, and the group it pays
// or paid with: open, settled or closed unpaid, not undone; nil when it
// pays alone. app gives it to the night report, which shares a group's
// payments among its visits.
func (p *Payments) BillAndGroup(ctx context.Context, tx db.Tx, visit uuid.UUID) (Bill, *PayGroup, error) {
	q := paymentsdb.New(tx)
	v, err := q.GetVisit(ctx, visit)
	if err != nil {
		return Bill{}, nil, err
	}
	b, err := ownBill(ctx, q, v)
	if err != nil {
		return Bill{}, nil, err
	}
	g, err := q.GroupOf(ctx, v.ID)
	if db.IsNoRows(err) {
		return b, nil, nil
	}
	if err != nil {
		return Bill{}, nil, err
	}
	b.PayGroupID = &g.ID
	pe, err := groupByID(ctx, q, g.ID)
	if err != nil {
		return Bill{}, nil, err
	}
	group, err := workOutGroup(ctx, q, pe)
	if err != nil {
		return Bill{}, nil, err
	}
	return b, &group, nil
}

// BillChanged is a change of what an open visit owes made by live service,
// as when the waiter app takes a confirmed line off: the visit's payee is
// told (bill.changed), and settled, by by, when it was paid in part and
// owes nothing now. The caller holds the visit's table's lock; the
// payee's other tables are locked here. It returns the events, for the
// caller to record.
func (p *Payments) BillChanged(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error) {
	q := paymentsdb.New(tx)
	v, err := q.GetVisit(ctx, visit)
	if err != nil {
		return nil, err
	}
	pe, err := lockOwn(ctx, q, v)
	if err != nil {
		return nil, err
	}
	return p.billChanged(ctx, tx, pe, by)
}
