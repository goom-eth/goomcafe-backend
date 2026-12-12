package reports

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/ethiopian"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/reports/reportsdb"
)

// CodeDayNotEnded answers the night report of a day that has not ended.
// It is in the API contract.
const CodeDayNotEnded apierr.Code = "day_not_ended"

// MakeEvery is how often the job looks for days that have ended.
const MakeEvery = time.Minute

// Bills is what the night report asks of paying, which owns the bill's
// rules. app gives it paying.
type Bills interface {
	// Bill is a visit's own bill now, read in tx, and the group it pays or
	// paid with.
	Bill(ctx context.Context, tx db.Tx, visit uuid.UUID) (Bill, error)
}

// Bill is a visit's bill, as paying works it out.
type Bill struct {
	// Paid is the sales part of the visit's own payments; Owed, what its
	// own bill still owes.
	Paid, Owed int64
	// Group is the pay group of the visit, not undone; nil when it pays
	// alone.
	Group *Group
}

// Group is a pay group: the sales part of its own payments, and each of
// its visits, in paying's order, with what that visit's own bill owes.
type Group struct {
	Paid  int64
	Parts []Part
}

// Part is a visit of a group, and what its own bill owes.
type Part struct {
	Visit uuid.UUID
	Owed  int64
}

// owes is what a visit had paid, and what it still owed. A group's
// payments are shared among its visits, in paying's order, each taking up
// to what it owes: so the tables of a group, added up, have paid what the
// group paid and owe what the group owes.
func (b Bill) owes(visit uuid.UUID) (paid, owed int64) {
	paid, owed = b.Paid, b.Owed
	if b.Group == nil {
		return paid, owed
	}
	left := b.Group.Paid
	for _, part := range b.Group.Parts {
		share := min(left, part.Owed)
		left -= share
		if part.Visit == visit {
			return paid + share, owed - share
		}
	}
	return paid, owed
}

// Reports serves the night reports, and makes them at each branch's
// closing time.
type Reports struct {
	db    *db.DB
	q     *reportsdb.Queries
	audit *audit.Log
	bills Bills
	clock clock.Clock
}

// New returns the reports.
func New(database *db.DB, log *audit.Log, bills Bills, clk clock.Clock) *Reports {
	return &Reports{db: database, q: reportsdb.New(database), audit: log, bills: bills, clock: clk}
}

// Register adds the routes of the night report, the shift cash check and
// the owner's numbers.
func (s *Reports) Register(api *access.Router) {
	api.Get(access.Manager, "/branches/{branch_id}/today", s.today)
	api.Get(access.Manager, "/branches/{branch_id}/night-reports", s.listNightReports)
	api.Get(access.Manager, "/branches/{branch_id}/night-reports/{date}", s.getNightReport)
	api.Get(access.Manager, "/shifts/{shift_id}/cash", s.shiftCash)
	api.Put(access.Manager, "/shifts/{shift_id}/cash/{staff_id}", s.setShiftCash)
	api.Get(access.Owner, "/reports/today", s.cafeToday)
	api.Get(access.Owner, "/reports/staff", s.staffNumbers)
	api.Get(access.Owner, "/reports/receipt-differences", s.receiptDifferences)
	api.Get(access.Owner, "/reports/price-changes", s.priceChanges)
}

// The night report, as the contract's schemas name it.

// ReportDay matches the ReportDay schema.
type ReportDay struct {
	Date      string    `json:"date"`
	Ethiopian string    `json:"ethiopian"`
	StartsAt  time.Time `json:"starts_at"`
	EndsAt    time.Time `json:"ends_at"`
}

// MoneyTotals matches the MoneyTotals schema.
type MoneyTotals struct {
	Payments        int32 `json:"payments"`
	TakenCents      int64 `json:"taken_cents"`
	BankCents       int64 `json:"bank_cents"`
	CashCents       int64 `json:"cash_cents"`
	NotCheckedCents int64 `json:"not_checked_cents"`
	TipCents        int64 `json:"tip_cents"`
	SalesCents      int64 `json:"sales_cents"`
	RoundingCents   int64 `json:"rounding_cents"`
	Balanced        bool  `json:"balanced"`
}

// ReportMoneyLine matches the ReportMoneyLine schema.
type ReportMoneyLine struct {
	Kind          string  `json:"kind"`
	Bank          *string `json:"bank"`
	IntoBank      *string `json:"into_bank"`
	Payments      int32   `json:"payments"`
	AmountCents   int64   `json:"amount_cents"`
	TipCents      int64   `json:"tip_cents"`
	SalesCents    int64   `json:"sales_cents"`
	RoundingCents int64   `json:"rounding_cents"`
}

// ReportDiscount matches the ReportDiscount schema.
type ReportDiscount struct {
	ID          uuid.UUID  `json:"id"`
	VisitID     uuid.UUID  `json:"visit_id"`
	TableName   string     `json:"table_name"`
	OrderItemID *uuid.UUID `json:"order_item_id"`
	ItemName    *string    `json:"item_name"`
	AmountCents int64      `json:"amount_cents"`
	Percent     *int32     `json:"percent"`
	Reason      string     `json:"reason"`
	GivenBy     uuid.UUID  `json:"given_by"`
	GivenByName string     `json:"given_by_name"`
	AskedBy     uuid.UUID  `json:"asked_by"`
	AskedByName string     `json:"asked_by_name"`
	GivenAt     time.Time  `json:"given_at"`
}

// ReportReceipt matches the ReceiptDifference schema.
type ReportReceipt struct {
	VisitID         uuid.UUID `json:"visit_id"`
	BranchID        uuid.UUID `json:"branch_id"`
	TableName       string    `json:"table_name"`
	VisitState      string    `json:"visit_state"`
	Number          string    `json:"number"`
	TotalCents      int64     `json:"total_cents"`
	OrderCents      int64     `json:"order_cents"`
	DifferenceCents int64     `json:"difference_cents"`
	Edited          bool      `json:"edited"`
	SavedBy         uuid.UUID `json:"saved_by"`
	SavedByName     string    `json:"saved_by_name"`
	SavedAt         time.Time `json:"saved_at"`
}

// ReportOpenTable matches the ReportOpenTable schema.
type ReportOpenTable struct {
	VisitID      uuid.UUID  `json:"visit_id"`
	TableName    string     `json:"table_name"`
	TableNumber  int32      `json:"table_number"`
	OpenedAt     time.Time  `json:"opened_at"`
	BillAskedAt  *time.Time `json:"bill_asked_at"`
	OpenedBy     uuid.UUID  `json:"opened_by"`
	OpenedByName string     `json:"opened_by_name"`
	PaidCents    int64      `json:"paid_cents"`
	OwedCents    int64      `json:"owed_cents"`
}

// ReportUnpaidTable matches the ReportUnpaidTable schema.
type ReportUnpaidTable struct {
	VisitID      uuid.UUID `json:"visit_id"`
	TableName    string    `json:"table_name"`
	OpenedAt     time.Time `json:"opened_at"`
	ClosedAt     time.Time `json:"closed_at"`
	ClosedBy     uuid.UUID `json:"closed_by"`
	ClosedByName string    `json:"closed_by_name"`
	OwedCents    int64     `json:"owed_cents"`
}

// PersonNumbers matches the PersonNumbers schema.
type PersonNumbers struct {
	BranchID              uuid.UUID `json:"branch_id"`
	StaffID               uuid.UUID `json:"staff_id"`
	Name                  string    `json:"name"`
	Role                  string    `json:"role"`
	OrdersConfirmed       int32     `json:"orders_confirmed"`
	ConfirmedCents        int64     `json:"confirmed_cents"`
	AverageConfirmSeconds int32     `json:"average_confirm_seconds"`
	TablesSettled         int32     `json:"tables_settled"`
	CalledAgain           int32     `json:"called_again"`
	Payments              int32     `json:"payments"`
	AmountCents           int64     `json:"amount_cents"`
	TipCents              int64     `json:"tip_cents"`
	CashCents             int64     `json:"cash_cents"`
	Ratings               int32     `json:"ratings"`
	StarsAverage          *float64  `json:"stars_average"`
}

// NightReport matches the NightReport schema.
type NightReport struct {
	BranchID           uuid.UUID           `json:"branch_id"`
	BranchName         string              `json:"branch_name"`
	Day                ReportDay           `json:"day"`
	Final              bool                `json:"final"`
	ProducedAt         time.Time           `json:"produced_at"`
	Totals             MoneyTotals         `json:"totals"`
	Money              []ReportMoneyLine   `json:"money"`
	Discounts          []ReportDiscount    `json:"discounts"`
	ReceiptDifferences []ReportReceipt     `json:"receipt_differences"`
	OpenTables         []ReportOpenTable   `json:"open_tables"`
	ClosedUnpaid       []ReportUnpaidTable `json:"closed_unpaid"`
	People             []PersonNumbers     `json:"people"`
}

// NightReportSummary matches the NightReportSummary schema.
type NightReportSummary struct {
	Day        json.RawMessage `json:"day"`
	ProducedAt time.Time       `json:"produced_at"`
	Totals     json.RawMessage `json:"totals"`
}

// NightReportList matches the NightReportList schema.
type NightReportList struct {
	Reports []NightReportSummary `json:"reports"`
}

func reportDay(d Day) ReportDay {
	return ReportDay{
		Date:      d.Date.Format(time.DateOnly),
		Ethiopian: ethiopian.Of(d.Date).String(),
		StartsAt:  d.Start,
		EndsAt:    d.End,
	}
}

func moneyTotals(t Totals) MoneyTotals {
	return MoneyTotals{
		Payments: t.Payments, TakenCents: t.TakenCents(),
		BankCents: t.BankCents, CashCents: t.CashCents, NotCheckedCents: t.NotCheckedCents,
		TipCents: t.TipCents, SalesCents: t.SalesCents, RoundingCents: t.RoundingCents,
		Balanced: t.Balanced(),
	}
}

// branch is what a branch's days and reports are made from.
type branch = reportsdb.DayBranchRow

// build makes the night report of a branch's day, from its start up to
// until: the day's end for a night report, now for the day so far. The
// tables still open are those open at until; what they owe, and what the
// tables closed unpaid owed, is paying's, as it is when it is built.
func (s *Reports) build(ctx context.Context, tx db.Tx, b branch, d Day, until time.Time) (NightReport, error) {
	out := NightReport{
		BranchID: b.ID, BranchName: b.Name, Day: reportDay(d), Final: until.Equal(d.End),
		Money: []ReportMoneyLine{}, Discounts: []ReportDiscount{}, ReceiptDifferences: []ReportReceipt{},
		OpenTables: []ReportOpenTable{}, ClosedUnpaid: []ReportUnpaidTable{}, People: []PersonNumbers{},
	}
	if !until.After(d.Start) {
		// The first moment of a day: nothing has happened in it yet.
		out.Totals = moneyTotals(Totals{})
		return out, nil
	}
	r := Range{Branches: []uuid.UUID{b.ID}, From: d.Start, To: until}

	lines, err := Money(ctx, tx, r)
	if err != nil {
		return out, err
	}
	_, all := Sum(lines)
	out.Totals = moneyTotals(all)
	for _, l := range lines {
		out.Money = append(out.Money, ReportMoneyLine{
			Kind: l.Kind, Bank: l.Bank, IntoBank: l.IntoBank, Payments: l.Payments,
			AmountCents: l.AmountCents, TipCents: l.TipCents,
			SalesCents: l.SalesCents + l.RoundingCents, RoundingCents: l.RoundingCents,
		})
	}

	given, err := Discounts(ctx, tx, r)
	if err != nil {
		return out, err
	}
	for _, g := range given {
		out.Discounts = append(out.Discounts, ReportDiscount{
			ID: g.ID, VisitID: g.VisitID, TableName: g.TableName, OrderItemID: g.OrderItemID, ItemName: g.ItemName,
			AmountCents: g.AmountCents, Percent: g.Percent, Reason: g.Reason,
			GivenBy: g.GivenBy, GivenByName: g.GivenByName, AskedBy: g.AskedBy, AskedByName: g.AskedByName, GivenAt: g.GivenAt,
		})
	}

	receipts, err := ReceiptDifferences(ctx, tx, r)
	if err != nil {
		return out, err
	}
	for _, rd := range receipts {
		out.ReceiptDifferences = append(out.ReceiptDifferences, ReportReceipt(rd))
	}

	open, err := OpenAt(ctx, tx, r.Branches, until)
	if err != nil {
		return out, err
	}
	for _, v := range open {
		bill, err := s.bills.Bill(ctx, tx, v.VisitID)
		if err != nil {
			return out, err
		}
		paid, owed := bill.owes(v.VisitID)
		out.OpenTables = append(out.OpenTables, ReportOpenTable{
			VisitID: v.VisitID, TableName: v.TableName, TableNumber: v.TableNumber,
			OpenedAt: v.OpenedAt, BillAskedAt: v.BillAskedAt, OpenedBy: v.OpenedBy, OpenedByName: v.OpenedByName,
			PaidCents: paid, OwedCents: owed,
		})
	}

	closed, err := ClosedUnpaid(ctx, tx, r)
	if err != nil {
		return out, err
	}
	for _, v := range closed {
		bill, err := s.bills.Bill(ctx, tx, v.VisitID)
		if err != nil {
			return out, err
		}
		_, owed := bill.owes(v.VisitID)
		t := ReportUnpaidTable{VisitID: v.VisitID, TableName: v.TableName, OpenedAt: v.OpenedAt, OwedCents: owed}
		// The database sets all three when a visit is closed unpaid.
		if v.ClosedAt != nil {
			t.ClosedAt = *v.ClosedAt
		}
		if v.ClosedBy != nil {
			t.ClosedBy = *v.ClosedBy
		}
		if v.ClosedByName != nil {
			t.ClosedByName = *v.ClosedByName
		}
		out.ClosedUnpaid = append(out.ClosedUnpaid, t)
	}

	out.People, err = people(ctx, tx, r)
	return out, err
}

// people is what each person did in the range, with the stars they were
// given in it, by branch and name. A person given stars who did nothing
// else in it (a guest who rated the next morning) has a line too.
func people(ctx context.Context, tx db.Tx, r Range) ([]PersonNumbers, error) {
	did, err := People(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	stars, err := reportsdb.New(tx).Stars(ctx, reportsdb.StarsParams{BranchIds: r.Branches, Since: r.From, Until: r.To})
	if err != nil {
		return nil, err
	}
	type key struct{ branch, staff uuid.UUID }
	at := map[key]int{}
	out := make([]PersonNumbers, 0, len(did))
	for _, p := range did {
		at[key{p.BranchID, p.StaffID}] = len(out)
		out = append(out, PersonNumbers{
			BranchID: p.BranchID, StaffID: p.StaffID, Name: p.Name, Role: p.Role,
			OrdersConfirmed: p.OrdersConfirmed, ConfirmedCents: p.ConfirmedCents,
			AverageConfirmSeconds: p.AverageConfirmSeconds, TablesSettled: p.TablesSettled,
			CalledAgain: p.CalledAgain, Payments: p.Payments, AmountCents: p.AmountCents,
			TipCents: p.TipCents, CashCents: p.CashCents,
		})
	}
	for _, st := range stars {
		i, ok := at[key{st.BranchID, st.StaffID}]
		if !ok {
			i = len(out)
			out = append(out, PersonNumbers{BranchID: st.BranchID, StaffID: st.StaffID, Name: st.Name, Role: st.Role})
		}
		average := math.Round(st.StarsAverage*10) / 10
		out[i].Ratings, out[i].StarsAverage = st.Ratings, &average
	}
	slices.SortStableFunc(out, func(a, b PersonNumbers) int {
		return cmp.Or(
			strings.Compare(a.BranchID.String(), b.BranchID.String()),
			strings.Compare(a.Name, b.Name),
			strings.Compare(a.StaffID.String(), b.StaffID.String()),
		)
	})
	return out, nil
}

// days are a branch's days after its last night report, up to the day in
// progress at now, which is last. Without a report, they begin with the day
// the branch was made in.
func days(ctx context.Context, q *reportsdb.Queries, b branch, now time.Time) ([]Day, error) {
	var d Day
	switch last, err := q.LastNightReport(ctx, b.ID); {
	case db.IsNoRows(err):
		d = dayAt(b.CreatedAt, b.ClosingMinute)
	case err != nil:
		return nil, err
	default:
		d = Day{Date: last.Day.Time, End: last.EndsAt}.next(b.ClosingMinute)
	}
	out := []Day{d}
	for !d.End.After(now) {
		d = d.next(b.ClosingMinute)
		out = append(out, d)
	}
	return out, nil
}

// MakeDue makes the night report of every day that has ended in a branch
// switched on: at its closing time, and for the days missed while the
// server was down. It is the job "reports.night".
func (s *Reports) MakeDue(ctx context.Context) error {
	rows, err := s.q.DayBranches(ctx, true)
	if err != nil {
		return err
	}
	var errs []error
	for _, b := range rows {
		if err := s.catchUp(ctx, b.ID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// catchUp makes the night reports of the branch's days that have ended,
// oldest first. Two at once make the same report, and the second is left
// out: a day made again from the data gives the same numbers.
func (s *Reports) catchUp(ctx context.Context, id uuid.UUID) error {
	now := s.clock.Now()
	b, err := s.q.DayBranch(ctx, id)
	if err != nil {
		return err
	}
	ds, err := days(ctx, s.q, b, now)
	if err != nil {
		return err
	}
	for _, d := range ds {
		if !d.ready(now) {
			return nil
		}
		if err := s.make(ctx, b, d, now); err != nil {
			return err
		}
	}
	return nil
}

// make builds the night report of an ended day in one snapshot, and keeps
// it.
func (s *Reports) make(ctx context.Context, b branch, d Day, now time.Time) error {
	var rep NightReport
	err := s.db.InSnapshot(ctx, func(tx db.Tx) error {
		var err error
		rep, err = s.build(ctx, tx, b, d, d.End)
		return err
	})
	if err != nil {
		return err
	}
	rep.ProducedAt = now
	raw, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	return s.q.AddNightReport(ctx, reportsdb.AddNightReportParams{
		BranchID: b.ID, Day: pgtype.Date{Time: d.Date, Valid: true},
		StartsAt: d.Start, EndsAt: d.End, ProducedAt: now, Report: raw,
	})
}

// branchFromPath reads the branch of the address: not_found for a branch
// the caller does not work in, or that does not exist.
func (s *Reports) branchFromPath(r *http.Request) (branch, error) {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return branch{}, err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, id); err != nil {
		return branch{}, err
	}
	b, err := s.q.DayBranch(ctx, id)
	if db.IsNoRows(err) {
		return branch{}, apierr.NotFound("There is no such branch.")
	}
	return b, err
}

// today is GET /branches/{branch_id}/today: the night report of the day in
// progress, built now, and not kept.
func (s *Reports) today(w http.ResponseWriter, r *http.Request) error {
	b, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	now := s.clock.Now()
	var rep NightReport
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		ds, err := days(ctx, reportsdb.New(tx), b, now)
		if err != nil {
			return err
		}
		rep, err = s.build(ctx, tx, b, ds[len(ds)-1], now)
		return err
	})
	if err != nil {
		return err
	}
	rep.Final, rep.ProducedAt = false, now
	return httpx.JSON(w, http.StatusOK, rep)
}

// getNightReport is GET /branches/{branch_id}/night-reports/{date}: the
// report as it was made. The days that have ended are made first, so a
// report the job has not reached yet is there too.
func (s *Reports) getNightReport(w http.ResponseWriter, r *http.Request) error {
	b, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	date, err := time.Parse(time.DateOnly, r.PathValue("date"))
	if err != nil {
		return apierr.NotFound("There is no such day.")
	}
	ctx := r.Context()
	if err := s.catchUp(ctx, b.ID); err != nil {
		return err
	}
	raw, err := s.q.GetNightReport(ctx, reportsdb.GetNightReportParams{BranchID: b.ID, Day: pgtype.Date{Time: date, Valid: true}})
	switch {
	case err == nil:
		return httpx.JSON(w, http.StatusOK, json.RawMessage(raw))
	case !db.IsNoRows(err):
		return err
	}
	ds, err := days(ctx, s.q, b, s.clock.Now())
	if err != nil {
		return err
	}
	if !date.Before(ds[0].Date) {
		return apierr.Conflict(CodeDayNotEnded, "The day has not ended: its numbers so far are in GET /branches/{branch_id}/today.")
	}
	return apierr.NotFound("The branch has no night report of this day: it did not exist yet.")
}

// listDays is the most days a range holds, and listDefault the days of a
// range that is left out.
const (
	listDays    = 366
	listDefault = 31
)

// listNightReports is GET /branches/{branch_id}/night-reports: the reports
// of the days in the range, newest first.
func (s *Reports) listNightReports(w http.ResponseWriter, r *http.Request) error {
	b, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := s.catchUp(ctx, b.ID); err != nil {
		return err
	}
	ds, err := days(ctx, s.q, b, s.clock.Now())
	if err != nil {
		return err
	}
	current := ds[len(ds)-1].Date
	first, last, err := rangeOf(r, current)
	if err != nil {
		return err
	}
	rows, err := s.q.NightReports(ctx, reportsdb.NightReportsParams{
		BranchID: b.ID, First: pgtype.Date{Time: first, Valid: true}, Last: pgtype.Date{Time: last, Valid: true},
	})
	if err != nil {
		return err
	}
	out := NightReportList{Reports: make([]NightReportSummary, len(rows))}
	for i, row := range rows {
		out.Reports[i] = NightReportSummary{Day: json.RawMessage(row.Day), ProducedAt: row.ProducedAt, Totals: json.RawMessage(row.Totals)}
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// rangeOf reads "from" and "to" from the query, both included. Left out,
// the range is the listDefault days up to current, the day in progress.
func rangeOf(r *http.Request, current time.Time) (first, last time.Time, err error) {
	var v valid.Fields
	query := r.URL.Query()
	last = current
	if raw := query.Get("to"); raw != "" {
		if last, err = time.Parse(time.DateOnly, raw); err != nil {
			v.Add("to", "invalid", "Must be a date, YYYY-MM-DD.")
		}
	}
	first = last.AddDate(0, 0, 1-listDefault)
	if raw := query.Get("from"); raw != "" {
		if first, err = time.Parse(time.DateOnly, raw); err != nil {
			v.Add("from", "invalid", "Must be a date, YYYY-MM-DD.")
		}
	}
	if err := v.Err(); err != nil {
		return first, last, err
	}
	if last.Before(first) || !last.Before(first.AddDate(0, 0, listDays)) {
		v.Add("to", "out_of_range", "Must be from the day of from to 365 days after it.")
	}
	return first, last, v.Err()
}
