package liveboard

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/liveboard/liveboarddb"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
)

// The pages' shapes (contract: LiveTable, LiveOrder, LivePayment,
// LiveMoneyRecord, LivePaymentTry, LiveWaiter).

// LiveTable is a table now.
type LiveTable struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Area       string     `json:"area"`
	Need       string     `json:"need"`
	NeedSince  *time.Time `json:"need_since"`
	Calls      int32      `json:"calls"`
	Open       bool       `json:"open"`
	OpenSince  *time.Time `json:"open_since"`
	Total      int64      `json:"total"`
	WaiterName *string    `json:"waiter_name"`
	WaiterID   *uuid.UUID `json:"waiter_id"`
	Group      *uuid.UUID `json:"group"`
	Cleared    *Cleared   `json:"cleared"`
}

// Cleared is the last call a manager cleared at a table today.
type Cleared struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// Order is an order of today.
type Order struct {
	ID   uuid.UUID `json:"id"`
	Code string    `json:"code"`
	// Number is the order's number of its day in the branch ("order 57").
	Number     int32      `json:"number"`
	TableID    uuid.UUID  `json:"table_id"`
	TableName  string     `json:"table_name"`
	PlacedAt   time.Time  `json:"placed_at"`
	Confirmed  bool       `json:"confirmed"`
	WaiterName *string    `json:"waiter_name"`
	AddedBy    *string    `json:"added_by,omitempty"`
	Lines      []Line     `json:"lines"`
	Total      int64      `json:"total"`
	Payment    string     `json:"payment"`
	PaidWith   *string    `json:"paid_with"`
	Paid       int64      `json:"paid"`
	Printed    *Printed   `json:"printed"`
	visit      *uuid.UUID // for working out what it was paid
	removed    bool       // its table was switched off since
}

// Line is one line of an order.
type Line struct {
	Name      string `json:"name"`
	NameAm    string `json:"name_am"`
	Qty       int32  `json:"qty"`
	UnitPrice int64  `json:"unit_price"`
	// The dish of the menu, and its own names without the size: the night
	// report adds the dishes up by them.
	item   uuid.UUID
	dish   string
	dishAm string
}

// Printed is the cafe's printed receipt, when the waiter scanned one: a
// record only.
type Printed struct {
	Number string    `json:"number"`
	Total  int64     `json:"total"`
	ByName string    `json:"by_name"`
	At     time.Time `json:"at"`
}

// Payment is a payment taken today, where it is now.
type Payment struct {
	ID        uuid.UUID   `json:"id"`
	TableID   uuid.UUID   `json:"table_id"`
	TableName string      `json:"table_name"`
	Amount    int64       `json:"amount"`
	Method    string      `json:"method"`
	Bank      *string     `json:"bank"`
	Reference *string     `json:"reference"`
	Payer     *string     `json:"payer"`
	TakenBy   string      `json:"taken_by"`
	At        time.Time   `json:"at"`
	Settled   bool        `json:"settled"`
	OrderIDs  []uuid.UUID `json:"order_ids"`
	// For a report: its parts, and the visits of the bill it was toward.
	sales, rounding, tip int64
	visits               []uuid.UUID
}

// Record is a manager's or the owner's money action of today.
type Record struct {
	ID         uuid.UUID  `json:"id"`
	Kind       string     `json:"kind"`
	TableID    uuid.UUID  `json:"table_id"`
	TableName  string     `json:"table_name"`
	Amount     int64      `json:"amount"`
	OrderCodes []string   `json:"order_codes"`
	By         string     `json:"by"`
	At         time.Time  `json:"at"`
	Reason     string     `json:"reason"`
	PaymentID  *uuid.UUID `json:"payment_id,omitempty"`
	FromTable  *TableRef  `json:"from_table,omitempty"`
	ToTable    *TableRef  `json:"to_table,omitempty"`
}

// TableRef names a table.
type TableRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// Try is one try at paying: a receipt checked, or cash or not checked
// recorded.
type Try struct {
	ID         uuid.UUID  `json:"id"`
	TableID    uuid.UUID  `json:"table_id"`
	TableName  string     `json:"table_name"`
	WaiterName string     `json:"waiter_name"`
	Amount     int64      `json:"amount"`
	Bank       *string    `json:"bank"`
	Reference  *string    `json:"reference"`
	Result     string     `json:"result"`
	PaymentID  *uuid.UUID `json:"payment_id"`
	At         time.Time  `json:"at"`
}

// Waiter is a waiter of the branch, and whether their phone is on the line.
type Waiter struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Online bool      `json:"online"`
	Since  time.Time `json:"since"`
}

// Money is the money of today.
type MoneyToday struct {
	Payments []Payment `json:"payments"`
	Records  []Record  `json:"records"`
	Tries    []Try     `json:"tries"`
}

// The needs of a table, the most pressing first, as the waiter app's.
const (
	needBill  = "bill_please"
	needNew   = "new_order"
	needExtra = "extra_order"
	needCall  = "called"
	needNone  = "none"
)

// reader reads in one transaction, so that every part agrees.
type reader struct {
	b      *Board
	tx     db.Tx
	q      *liveboarddb.Queries
	branch uuid.UUID
	from   time.Time
	to     time.Time
	bills  map[uuid.UUID]Bill
}

func (b *Board) read(ctx context.Context, branch uuid.UUID, fn func(r *reader) error) error {
	from, to := b.today()
	return b.db.InTx(ctx, func(tx db.Tx) error {
		return fn(&reader{b: b, tx: tx, q: liveboarddb.New(tx), branch: branch, from: from, to: to, bills: map[uuid.UUID]Bill{}})
	})
}

func (r *reader) bill(ctx context.Context, visit uuid.UUID) (Bill, error) {
	if b, ok := r.bills[visit]; ok {
		return b, nil
	}
	b, err := r.b.money.Bill(ctx, r.tx, visit)
	if err != nil {
		return Bill{}, err
	}
	r.bills[visit] = b
	return b, nil
}

// tables reads the branch's tables switched on, or only these (with those
// switched off, which the line sends as gone).
func (r *reader) tables(ctx context.Context, only []uuid.UUID) ([]LiveTable, []uuid.UUID, error) {
	rows, err := r.q.Tables(ctx, liveboarddb.TablesParams{BranchID: r.branch, OnlyIds: orEmpty(only)})
	if err != nil {
		return nil, nil, err
	}
	reqs, err := r.q.OpenRequests(ctx, r.branch)
	if err != nil {
		return nil, nil, err
	}
	groups, err := r.q.OpenGroups(ctx, r.branch)
	if err != nil {
		return nil, nil, err
	}
	cleared, err := r.q.Cleared(ctx, liveboarddb.ClearedParams{BranchID: r.branch, Since: r.from})
	if err != nil {
		return nil, nil, err
	}
	byTable := map[uuid.UUID][]liveboarddb.OpenRequestsRow{}
	for _, q := range reqs {
		byTable[q.TableID] = append(byTable[q.TableID], q)
	}
	group := map[uuid.UUID]uuid.UUID{}
	for _, g := range groups {
		group[g.VisitID] = g.PayGroupID
	}
	clearedAt := map[uuid.UUID]Cleared{}
	for _, c := range cleared {
		clearedAt[c.TableID] = Cleared{By: c.StaffName, At: c.At}
	}

	out := []LiveTable{}
	var gone []uuid.UUID
	rank := map[string]int{needBill: 0, needNew: 1, needExtra: 1, needCall: 2, needNone: 3}
	for _, t := range rows {
		if !t.Active {
			gone = append(gone, t.ID)
			continue
		}
		lt := LiveTable{
			ID: t.ID, Name: t.Name, Area: t.Area, Need: needNone, Open: t.VisitID != nil,
			OpenSince: t.VisitOpenedAt, WaiterName: t.WaiterName, WaiterID: t.WaiterID,
		}
		for _, q := range byTable[t.ID] {
			need := map[string]string{"bill": needBill, "order": needNew, "call": needCall}[q.Kind]
			if need == needNew && lt.Open {
				need = needExtra
			}
			if rank[need] < rank[lt.Need] {
				since := q.OpenedAt
				lt.Need, lt.NeedSince = need, &since
			}
			calls := q.Taps
			if q.State == "alert" && calls < 3 {
				calls = 3
			}
			lt.Calls = max(lt.Calls, calls)
		}
		if c, ok := clearedAt[t.ID]; ok {
			lt.Cleared = &c
		}
		if t.VisitID != nil {
			bill, err := r.bill(ctx, *t.VisitID)
			if err != nil {
				return nil, nil, err
			}
			lt.Total = bill.Due
			if g, ok := group[*t.VisitID]; ok {
				lt.Group = &g
			}
		}
		out = append(out, lt)
	}
	return out, gone, nil
}

// orders reads the orders of today, or of these visits, or these orders,
// with what each was paid.
func (r *reader) orders(ctx context.Context, today bool, visits, ids []uuid.UUID) ([]Order, error) {
	from, to := r.from, r.to
	if !today {
		from, to = time.Time{}, time.Time{}
	}
	rows, err := r.q.DayOrders(ctx, liveboarddb.DayOrdersParams{
		BranchID: r.branch, FromAt: from, ToAt: to, Visits: orEmpty(visits), Ids: orEmpty(ids),
	})
	if err != nil {
		return nil, err
	}
	orderIDs := make([]uuid.UUID, len(rows))
	var visitIDs []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for i, o := range rows {
		orderIDs[i] = o.ID
		if o.VisitID != nil && !seen[*o.VisitID] {
			seen[*o.VisitID] = true
			visitIDs = append(visitIDs, *o.VisitID)
		}
	}
	lines, err := r.q.OrderLines(ctx, orderIDs)
	if err != nil {
		return nil, err
	}
	printed, err := r.q.Printed(ctx, orEmpty(visitIDs))
	if err != nil {
		return nil, err
	}
	linesOf := map[uuid.UUID][]liveboarddb.OrderLinesRow{}
	for _, l := range lines {
		linesOf[l.OrderID] = append(linesOf[l.OrderID], l)
	}
	printedOf := map[uuid.UUID]*Printed{}
	for _, p := range printed {
		printedOf[p.VisitID] = &Printed{Number: p.Number, Total: p.TotalCents, ByName: p.SavedByName, At: p.SavedAt}
	}

	out := make([]Order, 0, len(rows))
	for _, o := range rows {
		order := Order{
			ID: o.ID, Code: o.Code, Number: o.DayNumber, TableID: o.TableID, TableName: o.TableName, PlacedAt: o.SentAt,
			Confirmed: o.State == "confirmed", WaiterName: o.HandledByName, Lines: []Line{}, Payment: "unpaid",
			visit: o.VisitID, removed: !o.TableActive,
		}
		if order.WaiterName == nil && o.Source == "waiter" {
			order.WaiterName = o.SentByName
		}
		if o.Source == "waiter" && o.SentByRole != nil && *o.SentByRole != "waiter" {
			order.AddedBy = o.SentByName
		}
		for _, l := range linesOf[o.ID] {
			name, nameAm := l.Name, l.NameAm
			if l.SizeName != "" {
				name += " (" + l.SizeName + ")"
				if nameAm != "" {
					nameAm += " (" + firstOf(l.SizeNameAm, l.SizeName) + ")"
				}
			}
			order.Lines = append(order.Lines, Line{
				Name: name, NameAm: nameAm, Qty: l.Quantity, UnitPrice: l.UnitPriceCents,
				item: l.ItemID, dish: l.Name, dishAm: l.NameAm,
			})
			order.Total += int64(l.Quantity) * l.UnitPriceCents
		}
		if o.VisitID != nil {
			order.Printed = printedOf[*o.VisitID]
		}
		out = append(out, order)
	}
	// What each visit's payments paid of its confirmed orders.
	state := map[uuid.UUID]string{}
	for _, o := range rows {
		if o.VisitID != nil {
			state[*o.VisitID] = o.VisitState
		}
	}
	// The visits' bills, read together: a list of weeks holds thousands.
	var unread []uuid.UUID
	for _, v := range visitIDs {
		if _, ok := r.bills[v]; !ok {
			unread = append(unread, v)
		}
	}
	if len(unread) > 1 {
		bills, err := r.b.money.Bills(ctx, r.tx, unread)
		if err != nil {
			return nil, err
		}
		maps.Copy(r.bills, bills)
	}
	ordersOf := map[uuid.UUID][]int{}
	for i := range out {
		if out[i].visit != nil && out[i].Confirmed {
			ordersOf[*out[i].visit] = append(ordersOf[*out[i].visit], i)
		}
	}
	for _, v := range visitIDs {
		if err := r.allocate(ctx, v, state[v], out, ordersOf[v]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// allocate works out what the visit's payments paid of its confirmed orders
// in list: its discounts off the newest first, then the payments against
// the oldest first. Each order paid in full says how (by the payment that
// paid its last santim); one left short of a bill closed unpaid is
// left_unpaid.
// mine are the indexes in list of the visit's confirmed orders, oldest
// first.
func (r *reader) allocate(ctx context.Context, visit uuid.UUID, state string, list []Order, mine []int) error {
	if len(mine) == 0 {
		return nil
	}
	bill, err := r.bill(ctx, visit)
	if err != nil {
		return err
	}
	off := bill.Discount
	for k := len(mine) - 1; k >= 0 && off > 0; k-- {
		o := &list[mine[k]]
		take := min(off, o.Total)
		o.Total -= take
		off -= take
	}
	pool := max(0, bill.Items-bill.Discount-bill.Due)
	if state == "settled" {
		pool = bill.Items - bill.Discount
	}

	// The payments that paid, in the order taken: each row of a move is
	// left out with the payment it took off this bill.
	off2 := map[uuid.UUID]bool{}
	for _, p := range bill.Payments {
		if p.Moved != nil && p.Amount < 0 {
			off2[*p.Moved] = true
		}
	}
	var paying []Paid
	for _, p := range bill.Payments {
		if p.Amount > 0 && !off2[p.ID] && p.Sales > 0 {
			paying = append(paying, p)
		}
	}
	next, left := 0, int64(0)
	if len(paying) > 0 {
		left = paying[0].Sales
	}
	for _, i := range mine {
		o := &list[i]
		o.Paid = min(o.Total, pool)
		pool -= o.Paid
		// The payment that paid this order's last santim.
		need := o.Paid
		var by *Paid
		for need > 0 && next < len(paying) {
			take := min(need, left)
			need, left = need-take, left-take
			by = &paying[next]
			if left == 0 {
				next++
				if next < len(paying) {
					left = paying[next].Sales
				}
			}
		}
		if by == nil && next < len(paying) {
			by = &paying[next]
		}
		switch {
		case o.Paid >= o.Total && (o.Total > 0 || state == "settled"):
			o.Payment, o.PaidWith = method(by)
		case state == "closed_unpaid":
			o.Payment = "left_unpaid"
		default:
			o.Payment = "unpaid"
		}
	}
	return nil
}

// method is how a payment paid, in the pages' words, and its bank.
func method(p *Paid) (string, *string) {
	if p == nil {
		return "cash", nil
	}
	switch p.Kind {
	case "bank_checked":
		return "verified", p.Bank
	case "not_checked":
		return "not_checked", p.Bank
	}
	return "cash", nil
}

// money reads the payments, money actions and tries of today, or only those
// of these visits.
func (r *reader) money(ctx context.Context, visits []uuid.UUID, records bool) (MoneyToday, error) {
	out := MoneyToday{Payments: []Payment{}, Records: []Record{}, Tries: []Try{}}
	from, to := r.from, r.to
	if visits != nil {
		from, to = time.Time{}, time.Time{}
	}
	pays, err := r.q.DayPayments(ctx, liveboarddb.DayPaymentsParams{BranchID: r.branch, FromAt: from, ToAt: to, Visits: orEmpty(visits)})
	if err != nil {
		return out, err
	}
	tries, err := r.q.DayTries(ctx, liveboarddb.DayTriesParams{BranchID: r.branch, FromAt: from, ToAt: to, Visits: orEmpty(visits)})
	if err != nil {
		return out, err
	}
	var recs []liveboarddb.DayRecordsRow
	if records {
		if recs, err = r.q.DayRecords(ctx, liveboarddb.DayRecordsParams{BranchID: r.branch, FromAt: r.from, ToAt: r.to}); err != nil {
			return out, err
		}
	}

	// The groups the payments and tries were toward, and their visits.
	var groups, needed []uuid.UUID
	for _, p := range pays {
		if p.PayGroupID != nil {
			groups = append(groups, *p.PayGroupID)
		}
		if p.VisitID != nil {
			needed = append(needed, *p.VisitID)
		}
	}
	for _, t := range tries {
		if t.PayGroupID != nil {
			groups = append(groups, *t.PayGroupID)
		}
		if t.VisitID != nil {
			needed = append(needed, *t.VisitID)
		}
	}
	members, err := r.q.VisitsOfGroups(ctx, orEmpty(groups))
	if err != nil {
		return out, err
	}
	groupVisits := map[uuid.UUID][]uuid.UUID{}
	for _, m := range members {
		groupVisits[m.PayGroupID] = append(groupVisits[m.PayGroupID], m.VisitID)
		needed = append(needed, m.VisitID)
	}
	recDetails := make([]recordDetails, len(recs))
	for i, rec := range recs {
		_ = json.Unmarshal(rec.Details, &recDetails[i])
		if rec.Action == "visit.closed_unpaid" && rec.ThingID != nil {
			needed = append(needed, *rec.ThingID)
		}
		for _, v := range []*uuid.UUID{recDetails[i].From, recDetails[i].To} {
			if v != nil {
				needed = append(needed, *v)
			}
		}
	}
	tables, err := r.q.VisitTables(ctx, orEmpty(needed))
	if err != nil {
		return out, err
	}
	tableOf := map[uuid.UUID]TableRef{}
	for _, t := range tables {
		tableOf[t.ID] = TableRef{ID: t.TableID, Name: t.TableName}
	}
	firstTable := func(visit, group *uuid.UUID) TableRef {
		if visit != nil {
			return tableOf[*visit]
		}
		if group != nil && len(groupVisits[*group]) > 0 {
			return tableOf[groupVisits[*group][0]]
		}
		return TableRef{}
	}
	codes, err := r.q.OrderCodes(ctx, orEmpty(needed))
	if err != nil {
		return out, err
	}
	codesOf := map[uuid.UUID][]string{}
	for _, c := range codes {
		if c.VisitID != nil {
			codesOf[*c.VisitID] = append(codesOf[*c.VisitID], c.Code)
		}
	}
	// The orders a settled bill paid: its visits' confirmed orders.
	settledOrders := map[uuid.UUID][]uuid.UUID{}
	var settledVisits []uuid.UUID
	for _, p := range pays {
		if p.BillState == "settled" {
			settledVisits = append(settledVisits, billVisits(p.VisitID, p.PayGroupID, groupVisits)...)
		}
	}
	if len(settledVisits) > 0 {
		orders, err := r.q.DayOrders(ctx, liveboarddb.DayOrdersParams{BranchID: r.branch, Visits: settledVisits, Ids: []uuid.UUID{}})
		if err != nil {
			return out, err
		}
		for _, o := range orders {
			if o.State == "confirmed" && o.VisitID != nil {
				settledOrders[*o.VisitID] = append(settledOrders[*o.VisitID], o.ID)
			}
		}
	}

	for _, p := range pays {
		t := firstTable(p.VisitID, p.PayGroupID)
		pay := Payment{
			ID: p.ID, TableID: t.ID, TableName: t.Name, Amount: p.AmountCents, Method: "cash",
			Reference: p.Reference, Payer: p.PayerName, TakenBy: p.TakenByName, At: p.TakenAt,
			Settled: p.BillState == "settled", OrderIDs: []uuid.UUID{},
			sales: p.SalesCents, rounding: p.RoundingCents, tip: p.TipCents,
			visits: billVisits(p.VisitID, p.PayGroupID, groupVisits),
		}
		pay.Method, pay.Bank = method(&Paid{Kind: p.Kind, Bank: p.Bank})
		if pay.Settled {
			for _, v := range billVisits(p.VisitID, p.PayGroupID, groupVisits) {
				pay.OrderIDs = append(pay.OrderIDs, settledOrders[v]...)
			}
		}
		out.Payments = append(out.Payments, pay)
		if p.Kind != "bank_checked" {
			out.Tries = append(out.Tries, Try{
				ID: p.ID, TableID: t.ID, TableName: t.Name, WaiterName: p.TakenByName, Amount: p.AmountCents,
				Bank: pay.Bank, Reference: p.Reference, Result: pay.Method, PaymentID: &pay.ID, At: p.TakenAt,
			})
		}
	}
	for _, c := range tries {
		t := firstTable(c.VisitID, c.PayGroupID)
		bank, ref := c.Bank, c.QueryRef
		try := Try{
			ID: c.ID, TableID: t.ID, TableName: t.Name, WaiterName: c.StaffName, Amount: c.AmountCents,
			Bank: &bank, Reference: &ref, Result: result(c.Result, c.IntoBank), PaymentID: c.PaymentID, At: c.At,
		}
		if try.PaymentID == nil && c.VisitID != nil {
			// A refused try: what was to pay, as the bill says now.
			bill, err := r.bill(ctx, *c.VisitID)
			if err != nil {
				return out, err
			}
			try.Amount = bill.Due
		}
		out.Tries = append(out.Tries, try)
	}
	slices.SortStableFunc(out.Tries, func(a, b Try) int { return b.At.Compare(a.At) })

	for i, rec := range recs {
		d := recDetails[i]
		record := Record{ID: rec.ID, By: rec.StaffName, At: rec.At, Reason: d.Reason, OrderCodes: []string{}}
		switch rec.Action {
		case "payment.moved":
			record.Kind, record.Amount, record.PaymentID = "payment_moved", d.Amount, rec.ThingID
			if d.From != nil {
				from := tableOf[*d.From]
				record.FromTable, record.TableID, record.TableName = &from, from.ID, from.Name
				record.OrderCodes = append(record.OrderCodes, codesOf[*d.From]...)
			}
			if d.To != nil {
				to := tableOf[*d.To]
				record.ToTable = &to
				record.OrderCodes = append(record.OrderCodes, codesOf[*d.To]...)
			}
		default:
			record.Kind, record.Amount = "closed_unpaid", d.Due
			if rec.ThingID != nil {
				t := tableOf[*rec.ThingID]
				record.TableID, record.TableName = t.ID, t.Name
				record.OrderCodes = append(record.OrderCodes, codesOf[*rec.ThingID]...)
			}
		}
		out.Records = append(out.Records, record)
	}
	return out, nil
}

// recordDetails is what the audit log keeps of a money action.
type recordDetails struct {
	From   *uuid.UUID `json:"from_visit_id"`
	To     *uuid.UUID `json:"to_visit_id"`
	Amount int64      `json:"amount_cents"`
	Due    int64      `json:"due_cents"`
	Reason string     `json:"reason"`
}

func billVisits(visit, group *uuid.UUID, groups map[uuid.UUID][]uuid.UUID) []uuid.UUID {
	if group != nil {
		return groups[*group]
	}
	if visit != nil {
		return []uuid.UUID{*visit}
	}
	return nil
}

// result is a check's result in the pages' words (the waiter app's
// CheckOutcome).
func result(r string, into *string) string {
	switch r {
	case "old_receipt":
		return "old"
	case "bank_slow", "unreachable", "over_limit":
		return "try_again"
	case "checks_off":
		return "bank_down"
	case "wrong_account":
		if into != nil {
			return "other_bank"
		}
	}
	return r
}

// waiters reads the branch's waiters, or only these.
func (r *reader) waiters(ctx context.Context, only []uuid.UUID) ([]Waiter, error) {
	rows, err := r.q.Waiters(ctx, liveboarddb.WaitersParams{BranchID: r.branch, OnlyIds: orEmpty(only)})
	if err != nil {
		return nil, err
	}
	online := r.b.hub.Online(r.branch)
	out := make([]Waiter, len(rows))
	for i, w := range rows {
		out[i] = Waiter{ID: w.ID, Name: w.Name, Since: w.Since}
		if since, ok := online[w.ID]; ok {
			out[i].Online, out[i].Since = true, since
		}
	}
	return out, nil
}

func orEmpty(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// The routes that read.

func (b *Board) getTables(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	var out []LiveTable
	err = b.read(r.Context(), branch, func(rd *reader) error {
		out, _, err = rd.tables(r.Context(), nil)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (b *Board) getOrders(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	var out []Order
	err = b.read(r.Context(), branch, func(rd *reader) error {
		out, err = rd.orders(r.Context(), true, nil, nil)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (b *Board) getMoney(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	var out MoneyToday
	err = b.read(r.Context(), branch, func(rd *reader) error {
		out, err = rd.money(r.Context(), nil, true)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (b *Board) getWaiters(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	var out []Waiter
	err = b.read(r.Context(), branch, func(rd *reader) error {
		out, err = rd.waiters(r.Context(), nil)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
