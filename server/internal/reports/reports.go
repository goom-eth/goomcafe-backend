// Package reports reads the numbers of the night report, the owner's
// screens and the shift cash check (GOO-49): the money taken by way and
// bank, what each person did, the discounts, the printed receipts that
// differ, the tables closed unpaid and the tables still open.
//
// Its queries decide no rule. They read the tables of other features, as
// waiterapp's do. What a table owes is paying's rule, which the night
// report asks through Bills, as the waiter app's screens do.
//
// Every query reads some branches over a Range of time. Read a report in
// one snapshot (db.InSnapshot), so that its parts agree.
//
// The night report (GOO-62, night.go) is a branch's day: from the closing
// time before to its own (point 24, days.go). The job MakeDue makes it a
// minute after the day ends and keeps it, the only table this package
// writes; a day made again from the data gives the same numbers. The day
// so far is the same report, made now and not kept.
package reports

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/reports/reportsdb"
)

// Range is what a report reads: some branches, from From up to To.
type Range struct {
	Branches []uuid.UUID
	From, To time.Time
}

// ErrRange is a Range with no branch, or whose time is empty.
var ErrRange = errors.New("reports: a range needs a branch, and From before To")

func (r Range) check() error {
	if len(r.Branches) == 0 || !r.From.Before(r.To) {
		return ErrRange
	}
	return nil
}

// The ways a payment is taken, as payments stores them.
const (
	KindBankChecked = "bank_checked"
	KindCash        = "cash"
	KindNotChecked  = "not_checked"
)

// MoneyLine is the money taken in a branch one way, at one bank: the bank
// it was paid from (none for cash), and the cafe's bank it reached when
// that is another (IntoBank).
type MoneyLine struct {
	BranchID      uuid.UUID
	Kind          string
	Bank          *string
	IntoBank      *string
	Payments      int32
	AmountCents   int64
	SalesCents    int64
	RoundingCents int64
	TipCents      int64
}

// Money is the money taken in the range, by branch, way and bank.
func Money(ctx context.Context, tx db.Tx, r Range) ([]MoneyLine, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	rows, err := reportsdb.New(tx).Money(ctx, reportsdb.MoneyParams{BranchIds: r.Branches, Since: r.From, Until: r.To})
	if err != nil {
		return nil, err
	}
	out := make([]MoneyLine, len(rows))
	for i, row := range rows {
		out[i] = MoneyLine(row)
	}
	return out, nil
}

// Totals is money added up: by way, the tips, and the sales. It balances:
// what was taken, less the tips, is the sales (Balanced).
type Totals struct {
	Payments        int32
	BankCents       int64 // bank-checked
	CashCents       int64
	NotCheckedCents int64
	TipCents        int64
	// SalesCents is the sales parts and the rounding: the day's sales, as
	// the night report counts them. RoundingCents is the rounding in it.
	SalesCents    int64
	RoundingCents int64
}

// TakenCents is all the money taken, every way.
func (t Totals) TakenCents() int64 { return t.BankCents + t.CashCents + t.NotCheckedCents }

// Balanced reports whether the money taken, less the tips, is the sales.
// The payments' own constraint makes every payment so; a total that does
// not balance means a line was lost or counted twice.
func (t Totals) Balanced() bool { return t.TakenCents()-t.TipCents == t.SalesCents }

func (t *Totals) add(l MoneyLine) {
	t.Payments += l.Payments
	switch l.Kind {
	case KindBankChecked:
		t.BankCents += l.AmountCents
	case KindCash:
		t.CashCents += l.AmountCents
	case KindNotChecked:
		t.NotCheckedCents += l.AmountCents
	}
	t.TipCents += l.TipCents
	t.SalesCents += l.SalesCents + l.RoundingCents
	t.RoundingCents += l.RoundingCents
}

// Sum adds money lines up for each branch, and for all of them: the
// owner's "today" of every branch, and the total.
func Sum(lines []MoneyLine) (byBranch map[uuid.UUID]Totals, all Totals) {
	byBranch = map[uuid.UUID]Totals{}
	for _, l := range lines {
		t := byBranch[l.BranchID]
		t.add(l)
		byBranch[l.BranchID] = t
		all.add(l)
	}
	return byBranch, all
}

// Person is what one person did in a branch in the range. Its rules are
// the waiter app's "My day": ConfirmedCents is the worth of the items of
// the orders they confirmed (their sales, on My day), TablesSettled the
// visits their payments settled, CalledAgain the calls a guest had to make
// again, AverageConfirmSeconds how long guests' orders waited for them.
// The money is what they took: all of it, its tips, and its cash, which
// the shift cash check compares with what they declare.
type Person struct {
	BranchID              uuid.UUID
	StaffID               uuid.UUID
	Name                  string
	Role                  string
	OrdersConfirmed       int32
	ConfirmedCents        int64
	AverageConfirmSeconds int32
	TablesSettled         int32
	CalledAgain           int32
	Payments              int32
	AmountCents           int64
	TipCents              int64
	CashCents             int64
}

// People is what each person did in the range, by branch and name: those
// who did anything.
func People(ctx context.Context, tx db.Tx, r Range) ([]Person, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	rows, err := reportsdb.New(tx).People(ctx, reportsdb.PeopleParams{BranchIds: r.Branches, Since: r.From, Until: r.To})
	if err != nil {
		return nil, err
	}
	out := make([]Person, len(rows))
	for i, row := range rows {
		out[i] = Person(row)
	}
	return out, nil
}

// Discount is one discount given: on the whole visit, or on one item.
type Discount struct {
	ID          uuid.UUID
	BranchID    uuid.UUID
	VisitID     uuid.UUID
	TableName   string
	OrderItemID *uuid.UUID
	ItemName    *string
	AmountCents int64
	Percent     *int32
	Reason      string
	GivenBy     uuid.UUID
	GivenByName string
	AskedBy     uuid.UUID
	AskedByName string
	GivenAt     time.Time
}

// Discounts are the discounts given in the range, oldest first.
func Discounts(ctx context.Context, tx db.Tx, r Range) ([]Discount, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	rows, err := reportsdb.New(tx).Discounts(ctx, reportsdb.DiscountsParams{BranchIds: r.Branches, Since: r.From, Until: r.To})
	if err != nil {
		return nil, err
	}
	out := make([]Discount, len(rows))
	for i, row := range rows {
		out[i] = Discount(row)
	}
	return out, nil
}

// ReceiptDifference is a printed receipt that differs from its order: a
// total that is not the order's (DifferenceCents, below 0 when less), no
// number (Number is ""), or a total the waiter changed from the one the
// phone read (Edited).
type ReceiptDifference struct {
	VisitID         uuid.UUID
	BranchID        uuid.UUID
	TableName       string
	VisitState      string
	Number          string
	TotalCents      int64
	OrderCents      int64
	DifferenceCents int64
	Edited          bool
	SavedBy         uuid.UUID
	SavedByName     string
	SavedAt         time.Time
}

// ReceiptDifferences are the printed receipts last saved in the range that
// differ from their order, oldest first.
func ReceiptDifferences(ctx context.Context, tx db.Tx, r Range) ([]ReceiptDifference, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	rows, err := reportsdb.New(tx).ReceiptDifferences(ctx, reportsdb.ReceiptDifferencesParams{BranchIds: r.Branches, Since: r.From, Until: r.To})
	if err != nil {
		return nil, err
	}
	out := make([]ReceiptDifference, len(rows))
	for i, row := range rows {
		out[i] = ReceiptDifference(row)
	}
	return out, nil
}

// ClosedVisit is a visit closed unpaid, and who closed it.
type ClosedVisit struct {
	VisitID      uuid.UUID
	BranchID     uuid.UUID
	TableName    string
	OpenedAt     time.Time
	ClosedAt     *time.Time
	ClosedBy     *uuid.UUID
	ClosedByName *string
}

// ClosedUnpaid are the visits closed unpaid in the range, oldest first.
func ClosedUnpaid(ctx context.Context, tx db.Tx, r Range) ([]ClosedVisit, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	rows, err := reportsdb.New(tx).ClosedUnpaid(ctx, reportsdb.ClosedUnpaidParams{BranchIds: r.Branches, Since: r.From, Until: r.To})
	if err != nil {
		return nil, err
	}
	out := make([]ClosedVisit, len(rows))
	for i, row := range rows {
		out[i] = ClosedVisit(row)
	}
	return out, nil
}

// OpenVisit is a visit that was open at a moment.
type OpenVisit struct {
	VisitID      uuid.UUID
	BranchID     uuid.UUID
	TableName    string
	TableNumber  int32
	OpenedAt     time.Time
	BillAskedAt  *time.Time
	OpenedBy     uuid.UUID
	OpenedByName string
}

// OpenAt are the visits of the branches open at a moment, by branch and
// table: at the end of a day, its tables still open. The same moment gives
// the same list later, once those visits have closed.
func OpenAt(ctx context.Context, tx db.Tx, branches []uuid.UUID, at time.Time) ([]OpenVisit, error) {
	if len(branches) == 0 {
		return nil, ErrRange
	}
	rows, err := reportsdb.New(tx).OpenAt(ctx, reportsdb.OpenAtParams{BranchIds: branches, At: at})
	if err != nil {
		return nil, err
	}
	out := make([]OpenVisit, len(rows))
	for i, row := range rows {
		out[i] = OpenVisit(row)
	}
	return out, nil
}
