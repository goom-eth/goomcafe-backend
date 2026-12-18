package waiterapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/waiterapp/waiterappdb"
)

// The answers, in the waiter app's words: each matches the schema of our
// contract named in its comment, which is the app's of the same meaning.

// TableSummary matches the WaiterTable schema.
type TableSummary struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Area       string     `json:"area"`
	Need       string     `json:"need"`
	NeedSince  *time.Time `json:"need_since"`
	Open       bool       `json:"open"`
	Total      int64      `json:"total"`
	Due        int64      `json:"due"`
	Paid       int64      `json:"paid"`
	WaiterName *string    `json:"waiter_name"`
	Mine       bool       `json:"mine"`
	Helping    bool       `json:"helping"`
	Together   []string   `json:"together"`
}

// TableDetail matches the WaiterTableDetail schema.
type TableDetail struct {
	Summary  TableSummary  `json:"summary"`
	Orders   []TableOrder  `json:"orders"`
	Calls    int32         `json:"calls"`
	Payments []PaymentLine `json:"payments"`
	Printed  *PrintedLine  `json:"printed"`
	Parts    []BillPart    `json:"parts"`
}

// TableOrder matches the WaiterOrder schema.
type TableOrder struct {
	ID uuid.UUID `json:"id"`
	// Number is the order's number of its day in the branch ("order 57").
	Number int32       `json:"number"`
	At     time.Time   `json:"at"`
	First  bool        `json:"first"`
	Lines  []OrderLine `json:"lines"`
}

// OrderLine matches the WaiterOrderLine schema.
type OrderLine struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	NameAm    string    `json:"name_am"`
	Size      *string   `json:"size"`
	Qty       int32     `json:"qty"`
	UnitPrice int64     `json:"unit_price"`
	State     string    `json:"state"`
	ByMouth   bool      `json:"by_mouth"`
	Stock     Stock     `json:"stock"`
}

// Stock matches the WaiterStock schema: what the branch's stock says of an
// item (GOO-93). Left is nil when its recipe takes nothing counted.
type Stock struct {
	Level string `json:"level"`
	Left  *int64 `json:"left"`
}

// stockOK is the level of an item the stock does not warn about.
var stockOK = Stock{Level: "ok"}

// StockWarning matches the WaiterStockWarning schema.
type StockWarning struct {
	ItemID uuid.UUID `json:"item_id"`
	Name   string    `json:"name"`
	NameAm string    `json:"name_am"`
	Stock  Stock     `json:"stock"`
}

// MenuCategory matches the WaiterMenuCategory schema.
type MenuCategory struct {
	id     uuid.UUID
	Name   string     `json:"name"`
	NameAm string     `json:"name_am"`
	Items  []MenuItem `json:"items"`
}

// MenuItem matches the WaiterMenuItem schema.
type MenuItem struct {
	ID      uuid.UUID  `json:"id"`
	Name    string     `json:"name"`
	NameAm  string     `json:"name_am"`
	Price   int64      `json:"price"`
	Sizes   []MenuSize `json:"sizes"`
	SoldOut bool       `json:"sold_out"`
	Stock   Stock      `json:"stock"`
}

// MenuSize matches the WaiterMenuSize schema.
type MenuSize struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	NameAm string    `json:"name_am"`
	Price  int64     `json:"price"`
}

// PaymentLine matches the WaiterPayment schema.
type PaymentLine struct {
	ID        uuid.UUID `json:"id"`
	Method    string    `json:"method"`
	Amount    int64     `json:"amount"`
	Applied   int64     `json:"applied"`
	Tip       int64     `json:"tip"`
	Rounding  int64     `json:"rounding"`
	At        time.Time `json:"at"`
	By        string    `json:"by"`
	Bank      *string   `json:"bank"`
	IntoBank  *string   `json:"into_bank"`
	Reference *string   `json:"reference"`
}

// PrintedLine matches the WaiterPrintedReceipt schema.
type PrintedLine struct {
	Number         string `json:"number"`
	Total          int64  `json:"total"`
	OrderTotalThen int64  `json:"order_total_then"`
}

// BillPart matches the WaiterBillPart schema.
type BillPart struct {
	TableID   uuid.UUID `json:"table_id"`
	TableName string    `json:"table_name"`
	Due       int64     `json:"due"`
}

// Alert matches the WaiterAlert schema.
type Alert struct {
	TableID    uuid.UUID `json:"table_id"`
	TableName  string    `json:"table_name"`
	Since      time.Time `json:"since"`
	WaiterName *string   `json:"waiter_name"`
}

// The needs of a table, the most pressing first: the app sorts by them.
const (
	needBill  = "bill_please"
	needNew   = "new_order"
	needExtra = "extra_order"
	needCall  = "called"
	needNone  = "none"
)

// floor is the branch's tables now, as one screen reads them in one
// snapshot.
type floor struct {
	q        *waiterappdb.Queries
	tx       db.Tx
	money    Money
	stocks   Stocks
	branch   uuid.UUID
	me       uuid.UUID
	tables   []waiterappdb.TablesRow
	byID     map[uuid.UUID]waiterappdb.TablesRow
	requests map[uuid.UUID][]waiterappdb.OpenRequestsRow
	owed     map[uuid.UUID]Owed // by visit, as it is read
}

func (s *Screens) read(ctx context.Context, tx db.Tx, a actor.Actor) (*floor, error) {
	q := waiterappdb.New(tx)
	tables, err := q.Tables(ctx, waiterappdb.TablesParams{StaffID: a.StaffID, BranchID: a.BranchID})
	if err != nil {
		return nil, err
	}
	reqs, err := q.OpenRequests(ctx, a.BranchID)
	if err != nil {
		return nil, err
	}
	f := &floor{
		q: q, tx: tx, money: s.money, stocks: s.stocks, branch: a.BranchID, me: a.StaffID, tables: tables,
		byID: map[uuid.UUID]waiterappdb.TablesRow{}, requests: map[uuid.UUID][]waiterappdb.OpenRequestsRow{},
		owed: map[uuid.UUID]Owed{},
	}
	for _, t := range tables {
		f.byID[t.ID] = t
	}
	for _, r := range reqs {
		f.requests[r.TableID] = append(f.requests[r.TableID], r)
	}
	return f, nil
}

func (f *floor) owedBy(ctx context.Context, visit uuid.UUID) (Owed, error) {
	if o, ok := f.owed[visit]; ok {
		return o, nil
	}
	o, err := f.money.Owed(ctx, f.tx, visit)
	if err != nil {
		return Owed{}, err
	}
	f.owed[visit] = o
	return o, nil
}

func (f *floor) name(table uuid.UUID) string { return f.byID[table].Name }

// summary is a table at a glance. Its need is its most pressing open
// request: "bill please", then an order that waits (new before the visit
// opens, extra after), then a call.
func (f *floor) summary(ctx context.Context, t waiterappdb.TablesRow) (TableSummary, error) {
	mine := t.WaiterID != nil && *t.WaiterID == f.me
	out := TableSummary{
		ID: t.ID, Name: t.Name, Area: t.Area, Need: needNone, Open: t.VisitID != nil,
		WaiterName: t.WaiterName, Mine: mine || t.Helping, Helping: t.Helping && !mine, Together: []string{},
	}
	rank := map[string]int{needBill: 0, needNew: 1, needExtra: 1, needCall: 2, needNone: 3}
	for _, r := range f.requests[t.ID] {
		need := map[string]string{"bill": needBill, "order": needNew, "call": needCall}[r.Kind]
		if need == needNew && out.Open {
			need = needExtra
		}
		if rank[need] < rank[out.Need] {
			since := r.OpenedAt
			out.Need, out.NeedSince = need, &since
		}
	}
	if t.VisitID == nil {
		return out, nil
	}
	o, err := f.owedBy(ctx, *t.VisitID)
	if err != nil {
		return TableSummary{}, err
	}
	out.Total, out.Due, out.Paid = o.Items, o.Billed, o.Paid
	for _, p := range o.Group {
		if p.TableID != t.ID {
			out.Together = append(out.Together, f.name(p.TableID))
		}
	}
	return out, nil
}

func (t TableSummary) matches(query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	return strings.Contains(strings.ToLower(t.Name), query) || strings.Contains(strings.ToLower(t.Area), query)
}

// detail is everything about a table, for its screen.
func (f *floor) detail(ctx context.Context, t waiterappdb.TablesRow) (TableDetail, error) {
	sum, err := f.summary(ctx, t)
	if err != nil {
		return TableDetail{}, err
	}
	out := TableDetail{Summary: sum, Payments: []PaymentLine{}, Parts: []BillPart{}}
	for _, r := range f.requests[t.ID] {
		if r.Kind == "call" {
			out.Calls = r.Taps
		}
	}
	if out.Orders, err = f.orders(ctx, t); err != nil {
		return TableDetail{}, err
	}
	if t.VisitID == nil {
		return out, nil
	}
	o, err := f.owedBy(ctx, *t.VisitID)
	if err != nil {
		return TableDetail{}, err
	}
	if out.Payments, err = f.payments(ctx, o.Payments); err != nil {
		return TableDetail{}, err
	}
	if o.Printed != nil {
		out.Printed = &PrintedLine{Number: o.Printed.Number, Total: o.Printed.Total, OrderTotalThen: o.Printed.OrderCents}
	}
	if len(o.Group) > 1 {
		for _, p := range o.Group {
			out.Parts = append(out.Parts, BillPart{TableID: p.TableID, TableName: f.name(p.TableID), Due: p.Due})
		}
	}
	return out, nil
}

// orders are the table's orders that wait, and those of its open visit.
// The first is the one whose confirming opened the visit, or, before it
// opens, any that waits.
func (f *floor) orders(ctx context.Context, t waiterappdb.TablesRow) ([]TableOrder, error) {
	rows, err := f.q.TableOrders(ctx, waiterappdb.TableOrdersParams{TableID: t.ID, VisitID: t.VisitID})
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	var opened *time.Time
	for i, o := range rows {
		ids[i] = o.ID
		if o.State == "confirmed" && (opened == nil || o.HandledAt.Before(*opened)) {
			opened = o.HandledAt
		}
	}
	lines, err := f.q.OrderLines(ctx, ids)
	if err != nil {
		return nil, err
	}
	// What the stock says of each line: its own size and options.
	servings := make([]Serving, len(lines))
	for i, l := range lines {
		var chosen []struct {
			OptionID uuid.UUID `json:"option_id"`
		}
		if err := json.Unmarshal(l.Options, &chosen); err != nil {
			return nil, fmt.Errorf("waiterapp: the options of line %s: %w", l.ID, err)
		}
		servings[i] = Serving{Item: l.ItemID, Size: l.SizeID}
		for _, o := range chosen {
			servings[i].Options = append(servings[i].Options, o.OptionID)
		}
	}
	levels, err := f.stocks.Levels(ctx, f.tx, f.branch, servings)
	if err != nil {
		return nil, err
	}
	byOrder := map[uuid.UUID][]OrderLine{}
	for i, l := range lines {
		ol := line(l)
		ol.Stock = levels[i]
		byOrder[l.OrderID] = append(byOrder[l.OrderID], ol)
	}
	// An order with no line left on it is not shown: the waiter took every
	// line off.
	out := make([]TableOrder, 0, len(rows))
	for _, o := range rows {
		first := (o.State == "waiting" && t.VisitID == nil) ||
			(o.State == "confirmed" && opened != nil && o.HandledAt.Equal(*opened))
		ls := byOrder[o.ID]
		if len(ls) == 0 {
			continue
		}
		for j := range ls {
			ls[j].ByMouth = o.Source == "waiter"
		}
		out = append(out, TableOrder{ID: o.ID, Number: o.DayNumber, At: o.SentAt, First: first, Lines: ls})
	}
	return out, nil
}

// NotAvailable is the reason a confirmed line is cancelled with when the
// waiter app sets it to 0: the kitchen does not have it (package service).
const NotAvailable = "Not available"

// lineState is what the app calls a line (contract 0.20.0). Refused as sold
// out, or cancelled from the app as "Not available", is sold_out: the
// kitchen does not have it. Refused for another reason, or cancelled by a
// manager, is cancelled. Both are off the bill.
func lineState(state string, refusedReason, cancelReason *string) string {
	switch state {
	case "refused":
		if refusedReason != nil && *refusedReason == "sold_out" {
			return "sold_out"
		}
		return "cancelled"
	case "cancelled":
		if cancelReason != nil && *cancelReason == NotAvailable {
			return "sold_out"
		}
		return "cancelled"
	}
	return state
}

// line is an order's line. Its options follow its name: the app has no
// place for them.
func line(l waiterappdb.OrderLinesRow) OrderLine {
	var options []struct {
		Name   string  `json:"name"`
		NameAm *string `json:"name_am"`
	}
	_ = json.Unmarshal(l.Options, &options)
	name, nameAm := l.Name, ""
	if l.NameAm != nil {
		nameAm = *l.NameAm
	}
	if len(options) > 0 {
		en, am := make([]string, len(options)), make([]string, len(options))
		for i, o := range options {
			en[i], am[i] = o.Name, o.Name
			if o.NameAm != nil {
				am[i] = *o.NameAm
			}
		}
		name += " (" + strings.Join(en, ", ") + ")"
		if nameAm != "" {
			nameAm += " (" + strings.Join(am, ", ") + ")"
		}
	}
	state := lineState(l.State, l.RefusedReason, l.CancelReason)
	return OrderLine{
		ID: l.ID, Name: name, NameAm: nameAm, Size: l.SizeName, Qty: l.Quantity, UnitPrice: l.UnitPriceCents,
		State: state, Stock: stockOK,
	}
}

// payments are the bill's payments, oldest first. A payment moved off this
// bill is left out, with the row that moved it.
func (f *floor) payments(ctx context.Context, list []Payment) ([]PaymentLine, error) {
	gone := map[uuid.UUID]bool{}
	var takers []uuid.UUID
	for _, p := range list {
		if p.Amount < 0 && p.Moved != nil {
			gone[*p.Moved] = true
		}
		takers = append(takers, p.TakenBy)
	}
	names, err := f.q.StaffNames(ctx, takers)
	if err != nil {
		return nil, err
	}
	by := map[uuid.UUID]string{}
	for _, n := range names {
		by[n.ID] = n.Name
	}
	method := map[string]string{"bank_checked": "checked", "cash": "cash", "not_checked": "not_checked"}
	out := []PaymentLine{}
	for _, p := range list {
		if p.Amount < 0 || gone[p.ID] {
			continue
		}
		out = append(out, PaymentLine{
			ID: p.ID, Method: method[p.Kind], Amount: p.Amount, Applied: p.Sales, Tip: p.Tip, Rounding: p.Rounding,
			At: p.TakenAt, By: by[p.TakenBy], Bank: p.Bank, IntoBank: p.IntoBank, Reference: p.Reference,
		})
	}
	return out, nil
}
