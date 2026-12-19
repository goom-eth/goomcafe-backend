package liveboard

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/liveboard/liveboarddb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// The staff pages' Orders list (docs/WEB-LIVE-REPORTS.md, stage B): the
// orders of some days a page at a time, filtered here, with the sums of
// every order that fits.

// ListedOrder is an order on the Orders page: the Live board's, and whether
// its table was removed since.
type ListedOrder struct {
	Order
	BranchID     uuid.UUID `json:"branch_id"`
	TableRemoved bool      `json:"table_removed"`
}

// OrdersPage is one page of orders, and the money of all that fit.
type OrdersPage struct {
	Items []ListedOrder `json:"items"`
	// Next is what to send as before for the next page; null at the end.
	Next *string `json:"next"`
	// Count is how many fit the filters; All how many the days hold.
	Count int `json:"count"`
	All   int `json:"all"`
	// Total is what the orders that fit cost, Paid what was paid of the
	// paid ones, Owed what the confirmed ones still owe.
	Total int64 `json:"total"`
	Paid  int64 `json:"paid"`
	Owed  int64 `json:"owed"`
	// Choices are what the filters offer: the waiters, the ways of paying
	// and the tables of every order of the days, whatever the filters (the
	// website's handoff, B3).
	Choices OrderChoices `json:"choices"`
}

// OrderChoices are the filters' choices of a list of orders.
type OrderChoices struct {
	// Waiters are the waiters' names, as the waiter filter takes them.
	Waiters []string `json:"waiters"`
	// PaidWith are the banks the orders were paid with, as paid_with says.
	PaidWith []string `json:"paid_with"`
	// Tables are the tables, by their ID, as the table filter takes them.
	Tables []ChoiceTable `json:"tables"`
}

// ChoiceTable is a table the table filter offers.
type ChoiceTable struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Removed bool      `json:"removed"`
}

const (
	pageSize  = 60
	pageMost  = 200
	orderDays = 92
)

// paidStates are the payments that paid an order in full.
var paidStates = []string{"verified", "cash", "not_checked"}

func (b *Board) listOrders(w http.ResponseWriter, r *http.Request) error {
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
	limit := pageSize
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > pageMost {
			v.Add("limit", "out_of_range", "Must be from 1 to 200.")
		}
		limit = n
	}
	var cursor *ListedOrder
	if raw := query.Get("before"); raw != "" {
		at, id, ok := strings.Cut(raw, "_")
		t, err1 := time.Parse(time.RFC3339Nano, at)
		u, err2 := uuid.Parse(id)
		if !ok || err1 != nil || err2 != nil {
			v.Add("before", "invalid", "Must be the next of the page before.")
		}
		cursor = &ListedOrder{Order: Order{ID: u, PlacedAt: t}}
	}
	paid := query.Get("paid")
	if paid != "" && !knownPaid(paid) {
		v.Add("paid", "invalid", "Must be a payment the Orders page filters by.")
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

	branches, _, err := b.reached(r, only)
	if err != nil {
		return err
	}
	from, _ := clock.Day(first, 0)
	_, to := clock.Day(last, 0)
	var all []ListedOrder
	for _, branch := range branches {
		err := b.db.InTx(ctx, func(tx db.Tx) error {
			rd := &reader{b: b, tx: tx, q: liveboarddb.New(tx), branch: branch, from: from, to: to, bills: map[uuid.UUID]Bill{}}
			// The visits' orders out of the days count for what each was
			// paid, then are left out.
			visits, err := rd.q.RangeVisits(ctx, liveboarddb.RangeVisitsParams{BranchID: branch, FromAt: from, ToAt: to})
			if err != nil {
				return err
			}
			list, err := rd.orders(ctx, true, visits, nil)
			if err != nil {
				return err
			}
			for _, o := range list {
				if !o.PlacedAt.Before(from) && o.PlacedAt.Before(to) {
					all = append(all, ListedOrder{Order: o, BranchID: branch, TableRemoved: o.removed})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	waiter, table := query.Get("waiter"), query.Get("table")
	q := strings.ToUpper(strings.TrimSpace(query.Get("q")))
	var codes []string
	if raw := query.Get("codes"); raw != "" {
		codes = strings.Split(raw, ",")
	}
	out := OrdersPage{Items: []ListedOrder{}, All: len(all), Choices: choicesOf(all)}
	var fits []ListedOrder
	for _, o := range all {
		if paid != "" && !fitsPaid(o.Order, paid) ||
			waiter != "" && (o.WaiterName == nil || *o.WaiterName != waiter) ||
			table != "" && o.TableID.String() != table ||
			q != "" && !fitsSearch(o.Order, q) ||
			codes != nil && !slices.Contains(codes, o.Code) {
			continue
		}
		fits = append(fits, o)
		out.Total += o.Total
		if slices.Contains(paidStates, o.Payment) {
			out.Paid += o.Paid
		}
		if o.Confirmed {
			out.Owed += max(0, o.Total-o.Paid)
		}
	}
	out.Count = len(fits)
	slices.SortFunc(fits, newestFirst)
	if cursor != nil {
		at, _ := slices.BinarySearchFunc(fits, *cursor, newestFirst)
		if at < len(fits) && newestFirst(fits[at], *cursor) == 0 {
			at++
		}
		fits = fits[at:]
	}
	if len(fits) > limit {
		fits = fits[:limit]
		end := fits[limit-1]
		next := end.PlacedAt.UTC().Format(time.RFC3339Nano) + "_" + end.ID.String()
		out.Next = &next
	}
	out.Items = append(out.Items, fits...)
	return httpx.JSON(w, http.StatusOK, out)
}

// newestFirst orders by when they were placed, the newest first.
func newestFirst(a, b ListedOrder) int {
	if c := b.PlacedAt.Compare(a.PlacedAt); c != 0 {
		return c
	}
	return cmp.Compare(b.ID.String(), a.ID.String())
}

// reached is the branches the list covers: the one asked for, if the caller
// reaches it, else every branch the caller reaches. off are those of them
// switched off or deleted: they are there for their history only.
func (b *Board) reached(r *http.Request, only *uuid.UUID) (ids []uuid.UUID, off map[uuid.UUID]bool, err error) {
	ctx := r.Context()
	if only != nil {
		if err := access.RequireBranch(ctx, *only); err != nil {
			return nil, nil, err
		}
		exists, err := liveboarddb.New(b.db).BranchExists(ctx, *only)
		if err != nil {
			return nil, nil, err
		}
		if !exists {
			return nil, nil, apierr.NotFound("There is no such branch.")
		}
		return []uuid.UUID{*only}, nil, nil
	}
	a, _ := actor.From(ctx)
	if !a.IsOwner() {
		return []uuid.UUID{a.BranchID}, nil, nil
	}
	rows, err := liveboarddb.New(b.db).AllBranches(ctx)
	if err != nil {
		return nil, nil, err
	}
	off = map[uuid.UUID]bool{}
	for _, row := range rows {
		ids = append(ids, row.ID)
		if !row.Active {
			off[row.ID] = true
		}
	}
	return ids, off, nil
}

// knownPaid reports whether the Orders page filters by paid: a state, a
// bank (verified by it) or nc-{bank} (not checked, by it).
func knownPaid(paid string) bool {
	switch paid {
	case "confirmed", "short", "paid", "verified", "cash", "not_checked", "unpaid", "left_unpaid":
		return true
	}
	bank := strings.TrimPrefix(paid, "nc-")
	return bank != "" && len(bank) <= 40 && strings.IndexFunc(bank, func(c rune) bool {
		return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-')
	}) < 0
}

// fitsPaid is the website's filter (staff/src/lib/ordersLink.ts).
func fitsPaid(o Order, paid string) bool {
	switch paid {
	case "confirmed":
		return o.Confirmed
	case "short":
		return o.Confirmed && o.Total-o.Paid > 0
	case "paid":
		return slices.Contains(paidStates, o.Payment)
	case "verified", "cash", "not_checked", "unpaid", "left_unpaid":
		return o.Payment == paid
	}
	if bank, ok := strings.CutPrefix(paid, "nc-"); ok {
		return o.Payment == "not_checked" && o.PaidWith != nil && *o.PaidWith == bank
	}
	return o.Payment == "verified" && o.PaidWith != nil && *o.PaidWith == paid
}

// choicesOf is what the filters offer for the orders: each waiter, bank and
// table once, sorted by name.
func choicesOf(orders []ListedOrder) OrderChoices {
	out := OrderChoices{Waiters: []string{}, PaidWith: []string{}, Tables: []ChoiceTable{}}
	seen := map[string]bool{}
	tables := map[uuid.UUID]bool{}
	for _, o := range orders {
		if o.WaiterName != nil && !seen["w "+*o.WaiterName] {
			seen["w "+*o.WaiterName] = true
			out.Waiters = append(out.Waiters, *o.WaiterName)
		}
		if o.PaidWith != nil && !seen["p "+*o.PaidWith] {
			seen["p "+*o.PaidWith] = true
			out.PaidWith = append(out.PaidWith, *o.PaidWith)
		}
		if !tables[o.TableID] {
			tables[o.TableID] = true
			out.Tables = append(out.Tables, ChoiceTable{ID: o.TableID, Name: o.TableName, Removed: o.TableRemoved})
		}
	}
	slices.Sort(out.Waiters)
	slices.Sort(out.PaidWith)
	slices.SortFunc(out.Tables, func(a, b ChoiceTable) int { return byTableName(a.Name, b.Name) })
	return out
}

// byTableName puts table names in the pages' order: numbers by their value
// (1, 2, … 10), then other names.
func byTableName(a, b string) int {
	na, errA := strconv.Atoi(a)
	nb, errB := strconv.Atoi(b)
	switch {
	case errA == nil && errB == nil:
		return na - nb
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	return strings.Compare(a, b)
}

// fitsSearch says whether the order fits what was typed in the search box:
// digits are its number of the day ("57" finds order 57, and "#57" too), any
// other text a part of its code.
func fitsSearch(o Order, q string) bool {
	if n, err := strconv.Atoi(strings.TrimPrefix(q, "#")); err == nil {
		return int(o.Number) == n
	}
	return strings.Contains(o.Code, q)
}
