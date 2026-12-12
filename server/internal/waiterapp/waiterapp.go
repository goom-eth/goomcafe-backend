// Package waiterapp is the waiter app's screens that read across live
// service, paying and the menu (GOO-165, GOO-166): the waiter's tables, the
// branch's other tables, one table now, the third calls that reached every
// waiter, and the menu. It
// answers in the waiter app's words (the app's contract draft), and only
// reads: what the app changes is served by the features that own it.
//
//	GET /api/v1/my-tables          staff  the waiter's tables in the open shift, and those they help at
//	GET /api/v1/tables             staff  the branch's other tables, to help at one
//	GET /api/v1/tables/{table_id}  staff  a table now
//	GET /api/v1/alerts             staff  the third calls that reached every waiter
//	GET /api/v1/stock-warnings     staff  what runs low in the branch's stock
//	GET /api/v1/menu               staff  the branch's menu, each item with what the stock says
//
// What a table owes is paying's rule: the screens ask it (Money).
package waiterapp

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/waiterapp/waiterappdb"
)

// CodeNoTable refuses a table that is not in the caller's branch, or is
// switched off. The waiter app's codes are its contract's.
const CodeNoTable apierr.Code = "no_table"

func noTable() error {
	return apierr.New(http.StatusNotFound, CodeNoTable, "There is no such table in your branch.")
}

// Money is what the tables' screens need of paying, which owns the bill's
// rules. app gives it paying.
type Money interface {
	// Owed is what a visit owes now, read in tx.
	Owed(ctx context.Context, tx db.Tx, visit uuid.UUID) (Owed, error)
}

// Owed is what a visit owes, as paying works it out.
type Owed struct {
	// Items is what the visit's confirmed items cost, those not cancelled.
	Items int64
	// Billed is the bill: the visit's own, or its pay group's, together.
	Billed int64
	// Paid is the sales part of the payments toward the bill.
	Paid int64
	// Payments are those payments, oldest first.
	Payments []Payment
	// Printed is the visit's printed receipt, if it has one.
	Printed *PrintedReceipt
	// Group is each visit of its pay group, with what it owes on its own
	// bill, when the visit pays together; nil when it pays alone.
	Group []Part
}

// Payment is a payment toward a bill, as paying keeps it.
type Payment struct {
	ID                           uuid.UUID
	Kind                         string // bank_checked, cash or not_checked
	Amount, Sales, Rounding, Tip int64
	Bank, IntoBank, Reference    *string
	TakenBy                      uuid.UUID
	TakenAt                      time.Time
	// Moved is the payment this row moves: a row below 0 takes it off this
	// bill, a row above 0 puts it on.
	Moved *uuid.UUID
}

// PrintedReceipt is the cash register's bill, as paying keeps it.
type PrintedReceipt struct {
	Number     string
	Total      int64
	OrderCents int64
}

// Part is a visit of a pay group, and what it owes on its own bill.
type Part struct {
	TableID uuid.UUID
	Due     int64
}

// Stocks is what the screens ask of the branch's stock, which owns its
// rules (GOO-93). app gives it the stock feature.
type Stocks interface {
	// Levels is what the stock says of each serving, in order, read in tx.
	Levels(ctx context.Context, tx db.Tx, branch uuid.UUID, servings []Serving) ([]Stock, error)
}

// Serving is an item as the stock is asked about it: at a size (nil for
// none), with options.
type Serving struct {
	Item    uuid.UUID
	Size    *uuid.UUID
	Options []uuid.UUID
}

// Screens serves the waiter app's screens.
type Screens struct {
	db     *db.DB
	money  Money
	stocks Stocks
}

// New returns the screens.
func New(database *db.DB, money Money, stocks Stocks) *Screens {
	return &Screens{db: database, money: money, stocks: stocks}
}

// Register adds the routes.
func (s *Screens) Register(api *access.Router) {
	api.Get(access.Staff, "/my-tables", s.myTables)
	api.Get(access.Staff, "/tables", s.otherTables)
	api.Get(access.Staff, "/tables/{table_id}", s.table)
	api.Get(access.Staff, "/alerts", s.alerts)
	api.Get(access.Staff, "/stock-warnings", s.stockWarnings)
	api.Get(access.Staff, "/menu", s.menu)
	api.Get(access.Staff, "/tables/{table_id}/pay-with", s.payWith)
	api.Get(access.Staff, "/tables/{table_id}/move-to", s.moveTo)
}

// branchOf is the caller's branch. The owner has none: these screens are a
// branch's.
func branchOf(ctx context.Context) (actor.Actor, error) {
	a := actor.Must(ctx)
	if a.BranchID == uuid.Nil {
		return a, apierr.Forbidden("These screens are a branch's: the owner has none.")
	}
	return a, nil
}

func (s *Screens) myTables(w http.ResponseWriter, r *http.Request) error {
	return s.list(w, r, func(t TableSummary) bool { return t.Mine })
}

// otherTables lists the tables that are not the caller's, those whose name
// or area holds the query, whatever its capitals.
func (s *Screens) otherTables(w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query().Get("query")
	return s.list(w, r, func(t TableSummary) bool { return !t.Mine && t.matches(query) })
}

func (s *Screens) list(w http.ResponseWriter, r *http.Request, keep func(TableSummary) bool) error {
	ctx := r.Context()
	a, err := branchOf(ctx)
	if err != nil {
		return err
	}
	out := []TableSummary{}
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		f, err := s.read(ctx, tx, a)
		if err != nil {
			return err
		}
		out = out[:0]
		for _, t := range f.tables {
			sum, err := f.summary(ctx, t)
			if err != nil {
				return err
			}
			if keep(sum) {
				out = append(out, sum)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Screens) table(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := branchOf(ctx)
	if err != nil {
		return err
	}
	id, err := access.PathID(r, "table_id")
	if err != nil {
		return noTable()
	}
	var out TableDetail
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		f, err := s.read(ctx, tx, a)
		if err != nil {
			return err
		}
		t, ok := f.byID[id]
		if !ok {
			return noTable()
		}
		out, err = f.detail(ctx, t)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// payWith lists the tables the table may pay together with: the branch's
// others, not in its group, with something confirmed and something left.
func (s *Screens) payWith(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := branchOf(ctx)
	if err != nil {
		return err
	}
	id, err := access.PathID(r, "table_id")
	if err != nil {
		return noTable()
	}
	out := []TableSummary{}
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		f, err := s.read(ctx, tx, a)
		if err != nil {
			return err
		}
		t, ok := f.byID[id]
		if !ok {
			return noTable()
		}
		group := map[uuid.UUID]bool{t.ID: true}
		if t.VisitID != nil {
			o, err := f.owedBy(ctx, *t.VisitID)
			if err != nil {
				return err
			}
			for _, p := range o.Group {
				group[p.TableID] = true
			}
		}
		for _, other := range f.tables {
			if group[other.ID] {
				continue
			}
			sum, err := f.summary(ctx, other)
			if err != nil {
				return err
			}
			if sum.Total > 0 && sum.Due > sum.Paid {
				out = append(out, sum)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// moveTo lists the tables the table's guests may move to: the branch's
// others that are free, with no open visit and no request open (an order
// that waits has its request), by number.
func (s *Screens) moveTo(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := branchOf(ctx)
	if err != nil {
		return err
	}
	id, err := access.PathID(r, "table_id")
	if err != nil {
		return noTable()
	}
	out := []TableSummary{}
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		f, err := s.read(ctx, tx, a)
		if err != nil {
			return err
		}
		if _, ok := f.byID[id]; !ok {
			return noTable()
		}
		for _, t := range f.tables {
			if t.ID == id || t.VisitID != nil || len(f.requests[t.ID]) > 0 {
				continue
			}
			sum, err := f.summary(ctx, t)
			if err != nil {
				return err
			}
			out = append(out, sum)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Screens) alerts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := branchOf(ctx)
	if err != nil {
		return err
	}
	rows, err := waiterappdb.New(s.db.Pool()).Alerts(ctx, a.BranchID)
	if err != nil {
		return err
	}
	out := make([]Alert, len(rows))
	for i, row := range rows {
		out[i] = Alert{TableID: row.TableID, TableName: row.TableName, Since: row.Since, WaiterName: row.WaiterName}
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// stockWarnings is the items of the menu, as GET /menu shows them, whose
// stock is low or out: the fewest left first, then by name. A sold-out item
// is listed too: the stock says what the kitchen has, sold out what the
// waiter decided.
func (s *Screens) stockWarnings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := branchOf(ctx)
	if err != nil {
		return err
	}
	out := []StockWarning{}
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		menu, err := s.menuOf(ctx, tx, a.BranchID)
		for _, c := range menu {
			for _, it := range c.Items {
				if it.Stock.Level != stockOK.Level {
					out = append(out, StockWarning{ItemID: it.ID, Name: it.Name, NameAm: it.NameAm, Stock: it.Stock})
				}
			}
		}
		return err
	})
	if err != nil {
		return err
	}
	// A warning has a count: an item takes something the stock counts.
	slices.SortStableFunc(out, func(a, b StockWarning) int {
		return cmp.Or(cmp.Compare(*a.Stock.Left, *b.Stock.Left), cmp.Compare(a.Name, b.Name))
	})
	return httpx.JSON(w, http.StatusOK, out)
}

// menu is the branch's menu that is switched on, as the waiter adds from it
// by mouth: its categories with items, in the menu's order. An item with
// sizes costs its smallest size's price. Its options are not offered: the
// app has no place for them. A branch with no menu has an empty one.
func (s *Screens) menu(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, err := branchOf(ctx)
	if err != nil {
		return err
	}
	var out []MenuCategory
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		out, err = s.menuOf(ctx, tx, a.BranchID)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// menuOf is the branch's menu, each item with what the stock says of it at
// the size it is priced at, with no option.
func (s *Screens) menuOf(ctx context.Context, tx db.Tx, branch uuid.UUID) ([]MenuCategory, error) {
	out := []MenuCategory{}
	var servings []Serving
	err := func() error {
		q := waiterappdb.New(tx)
		rows, err := q.Menu(ctx, branch)
		if err != nil {
			return err
		}
		ids := make([]uuid.UUID, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		sizes, err := q.MenuSizes(ctx, ids)
		if err != nil {
			return err
		}
		sizesOf := map[uuid.UUID][]MenuSize{}
		for _, sz := range sizes {
			sizesOf[sz.ItemID] = append(sizesOf[sz.ItemID], MenuSize{ID: sz.ID, Name: sz.Name, NameAm: sz.NameAm, Price: sz.PriceCents})
		}
		for _, row := range rows {
			if n := len(out); n == 0 || out[n-1].id != row.CategoryID {
				out = append(out, MenuCategory{id: row.CategoryID, Name: row.CategoryName, NameAm: row.CategoryNameAm, Items: []MenuItem{}})
			}
			item := MenuItem{ID: row.ID, Name: row.Name, NameAm: row.NameAm, Price: row.PriceCents,
				Sizes: sizesOf[row.ID], SoldOut: row.SoldOut}
			if item.Sizes == nil {
				item.Sizes = []MenuSize{}
			}
			serving := Serving{Item: row.ID}
			for i, sz := range item.Sizes {
				if i == 0 || sz.Price < item.Price {
					item.Price = sz.Price
					serving.Size = &item.Sizes[i].ID
				}
			}
			servings = append(servings, serving)
			c := &out[len(out)-1]
			c.Items = append(c.Items, item)
		}
		return nil
	}()
	if err != nil {
		return nil, err
	}
	levels, err := s.stocks.Levels(ctx, tx, branch, servings)
	if err != nil {
		return nil, err
	}
	n := 0
	for i := range out {
		for j := range out[i].Items {
			out[i].Items[j].Stock = levels[n]
			n++
		}
	}
	return out, nil
}
