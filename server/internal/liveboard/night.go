package liveboard

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/liveboard/liveboarddb"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// The staff pages' night reports (docs/WEB-LIVE-REPORTS.md, stage C): one
// report a branch a day, today's included while it goes on, read from what
// was recorded and nothing else.

// Calendar gives a branch's days. app gives it package reports, which
// keeps the night reports and so where each day began and ended.
type Calendar interface {
	Days(ctx context.Context, branch uuid.UUID, first, last time.Time) ([]Day, error)
}

// NightStocks gives the stock part of a branch's night report for the day
// [from, until): app gives it package stock, whose answer is the
// ManageNightStock schema.
type NightStocks interface {
	NightStock(ctx context.Context, tx db.Tx, branch uuid.UUID, from, until time.Time) (any, error)
}

// Day is a branch's day: its date, at midnight UTC, and its time, from the
// closing time before to its own.
type Day struct {
	Date       time.Time
	Start, End time.Time
}

// NightReport is a branch's report of a day.
type NightReport struct {
	BranchID uuid.UUID `json:"branch_id"`
	Date     string    `json:"date"`
	// ClosedAt is when the day ended; null while it goes on.
	ClosedAt *time.Time `json:"closed_at"`
	// Due is what the day's payments paid of the bills, Rounding what they
	// paid over, tips apart.
	Due        int64          `json:"due"`
	Rounding   int64          `json:"rounding"`
	Payments   []NightPayment `json:"payments"`
	LeftUnpaid []NightUnpaid  `json:"left_unpaid"`
	ThirdCalls int32          `json:"third_calls"`
	OpenTables []string       `json:"open_tables"`
	Orders     []NightOrder   `json:"orders"`
	Ratings    []NightRating  `json:"ratings"`
	// Stock is the day's stock problems (ManageNightStock); null with no
	// stock to ask.
	Stock any `json:"stock"`
}

// empty reports whether nothing happened in the day.
func (n NightReport) empty() bool {
	return len(n.Orders) == 0 && len(n.Payments) == 0 && len(n.LeftUnpaid) == 0 && len(n.Ratings) == 0
}

// NightPayment is a payment taken in the day.
type NightPayment struct {
	ID         uuid.UUID `json:"id"`
	At         time.Time `json:"at"`
	TableName  string    `json:"table_name"`
	WaiterName string    `json:"waiter_name"`
	// Amount is what was due and the rounding: never the tip.
	Amount     int64    `json:"amount"`
	Tip        int64    `json:"tip"`
	Method     string   `json:"method"`
	Bank       *string  `json:"bank"`
	Reference  *string  `json:"reference"`
	Payer      *string  `json:"payer"`
	OrderCodes []string `json:"order_codes"`
}

// NightUnpaid is a table whose guests left without paying.
type NightUnpaid struct {
	TableName  string   `json:"table_name"`
	Amount     int64    `json:"amount"`
	ByName     string   `json:"by_name"`
	Why        *string  `json:"why"`
	OrderCodes []string `json:"order_codes"`
}

// NightOrder is an order sent in the day.
type NightOrder struct {
	Code string `json:"code"`
	// Number is the order's number of its day in the branch ("order 57").
	Number       int32     `json:"number"`
	At           time.Time `json:"at"`
	TableName    string    `json:"table_name"`
	TableRemoved bool      `json:"table_removed"`
	Confirmed    bool      `json:"confirmed"`
	WaiterName   *string   `json:"waiter_name"`
	Items        int32     `json:"items"`
	Total        int64     `json:"total"`
	Payment      string    `json:"payment"`
	PaidWith     *string   `json:"paid_with"`
	Paid         int64     `json:"paid"`
	Printed      *Printed  `json:"printed"`
	// Lines are its dishes, a line for each dish and how many of it, sizes
	// added together, for "Most ordered" (the website's handoff, B1).
	Lines []NightLine `json:"lines"`
}

// NightLine is a dish of an order and how many of it.
type NightLine struct {
	ItemID uuid.UUID `json:"item_id"`
	Name   string    `json:"name"`
	NameAm *string   `json:"name_am"`
	Qty    int32     `json:"qty"`
}

// NightRating is a guest's stars. Guests give stars only, so Comment is
// always null.
type NightRating struct {
	At         time.Time `json:"at"`
	Stars      int32     `json:"stars"`
	TableName  string    `json:"table_name"`
	WaiterName *string   `json:"waiter_name"`
	Comment    *string   `json:"comment"`
}

func (b *Board) nightReports(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	query := r.URL.Query()
	var v valid.Fields
	today, _ := b.today()
	first, last := today, today
	for name, into := range map[string]*time.Time{"from": &first, "to": &last} {
		if raw := query.Get(name); raw != "" {
			d, err := time.ParseInLocation(time.DateOnly, raw, clock.CafeZone)
			if err != nil {
				v.Add(name, "invalid", "Must be a date, YYYY-MM-DD.")
				continue
			}
			*into = d.UTC()
		}
	}
	var only *uuid.UUID
	if raw := query.Get("branch_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			v.Add("branch_id", "invalid", "Must be a branch's ID.")
		}
		only = &id
	}
	if err := v.Err(); err != nil {
		return err
	}
	if last.Before(first) || !last.Before(first.AddDate(0, 0, orderDays)) {
		v.Add("to", "out_of_range", "Must be from the day of from to 91 days after it.")
		return v.Err()
	}
	branches, off, err := b.reached(r, only)
	if err != nil {
		return err
	}
	// The dates as reports keeps them: midnight UTC.
	dateOf := func(t time.Time) time.Time {
		y, m, d := t.In(clock.CafeZone).Date()
		return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	now := b.clock.Now()
	out := []NightReport{}
	for _, branch := range branches {
		days, err := b.days.Days(ctx, branch, dateOf(first), dateOf(last))
		if err != nil {
			return err
		}
		for _, d := range days {
			until := d.End
			if now.Before(until) {
				until = now
			}
			if !until.After(d.Start) {
				continue // a day that has not begun
			}
			var rep NightReport
			err := b.db.InTx(ctx, func(tx db.Tx) error {
				rd := &reader{b: b, tx: tx, q: liveboarddb.New(tx), branch: branch, from: d.Start, to: until, bills: map[uuid.UUID]Bill{}}
				var err error
				if rep, err = rd.night(ctx, d); err != nil || b.stock == nil {
					return err
				}
				rep.Stock, err = b.stock.NightStock(ctx, tx, branch, d.Start, until)
				return err
			})
			if err != nil {
				return err
			}
			// A branch switched off or deleted is in the list for the days it worked.
			if off[branch] && rep.empty() {
				continue
			}
			if !now.Before(d.End) {
				end := d.End
				rep.ClosedAt = &end
			}
			out = append(out, rep)
		}
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// night is the report of the branch's day d, up to the reader's end.
func (r *reader) night(ctx context.Context, d Day) (NightReport, error) {
	rep := NightReport{
		BranchID: r.branch, Date: d.Date.Format(time.DateOnly),
		Payments: []NightPayment{}, LeftUnpaid: []NightUnpaid{}, OpenTables: []string{},
		Orders: []NightOrder{}, Ratings: []NightRating{},
	}

	visits, err := r.q.RangeVisits(ctx, liveboarddb.RangeVisitsParams{BranchID: r.branch, FromAt: r.from, ToAt: r.to})
	if err != nil {
		return rep, err
	}
	orders, err := r.orders(ctx, true, visits, nil)
	if err != nil {
		return rep, err
	}
	for _, o := range orders {
		if o.PlacedAt.Before(r.from) || !o.PlacedAt.Before(r.to) {
			continue
		}
		n := NightOrder{
			Code: o.Code, Number: o.Number, At: o.PlacedAt, TableName: o.TableName, TableRemoved: o.removed, Confirmed: o.Confirmed,
			WaiterName: o.WaiterName, Total: o.Total, Payment: o.Payment, PaidWith: o.PaidWith, Paid: o.Paid, Printed: o.Printed,
		}
		n.Lines = []NightLine{}
		at := map[uuid.UUID]int{}
		for _, l := range o.Lines {
			n.Items += l.Qty
			if i, ok := at[l.item]; ok {
				n.Lines[i].Qty += l.Qty
				continue
			}
			at[l.item] = len(n.Lines)
			line := NightLine{ItemID: l.item, Name: l.dish, Qty: l.Qty}
			if l.dishAm != "" {
				am := l.dishAm
				line.NameAm = &am
			}
			n.Lines = append(n.Lines, line)
		}
		rep.Orders = append(rep.Orders, n)
	}

	money, err := r.money(ctx, nil, true)
	if err != nil {
		return rep, err
	}
	var billVisits []uuid.UUID
	for _, p := range money.Payments {
		billVisits = append(billVisits, p.visits...)
	}
	codes, err := r.q.OrderCodes(ctx, orEmpty(billVisits))
	if err != nil {
		return rep, err
	}
	codesOf := map[uuid.UUID][]string{}
	for _, c := range codes {
		if c.VisitID != nil {
			codesOf[*c.VisitID] = append(codesOf[*c.VisitID], c.Code)
		}
	}
	for _, p := range money.Payments {
		np := NightPayment{
			ID: p.ID, At: p.At, TableName: p.TableName, WaiterName: p.TakenBy, Amount: p.sales + p.rounding, Tip: p.tip,
			Method: p.Method, Bank: p.Bank, Reference: p.Reference, Payer: p.Payer, OrderCodes: []string{},
		}
		for _, v := range p.visits {
			np.OrderCodes = append(np.OrderCodes, codesOf[v]...)
		}
		rep.Due += p.sales
		rep.Rounding += p.rounding
		rep.Payments = append(rep.Payments, np)
	}
	for _, rec := range money.Records {
		if rec.Kind != "closed_unpaid" {
			continue
		}
		u := NightUnpaid{TableName: rec.TableName, Amount: rec.Amount, ByName: rec.By, OrderCodes: rec.OrderCodes}
		if rec.Reason != "" {
			why := rec.Reason
			u.Why = &why
		}
		rep.LeftUnpaid = append(rep.LeftUnpaid, u)
	}

	if rep.ThirdCalls, err = r.q.ThirdCalls(ctx, liveboarddb.ThirdCallsParams{BranchID: r.branch, FromAt: r.from, ToAt: r.to}); err != nil {
		return rep, err
	}
	open, err := r.q.OpenAt(ctx, liveboarddb.OpenAtParams{BranchID: r.branch, At: r.to})
	if err != nil {
		return rep, err
	}
	rep.OpenTables = append(rep.OpenTables, open...)
	stars, err := r.q.DayRatings(ctx, liveboarddb.DayRatingsParams{BranchID: r.branch, FromAt: r.from, ToAt: r.to})
	if err != nil {
		return rep, err
	}
	for _, s := range stars {
		rep.Ratings = append(rep.Ratings, NightRating{At: s.RatedAt, Stars: s.Stars, TableName: s.TableName, WaiterName: s.WaiterName})
	}
	return rep, nil
}
