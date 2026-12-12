package reports

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/reports/reportsdb"
)

// The owner's numbers (GOO-94): live, from the one database, every branch
// on its own day.

// BranchToday matches the BranchToday schema.
type BranchToday struct {
	BranchID           uuid.UUID   `json:"branch_id"`
	BranchName         string      `json:"branch_name"`
	Day                ReportDay   `json:"day"`
	Totals             MoneyTotals `json:"totals"`
	OpenTables         int         `json:"open_tables"`
	OpenOwedCents      int64       `json:"open_owed_cents"`
	ClosedUnpaid       int         `json:"closed_unpaid"`
	ClosedUnpaidCents  int64       `json:"closed_unpaid_cents"`
	DiscountCents      int64       `json:"discount_cents"`
	ReceiptDifferences int         `json:"receipt_differences"`
}

// CafeToday matches the CafeToday schema.
type CafeToday struct {
	Branches     []BranchToday `json:"branches"`
	Total        MoneyTotals   `json:"total"`
	PriceChanges int32         `json:"price_changes"`
}

// StaffNumbers matches the StaffNumbers schema.
type StaffNumbers struct {
	From   string          `json:"from"`
	To     string          `json:"to"`
	People []PersonNumbers `json:"people"`
}

// ReceiptDifferenceList matches the ReceiptDifferenceList schema.
type ReceiptDifferenceList struct {
	Receipts []ReportReceipt `json:"receipts"`
}

// PriceChangeList matches the PriceChangeList schema.
type PriceChangeList struct {
	Changes []PriceChange `json:"changes"`
}

// PriceChange matches the PriceChange schema: a price changed, with the
// names of the moment it was.
type PriceChange struct {
	AuditID   uuid.UUID  `json:"audit_id"`
	At        time.Time  `json:"at"`
	BranchID  *uuid.UUID `json:"branch_id"`
	ThingType string     `json:"thing_type"`
	ThingID   uuid.UUID  `json:"thing_id"`
	ItemName  string     `json:"item_name"`
	PartName  *string    `json:"part_name"`
	FromCents int64      `json:"from_cents"`
	ToCents   int64      `json:"to_cents"`
	StaffID   uuid.UUID  `json:"staff_id"`
	StaffName string     `json:"staff_name"`
}

// summary is a branch's line of the owner's Today: its day so far, in
// short.
func summary(rep NightReport) BranchToday {
	out := BranchToday{
		BranchID: rep.BranchID, BranchName: rep.BranchName, Day: rep.Day, Totals: rep.Totals,
		OpenTables: len(rep.OpenTables), ClosedUnpaid: len(rep.ClosedUnpaid),
		ReceiptDifferences: len(rep.ReceiptDifferences),
	}
	for _, t := range rep.OpenTables {
		out.OpenOwedCents += t.OwedCents
	}
	for _, t := range rep.ClosedUnpaid {
		out.ClosedUnpaidCents += t.OwedCents
	}
	for _, d := range rep.Discounts {
		out.DiscountCents += d.AmountCents
	}
	return out
}

// add adds a branch's totals to the cafe's. They balance when each does.
func (t *MoneyTotals) add(b MoneyTotals) {
	t.Payments += b.Payments
	t.TakenCents += b.TakenCents
	t.BankCents += b.BankCents
	t.CashCents += b.CashCents
	t.NotCheckedCents += b.NotCheckedCents
	t.TipCents += b.TipCents
	t.SalesCents += b.SalesCents
	t.RoundingCents += b.RoundingCents
	t.Balanced = t.TakenCents == t.BankCents+t.CashCents+t.NotCheckedCents && t.TakenCents-t.TipCents == t.SalesCents
}

// cafeToday is GET /reports/today: each branch switched on, by name, with
// its day so far, and the total; and the prices changed since the first of
// those days began. Read in one snapshot, so that the total is the sum.
func (s *Reports) cafeToday(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	now := s.clock.Now()
	out := CafeToday{Branches: []BranchToday{}, Total: MoneyTotals{Balanced: true}}
	err := s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := reportsdb.New(tx)
		rows, err := q.DayBranches(ctx, true)
		if err != nil {
			return err
		}
		since := now
		for _, row := range rows {
			b := branch(row)
			ds, err := days(ctx, q, b, now)
			if err != nil {
				return err
			}
			d := ds[len(ds)-1]
			rep, err := s.build(ctx, tx, b, d, now)
			if err != nil {
				return err
			}
			line := summary(rep)
			out.Branches = append(out.Branches, line)
			out.Total.add(line.Totals)
			if d.Start.Before(since) {
				since = d.Start
			}
		}
		if since.Before(now) {
			out.PriceChanges, err = q.PriceChanges(ctx, reportsdb.PriceChangesParams{Since: since, Until: now})
		}
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// span is a branch's time over a range of its days: from the start of the
// first to the end of the last, or now if that is sooner.
type span struct {
	branch   branch
	from, to time.Time
}

// spans reads the range of days and the branch of the query, "from", "to"
// and "branch_id", and gives each branch's time over it. A date left out
// is the day in progress: the latest of the branches', which differ when
// their closing times do. The ended days are made first, so that each has
// the start and end it was reported with.
func (s *Reports) spans(r *http.Request) (first, last time.Time, out []span, err error) {
	ctx := r.Context()
	query := r.URL.Query()
	var v valid.Fields
	var only *uuid.UUID
	if raw := query.Get("branch_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			v.Add("branch_id", "invalid", "Must be a branch's ID.")
		}
		only = &id
	}
	dates := map[string]*time.Time{"from": nil, "to": nil}
	for name := range dates {
		if raw := query.Get(name); raw != "" {
			d, err := time.Parse(time.DateOnly, raw)
			if err != nil {
				v.Add(name, "invalid", "Must be a date, YYYY-MM-DD.")
			}
			dates[name] = &d
		}
	}
	if err := v.Err(); err != nil {
		return first, last, nil, err
	}

	var branches []branch
	if only != nil {
		b, err := s.q.DayBranch(ctx, *only)
		if db.IsNoRows(err) {
			return first, last, nil, apierr.NotFound("There is no such branch.")
		}
		if err != nil {
			return first, last, nil, err
		}
		branches = []branch{b}
	} else {
		rows, err := s.q.DayBranches(ctx, false)
		if err != nil {
			return first, last, nil, err
		}
		for _, row := range rows {
			branches = append(branches, branch(row))
		}
	}

	now := s.clock.Now()
	var today time.Time
	progress := make([][]Day, len(branches))
	for i, b := range branches {
		if err := s.catchUp(ctx, b.ID); err != nil {
			return first, last, nil, err
		}
		if progress[i], err = days(ctx, s.q, b, now); err != nil {
			return first, last, nil, err
		}
		if d := progress[i][len(progress[i])-1].Date; d.After(today) {
			today = d
		}
	}
	first, last = today, today
	if d := dates["from"]; d != nil {
		first = *d
	}
	if d := dates["to"]; d != nil {
		last = *d
	}
	if last.Before(first) || !last.Before(first.AddDate(0, 0, listDays)) {
		v.Add("to", "out_of_range", "Must be from the day of from to 365 days after it.")
		return first, last, nil, v.Err()
	}

	for i, b := range branches {
		from, err := s.dayOf(ctx, b, progress[i], first)
		if err != nil {
			return first, last, nil, err
		}
		to, err := s.dayOf(ctx, b, progress[i], last)
		if err != nil {
			return first, last, nil, err
		}
		end := to.End
		if now.Before(end) {
			end = now
		}
		if end.After(from.Start) {
			out = append(out, span{branch: b, from: from.Start, to: end})
		}
	}
	return first, last, out, nil
}

// dayOf is the branch's day of a date: as it was reported, once it has
// ended; otherwise the day in progress, or one after it at today's closing
// time. A day before the branch existed holds nothing, at any time.
func (s *Reports) dayOf(ctx context.Context, b branch, progress []Day, date time.Time) (Day, error) {
	switch stored, err := s.q.StoredDay(ctx, reportsdb.StoredDayParams{BranchID: b.ID, Day: pgtype.Date{Time: date, Valid: true}}); {
	case err == nil:
		return Day{Date: date, Start: stored.StartsAt, End: stored.EndsAt}, nil
	case !db.IsNoRows(err):
		return Day{}, err
	}
	if i := slices.IndexFunc(progress, func(d Day) bool { return d.Date.Equal(date) }); i >= 0 {
		return progress[i], nil
	}
	d := progress[len(progress)-1]
	if date.Before(d.Date) {
		return Day{Date: date, Start: endOf(date.AddDate(0, 0, -1), b.ClosingMinute), End: endOf(date, b.ClosingMinute)}, nil
	}
	for d.Date.Before(date) {
		d = d.next(b.ClosingMinute)
	}
	return d, nil
}

// staffNumbers is GET /reports/staff: what each person did over the days,
// with their stars, by branch and name.
func (s *Reports) staffNumbers(w http.ResponseWriter, r *http.Request) error {
	first, last, spans, err := s.spans(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	out := StaffNumbers{From: first.Format(time.DateOnly), To: last.Format(time.DateOnly), People: []PersonNumbers{}}
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		for _, sp := range spans {
			people, err := people(ctx, tx, Range{Branches: []uuid.UUID{sp.branch.ID}, From: sp.from, To: sp.to})
			if err != nil {
				return err
			}
			out.People = append(out.People, people...)
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Each branch's people are by name; the branches, by ID, as in the
	// night report.
	slices.SortStableFunc(out.People, func(a, b PersonNumbers) int { return bytes.Compare(a.BranchID[:], b.BranchID[:]) })
	return httpx.JSON(w, http.StatusOK, out)
}

// receiptDifferences is GET /reports/receipt-differences: the printed
// receipts saved in the days that differ from their order, oldest first.
func (s *Reports) receiptDifferences(w http.ResponseWriter, r *http.Request) error {
	_, _, spans, err := s.spans(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	out := ReceiptDifferenceList{Receipts: []ReportReceipt{}}
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		for _, sp := range spans {
			rows, err := ReceiptDifferences(ctx, tx, Range{Branches: []uuid.UUID{sp.branch.ID}, From: sp.from, To: sp.to})
			if err != nil {
				return err
			}
			for _, rd := range rows {
				out.Receipts = append(out.Receipts, ReportReceipt(rd))
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	slices.SortStableFunc(out.Receipts, func(a, b ReportReceipt) int { return a.SavedAt.Compare(b.SavedAt) })
	return httpx.JSON(w, http.StatusOK, out)
}

// priceChanges is GET /reports/price-changes: "3 price changes today". For
// one branch, over its days, the changes of its own menu and of the shared
// menu it serves. For the whole cafe, every change from the start of the
// earliest branch's first day to the end of the latest's last, as Today
// counts them.
func (s *Reports) priceChanges(w http.ResponseWriter, r *http.Request) error {
	_, _, spans, err := s.spans(r)
	if err != nil {
		return err
	}
	out := PriceChangeList{Changes: []PriceChange{}}
	if len(spans) == 0 {
		return httpx.JSON(w, http.StatusOK, out)
	}
	p := reportsdb.PriceChangeListParams{Since: spans[0].from, Until: spans[0].to}
	for _, sp := range spans[1:] {
		if sp.from.Before(p.Since) {
			p.Since = sp.from
		}
		if sp.to.After(p.Until) {
			p.Until = sp.to
		}
	}
	if r.URL.Query().Get("branch_id") != "" {
		p.BranchID = &spans[0].branch.ID
	}
	rows, err := s.q.PriceChangeList(r.Context(), p)
	if err != nil {
		return err
	}
	for _, row := range rows {
		c := PriceChange{
			AuditID: row.AuditID, At: row.At, BranchID: row.BranchID, ThingType: row.ThingType, ThingID: row.ThingID,
			ItemName: row.ItemName, FromCents: row.FromCents, ToCents: row.ToCents,
			StaffID: row.StaffID, StaffName: row.StaffName,
		}
		// A name is never empty: the item's own price has no part.
		if row.ThingType != "menu_item" {
			c.PartName = &row.PartName
		}
		out.Changes = append(out.Changes, c)
	}
	return httpx.JSON(w, http.StatusOK, out)
}
