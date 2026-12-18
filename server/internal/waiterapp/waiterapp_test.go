package waiterapp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/waiterapp"
)

var now = time.Date(2026, 12, 10, 19, 0, 0, 0, time.UTC)

// money is paying, as the screens see it: what each visit owes.
type money map[uuid.UUID]waiterapp.Owed

func (m money) Owed(_ context.Context, _ db.Tx, visit uuid.UUID) (waiterapp.Owed, error) {
	return m[visit], nil
}

// stocks is the stock, as the screens see it: what it says of each item,
// "ok" when it says nothing. It keeps the servings it was asked about.
type stocks struct {
	of    map[uuid.UUID]waiterapp.Stock
	asked []waiterapp.Serving
}

func (s *stocks) Levels(_ context.Context, _ db.Tx, _ uuid.UUID, servings []waiterapp.Serving) ([]waiterapp.Stock, error) {
	s.asked = append(s.asked, servings...)
	out := make([]waiterapp.Stock, len(servings))
	for i, sv := range servings {
		out[i] = waiterapp.Stock{Level: "ok"}
		if st, ok := s.of[sv.Item]; ok {
			out[i] = st
		}
	}
	return out, nil
}

// askedOf is every serving of the item the stock was asked about.
func (s *stocks) askedOf(item uuid.UUID) []waiterapp.Serving {
	var out []waiterapp.Serving
	for _, sv := range s.asked {
		if sv.Item == item {
			out = append(out, sv)
		}
	}
	return out
}

// cafe is Bole in the evening shift. Dawit serves tables 1 and 2, and helps
// at table 4, which has no waiter; Abel serves table 3. Table 5 is switched
// off.
//
//   - Table 1: a guest's order waits, and the guest called twice.
//   - Table 2: its visit is open, with a confirmed order and one that waits,
//     and the guests asked for the bill. It pays with table 3.
//   - Table 3: a call reached every waiter.
type cafe struct {
	t                       *testing.T
	db                      *db.DB
	money                   money
	stocks                  *stocks
	bole                    uuid.UUID
	table                   map[int]uuid.UUID
	visit2, o1, o2, o3      uuid.UUID
	macchiato, small, shot  uuid.UUID
	paid, moved, moveRow    uuid.UUID
	dawit, abel, sara, hana *actor.Actor
	owner                   *actor.Actor
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	c := &cafe{t: t, db: dbtest.New(t), money: money{}, stocks: &stocks{of: map[uuid.UUID]waiterapp.Stock{}}, bole: uuid.New(), table: map[int]uuid.UUID{},
		visit2: uuid.New(), o1: uuid.New(), o2: uuid.New(), o3: uuid.New(),
		paid: uuid.New(), moved: uuid.New(), moveRow: uuid.New(), small: uuid.New(), shot: uuid.New()}
	piassa := uuid.New()
	person := func(branch uuid.UUID, role actor.Role) *actor.Actor {
		return &actor.Actor{StaffID: uuid.New(), Role: role, BranchID: branch}
	}
	c.dawit, c.abel, c.sara = person(c.bole, actor.RoleWaiter), person(c.bole, actor.RoleWaiter), person(c.bole, actor.RoleManager)
	c.hana, c.owner = person(piassa, actor.RoleWaiter), person(uuid.Nil, actor.RoleOwner)
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, piassa)
	c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
		($1, $5, 'waiter', 'Dawit Bekele', '1042', 'x'), ($2, $5, 'waiter', 'Abel Tadesse', '1043', 'x'),
		($3, $5, 'manager', 'Sara Haile', 'M01', 'x'), ($4, $6, 'waiter', 'Hana Girma', '2077', 'x')`,
		c.dawit.StaffID, c.abel.StaffID, c.sara.StaffID, c.hana.StaffID, c.bole, piassa)
	hall, garden, shift := uuid.New(), uuid.New(), uuid.New()
	c.exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $3, 'Hall'), ($2, $3, 'Garden')`, hall, garden, c.bole)
	for n, area := range map[int]uuid.UUID{1: hall, 2: hall, 3: garden, 4: garden, 5: hall} {
		c.table[n] = uuid.New()
		c.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code, active) VALUES ($1, $2, $3, $4, $5, $6)`,
			c.table[n], c.bole, area, n, "sticker-code-"+uuid.NewString(), n != 5)
	}
	c.exec(`INSERT INTO shifts (id, branch_id, name, state, opened_at) VALUES ($1, $2, 'Evening', 'open', $3)`, shift, c.bole, now.Add(-3*time.Hour))
	c.exec(`INSERT INTO shift_assignments (shift_id, branch_id, table_id, staff_id) VALUES
		($1, $2, $3, $6), ($1, $2, $4, $6), ($1, $2, $5, $7)`, shift, c.bole, c.table[1], c.table[2], c.table[3], c.dawit.StaffID, c.abel.StaffID)
	c.exec(`INSERT INTO shift_helpers (shift_id, branch_id, table_id, staff_id) VALUES ($1, $2, $3, $4)`, shift, c.bole, c.table[4], c.dawit.StaffID)

	// Table 1: a guest's order waits, and the guest called twice.
	phone := uuid.New()
	c.exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, seen_at) VALUES ($1, 'hash', $2, $3, 'sticker', $4)`,
		phone, c.bole, c.table[1], now)
	c.exec(`INSERT INTO orders (id, branch_id, table_id, source, client_id, guest_device_id, state, sent_at)
		VALUES ($1, $2, $3, 'guest', gen_random_uuid(), $4, 'waiting', $5)`, c.o1, c.bole, c.table[1], phone, now.Add(-2*time.Minute))
	c.macchiato = c.menuItem()
	c.exec(`INSERT INTO item_sizes (id, menu_id, item_id, name, price_cents) SELECT $1, menu_id, id, 'Small', 7500 FROM menu_items WHERE id = $2`,
		c.small, c.macchiato)
	c.exec(`INSERT INTO order_items (order_id, position, item_id, size_id, name, name_am, size_name, options, quantity, unit_price_cents, state)
		VALUES ($1, 0, $2, $3, 'Macchiato', 'ማኪያቶ', 'Small', '[{"option_id":"`+c.shot.String()+`","name":"Extra shot","name_am":null,"extra_price_cents":1500}]', 2, 9000, 'waiting')`,
		c.o1, c.macchiato, c.small)
	c.exec(`INSERT INTO requests (branch_id, table_id, kind, order_id, waiter_id, opened_at, last_tap_at) VALUES ($1, $2, 'order', $3, $4, $5, $5)`,
		c.bole, c.table[1], c.o1, c.dawit.StaffID, now.Add(-2*time.Minute))
	c.exec(`INSERT INTO requests (branch_id, table_id, kind, waiter_id, taps, state, opened_at, last_tap_at) VALUES ($1, $2, 'call', $3, 2, 'called_again', $4, $4)`,
		c.bole, c.table[1], c.dawit.StaffID, now.Add(-5*time.Minute))

	// Table 2: an open visit, with a confirmed order by mouth and a guest's
	// order that waits; and "bill please".
	c.exec(`INSERT INTO table_visits (id, branch_id, table_id, opened_at, opened_by) VALUES ($1, $2, $3, $4, $5)`,
		c.visit2, c.bole, c.table[2], now.Add(-time.Hour), c.dawit.StaffID)
	c.exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, sent_by, state, sent_at, handled_by, handled_at)
		VALUES ($1, $2, $3, $4, 'waiter', gen_random_uuid(), $5, 'confirmed', $6, $5, $6)`, c.o2, c.bole, c.table[2], c.visit2, c.dawit.StaffID, now.Add(-time.Hour))
	c.exec(`INSERT INTO order_items (order_id, position, item_id, name, quantity, unit_price_cents, state, refused_reason) VALUES
		($1, 0, $2, 'Tibs', 1, 48000, 'confirmed', NULL), ($1, 1, $2, 'Juice', 1, 9000, 'refused', 'sold_out')`, c.o2, c.menuItem())
	c.exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, guest_device_id, state, sent_at)
		VALUES ($1, $2, $3, $4, 'guest', gen_random_uuid(), $5, 'waiting', $6)`, c.o3, c.bole, c.table[2], c.visit2, phone, now.Add(-10*time.Minute))
	c.exec(`INSERT INTO order_items (order_id, position, item_id, name, quantity, unit_price_cents, state) VALUES ($1, 0, $2, 'Water', 1, 2000, 'waiting')`,
		c.o3, c.menuItem())
	c.exec(`INSERT INTO requests (branch_id, table_id, visit_id, kind, order_id, waiter_id, opened_at, last_tap_at) VALUES ($1, $2, $3, 'order', $4, $5, $6, $6)`,
		c.bole, c.table[2], c.visit2, c.o3, c.dawit.StaffID, now.Add(-10*time.Minute))
	c.exec(`INSERT INTO requests (branch_id, table_id, visit_id, kind, waiter_id, opened_at, last_tap_at) VALUES ($1, $2, $3, 'bill', $4, $5, $5)`,
		c.bole, c.table[2], c.visit2, c.dawit.StaffID, now.Add(-time.Minute))
	moved := c.moved
	c.money[c.visit2] = waiterapp.Owed{
		Items: 48000, Billed: 48000, Paid: 20000,
		Payments: []waiterapp.Payment{
			{ID: c.paid, Kind: "cash", Amount: 20000, Sales: 20000, TakenBy: c.dawit.StaffID, TakenAt: now.Add(-30 * time.Minute)},
			{ID: c.moved, Kind: "not_checked", Amount: 5000, Sales: 5000, Bank: ptr("telebirr"), TakenBy: c.abel.StaffID, TakenAt: now.Add(-20 * time.Minute)},
			{ID: c.moveRow, Kind: "not_checked", Amount: -5000, Sales: -5000, Bank: ptr("telebirr"), TakenBy: c.abel.StaffID, TakenAt: now.Add(-20 * time.Minute), Moved: &moved},
		},
		Printed: &waiterapp.PrintedReceipt{Number: "A-17", Total: 50000, OrderCents: 48000},
		Group:   []waiterapp.Part{{TableID: c.table[2], Due: 30000}, {TableID: c.table[3], Due: 18000}},
	}

	// Table 3: the third call reached every waiter.
	c.exec(`INSERT INTO requests (branch_id, table_id, kind, waiter_id, taps, state, opened_at, last_tap_at, alert_at) VALUES ($1, $2, 'call', $3, 3, 'alert', $4, $5, $5)`,
		c.bole, c.table[3], c.abel.StaffID, now.Add(-6*time.Minute), now.Add(-30*time.Second))
	return c
}

func ptr[T any](v T) *T { return &v }

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

// menuItem adds an item to a menu, for an order's line to point at.
func (c *cafe) menuItem() uuid.UUID {
	c.t.Helper()
	var id uuid.UUID
	err := c.db.QueryRow(context.Background(), `
		WITH m AS (INSERT INTO menus (name) VALUES ('Menu '||gen_random_uuid()) RETURNING id),
		     k AS (INSERT INTO menu_categories (menu_id, name) SELECT id, 'Food' FROM m RETURNING id, menu_id)
		INSERT INTO menu_items (menu_id, category_id, name, price_cents) SELECT menu_id, id, 'Item', 1000 FROM k RETURNING id`).Scan(&id)
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

type answer struct {
	t      *testing.T
	status int
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

// decode reads the body into v, which must take exactly its fields.
func (a answer) decode(v any) {
	a.t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

func (c *cafe) get(who *actor.Actor, path string) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	waiterapp.New(c.db, c.money, c.stocks).Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)))
	rec := httptest.NewRecorder()
	root.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1"+path, nil))
	return answer{t: c.t, status: rec.Code, body: rec.Body.Bytes()}
}

func (c *cafe) tables(who *actor.Actor, path string) []waiterapp.TableSummary {
	c.t.Helper()
	a := c.get(who, path)
	if a.status != http.StatusOK {
		c.t.Fatalf("GET %s: %d %s", path, a.status, a.body)
	}
	var out []waiterapp.TableSummary
	a.decode(&out)
	return out
}

func names(list []waiterapp.TableSummary) []string {
	out := []string{}
	for _, t := range list {
		out = append(out, t.Name)
	}
	return out
}

func TestMyTablesAndTheOthers(t *testing.T) {
	c := newCafe(t)
	mine := c.tables(c.dawit, "/my-tables")
	if got := names(mine); !reflect.DeepEqual(got, []string{"T1", "T2", "T4"}) {
		t.Fatalf("Dawit's tables: %v", got)
	}
	t1, t2, t4 := mine[0], mine[1], mine[2]
	// An order that waits comes before a call; "bill please" before an order.
	if t1.Need != "new_order" || !t1.NeedSince.Equal(now.Add(-2*time.Minute)) || t1.Open || t1.Total != 0 ||
		t1.Area != "Hall" || *t1.WaiterName != "Dawit Bekele" || !t1.Mine || t1.Helping || len(t1.Together) != 0 {
		t.Errorf("table 1: %+v", t1)
	}
	if t2.Need != "bill_please" || !t2.NeedSince.Equal(now.Add(-time.Minute)) || !t2.Open ||
		t2.Total != 48000 || t2.Due != 48000 || t2.Paid != 20000 || !reflect.DeepEqual(t2.Together, []string{"T3"}) {
		t.Errorf("table 2: %+v", t2)
	}
	if t4.Need != "none" || t4.NeedSince != nil || t4.WaiterName != nil || !t4.Mine || !t4.Helping {
		t.Errorf("table 4: %+v", t4)
	}

	// The others: Abel's table, found by its area or name whatever the
	// capitals; never one switched off.
	for query, want := range map[string][]string{"": {"T3"}, "gARDen": {"T3"}, "t3": {"T3"}, "hall": {}} {
		if got := names(c.tables(c.dawit, "/tables?query="+query)); !reflect.DeepEqual(got, want) {
			t.Errorf("query %q: %v, want %v", query, got, want)
		}
	}
	// Abel: table 3, and the alert makes it no need of its own: a call.
	if got := c.tables(c.abel, "/my-tables"); len(got) != 1 || got[0].Need != "called" {
		t.Errorf("Abel's tables: %+v", got)
	}
	// A manager has no tables of their own, and sees every other.
	if got := names(c.tables(c.sara, "/tables")); !reflect.DeepEqual(got, []string{"T1", "T2", "T3", "T4"}) {
		t.Errorf("Sara's tables: %v", got)
	}
	if a := c.get(c.owner, "/my-tables"); a.status != http.StatusForbidden {
		t.Errorf("the owner: %d %s", a.status, a.body)
	}
}

func TestATableNow(t *testing.T) {
	c := newCafe(t)
	detail := func(who *actor.Actor, n int) waiterapp.TableDetail {
		t.Helper()
		a := c.get(who, "/tables/"+c.table[n].String())
		if a.status != http.StatusOK {
			t.Fatalf("table %d: %d %s", n, a.status, a.body)
		}
		var d waiterapp.TableDetail
		a.decode(&d)
		return d
	}

	// Table 1: before its visit opens, the order that waits is the first;
	// its options follow its name. The stock is asked about the line at its
	// own size and with its own options.
	low := waiterapp.Stock{Level: "low", Left: ptr[int64](3)}
	c.stocks.of[c.macchiato] = low
	d1 := detail(c.dawit, 1)
	want1 := []waiterapp.TableOrder{{ID: c.o1, Number: 1, At: now.Add(-2 * time.Minute), First: true, Lines: []waiterapp.OrderLine{{
		Name: "Macchiato (Extra shot)", NameAm: "ማኪያቶ (Extra shot)", Size: ptr("Small"), Qty: 2, UnitPrice: 9000,
		State: "waiting", Stock: low,
	}}}}
	if len(d1.Orders) == 1 && len(d1.Orders[0].Lines) == 1 {
		want1[0].Lines[0].ID = d1.Orders[0].Lines[0].ID
		d1.Orders[0].At = d1.Orders[0].At.UTC()
	}
	if !reflect.DeepEqual(d1.Orders, want1) || d1.Calls != 2 || len(d1.Payments) != 0 || d1.Printed != nil || len(d1.Parts) != 0 {
		t.Errorf("table 1: %+v", d1)
	}
	wantAsked := []waiterapp.Serving{{Item: c.macchiato, Size: &c.small, Options: []uuid.UUID{c.shot}}}
	if got := c.stocks.askedOf(c.macchiato); !reflect.DeepEqual(got, wantAsked) {
		t.Errorf("the stock was asked about table 1's line as %+v, want %+v", got, wantAsked)
	}

	// Table 2: the confirmed order is the first; a refused line is sold
	// out. A payment moved away is left out.
	d2 := detail(c.dawit, 2)
	if len(d2.Orders) != 2 || d2.Orders[0].ID != c.o2 || !d2.Orders[0].First || d2.Orders[1].ID != c.o3 || d2.Orders[1].First {
		t.Fatalf("table 2's orders: %+v", d2.Orders)
	}
	lines := d2.Orders[0].Lines
	if len(lines) != 2 || lines[0].Name != "Tibs" || lines[0].State != "confirmed" || !lines[0].ByMouth ||
		lines[1].Name != "Juice" || lines[1].State != "sold_out" || lines[1].NameAm != "" {
		t.Errorf("table 2's first order: %+v", lines)
	}
	if len(d2.Payments) != 1 || d2.Payments[0].ID != c.paid || d2.Payments[0].Method != "cash" || d2.Payments[0].By != "Dawit Bekele" ||
		d2.Payments[0].Applied != 20000 || d2.Payments[0].Bank != nil {
		t.Errorf("table 2's payments: %+v", d2.Payments)
	}
	if *d2.Printed != (waiterapp.PrintedLine{Number: "A-17", Total: 50000, OrderTotalThen: 48000}) {
		t.Errorf("table 2's printed receipt: %+v", d2.Printed)
	}
	wantParts := []waiterapp.BillPart{{TableID: c.table[2], TableName: "T2", Due: 30000}, {TableID: c.table[3], TableName: "T3", Due: 18000}}
	if !reflect.DeepEqual(d2.Parts, wantParts) || d2.Calls != 0 {
		t.Errorf("table 2's parts: %+v, calls %d", d2.Parts, d2.Calls)
	}

	// Any person of the branch reads any of its tables; nobody else.
	detail(c.abel, 2)
	for who, path := range map[*actor.Actor]string{
		c.hana:  "/tables/" + c.table[1].String(),
		c.dawit: "/tables/" + c.table[5].String(),
		c.sara:  "/tables/not-a-table",
	} {
		if a := c.get(who, path); a.status != http.StatusNotFound || a.code() != waiterapp.CodeNoTable {
			t.Errorf("GET %s: %d %s", path, a.status, a.body)
		}
	}
}

func TestTheAlertsAndTheStock(t *testing.T) {
	c := newCafe(t)
	a := c.get(c.dawit, "/alerts")
	var alerts []waiterapp.Alert
	a.decode(&alerts)
	if len(alerts) != 1 || alerts[0].TableID != c.table[3] || alerts[0].TableName != "T3" ||
		!alerts[0].Since.Equal(now.Add(-30*time.Second)) || *alerts[0].WaiterName != "Abel Tadesse" {
		t.Errorf("the alerts: %s", a.body)
	}
	if a := c.get(c.hana, "/alerts"); string(a.body) != "[]\n" {
		t.Errorf("Piassa's alerts: %s", a.body)
	}
	// Bole has no menu, so nothing on it to warn about.
	if a := c.get(c.dawit, "/stock-warnings"); a.status != http.StatusOK || string(a.body) != "[]\n" {
		t.Errorf("the stock warnings: %d %s", a.status, a.body)
	}
}

func TestTheMenu(t *testing.T) {
	c := newCafe(t)
	// newCafe's items are on menus of no branch. Bole's menu: drinks and
	// food, in that order, with one item switched off and one category
	// switched off.
	menu, drinks, food, winter := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	c.exec(`INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Bole menu')`, menu, c.bole)
	c.exec(`INSERT INTO menu_categories (id, menu_id, name, name_am, sort_order, active) VALUES
		($1, $4, 'Food', NULL, 2, true), ($2, $4, 'Drinks', 'መጠጥ', 1, true), ($3, $4, 'Winter', NULL, 0, false)`, food, drinks, winter, menu)
	macchiato, tibs, shiro := uuid.New(), uuid.New(), uuid.New()
	c.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, name_am, price_cents, sold_out, active) VALUES
		($1, $4, $5, 'Macchiato', 'ማኪያቶ', 5000, false, true),
		($2, $4, $6, 'Tibs', NULL, 48000, false, true),
		($3, $4, $6, 'Shiro', NULL, 30000, true, true),
		(gen_random_uuid(), $4, $6, 'Kitfo', NULL, 52000, false, false),
		(gen_random_uuid(), $4, $7, 'Mulled wine', NULL, 9000, false, true)`,
		macchiato, tibs, shiro, menu, drinks, food, winter)
	small, large := uuid.New(), uuid.New()
	c.exec(`INSERT INTO item_sizes (id, menu_id, item_id, name, name_am, price_cents, sort_order, active) VALUES
		($1, $3, $4, 'Large', 'ትልቅ', 6000, 2, true), ($2, $3, $4, 'Small', NULL, 4000, 1, true),
		(gen_random_uuid(), $3, $4, 'Tiny', NULL, 1000, 0, false)`, large, small, menu, macchiato)

	// The stock: Macchiato is low, Shiro and Tibs are out; Tibs's count
	// says nothing of Kitfo, which is switched off.
	ok := waiterapp.Stock{Level: "ok"}
	lowMacchiato := waiterapp.Stock{Level: "low", Left: ptr[int64](4)}
	out := waiterapp.Stock{Level: "out", Left: ptr[int64](0)}
	c.stocks.of[macchiato], c.stocks.of[shiro], c.stocks.of[tibs] = lowMacchiato, out, out

	a := c.get(c.dawit, "/menu")
	var got []waiterapp.MenuCategory
	a.decode(&got)
	want := []waiterapp.MenuCategory{
		{Name: "Drinks", NameAm: "መጠጥ", Items: []waiterapp.MenuItem{{ID: macchiato, Name: "Macchiato", NameAm: "ማኪያቶ", Price: 4000, Stock: lowMacchiato,
			Sizes: []waiterapp.MenuSize{{ID: small, Name: "Small", Price: 4000}, {ID: large, Name: "Large", NameAm: "ትልቅ", Price: 6000}}}}},
		{Name: "Food", Items: []waiterapp.MenuItem{
			{ID: shiro, Name: "Shiro", Price: 30000, Sizes: []waiterapp.MenuSize{}, SoldOut: true, Stock: out},
			{ID: tibs, Name: "Tibs", Price: 48000, Sizes: []waiterapp.MenuSize{}, Stock: out},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the menu:\n%+v\nwant\n%+v", got, want)
	}
	// An item is asked about at the size it is priced at, with no option.
	for item, size := range map[uuid.UUID]*uuid.UUID{macchiato: &small, tibs: nil} {
		if asked := c.stocks.askedOf(item); len(asked) != 1 || !reflect.DeepEqual(asked[0], waiterapp.Serving{Item: item, Size: size}) {
			t.Errorf("the stock was asked about %s as %+v", item, asked)
		}
	}

	// The warnings: what is low or out, the fewest left first, then by
	// name; an item sold out too. What is ok is not listed.
	a = c.get(c.dawit, "/stock-warnings")
	var warnings []waiterapp.StockWarning
	a.decode(&warnings)
	wantWarnings := []waiterapp.StockWarning{
		{ItemID: shiro, Name: "Shiro", Stock: out},
		{ItemID: tibs, Name: "Tibs", Stock: out},
		{ItemID: macchiato, Name: "Macchiato", NameAm: "ማኪያቶ", Stock: lowMacchiato},
	}
	if !reflect.DeepEqual(warnings, wantWarnings) {
		t.Errorf("the warnings:\n%+v\nwant\n%+v", warnings, wantWarnings)
	}
	c.stocks.of[macchiato] = ok
	if a := c.get(c.dawit, "/stock-warnings"); !bytes.Contains(a.body, []byte(shiro.String())) || bytes.Contains(a.body, []byte(macchiato.String())) {
		t.Errorf("Macchiato is ok again: %s", a.body)
	}
	if a := c.get(c.hana, "/stock-warnings"); a.status != http.StatusOK || string(a.body) != "[]\n" {
		t.Errorf("Piassa's warnings: %d %s", a.status, a.body)
	}
	if a := c.get(c.owner, "/stock-warnings"); a.status != http.StatusForbidden {
		t.Errorf("the owner's warnings: %d %s", a.status, a.body)
	}
	if a := c.get(c.hana, "/menu"); a.status != http.StatusOK || string(a.body) != "[]\n" {
		t.Errorf("Piassa has no menu: %d %s", a.status, a.body)
	}
	if a := c.get(c.owner, "/menu"); a.status != http.StatusForbidden {
		t.Errorf("the owner: %d %s", a.status, a.body)
	}
}

// A line the waiter took off before confirming (refused as "removed") is
// not on the table's screen, and nor is an order with no line left.
func TestALineTakenOff(t *testing.T) {
	c := newCafe(t)
	c.exec(`INSERT INTO order_items (order_id, position, item_id, name, quantity, unit_price_cents, state, refused_reason)
		VALUES ($1, 1, $2, 'Water', 1, 2000, 'refused', 'removed')`, c.o1, c.menuItem())
	c.exec(`UPDATE order_items SET state = 'refused', refused_reason = 'removed' WHERE order_id = $1`, c.o3)
	var d1, d2 waiterapp.TableDetail
	c.get(c.dawit, "/tables/"+c.table[1].String()).decode(&d1)
	c.get(c.dawit, "/tables/"+c.table[2].String()).decode(&d2)
	if len(d1.Orders) != 1 || len(d1.Orders[0].Lines) != 1 || d1.Orders[0].Lines[0].Name != "Macchiato (Extra shot)" {
		t.Errorf("table 1: %+v", d1.Orders)
	}
	if len(d2.Orders) != 1 || d2.Orders[0].ID != c.o2 {
		t.Errorf("table 2: %+v", d2.Orders)
	}
}

// What the app calls a line off the bill (contract 0.20.0): sold out when
// the kitchen does not have it, refused as sold out or cancelled from the
// app as "Not available"; cancelled when refused for another reason or
// cancelled by a manager.
func TestLinesOffTheBill(t *testing.T) {
	c := newCafe(t)
	c.exec(`INSERT INTO order_items (order_id, position, item_id, name, quantity, unit_price_cents, state, refused_reason,
			cancelled_by, cancelled_at, cancel_reason) VALUES
		($1, 2, $2, 'Beer', 1, 7000, 'refused', 'other', NULL, NULL, NULL),
		($1, 3, $2, 'Shiro', 1, 30000, 'cancelled', NULL, $3, $4, 'Not available'),
		($1, 4, $2, 'Kitfo', 1, 55000, 'cancelled', NULL, $3, $4, 'Sent to the wrong table')`,
		c.o2, c.menuItem(), c.dawit.StaffID, now.Add(-time.Minute))
	var d waiterapp.TableDetail
	c.get(c.dawit, "/tables/"+c.table[2].String()).decode(&d)
	got := map[string]string{}
	for _, l := range d.Orders[0].Lines {
		got[l.Name] = l.State
	}
	want := map[string]string{"Tibs": "confirmed", "Juice": "sold_out", "Beer": "cancelled", "Shiro": "sold_out", "Kitfo": "cancelled"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the lines' states: %v, want %v", got, want)
	}
}

// The tables a table may pay with: not its group, and with something
// confirmed and something left. Table 2 pays with table 3, which has
// nothing confirmed; table 4's visit owes 100; table 1's is paid. Table 3
// has no visit of its own here, so from it table 2 is another.
func TestTablesToPayWith(t *testing.T) {
	c := newCafe(t)
	visit1, visit4 := uuid.New(), uuid.New()
	for table, visit := range map[int]uuid.UUID{1: visit1, 4: visit4} {
		c.exec(`INSERT INTO table_visits (id, branch_id, table_id, opened_at, opened_by) VALUES ($1, $2, $3, $4, $5)`,
			visit, c.bole, c.table[table], now.Add(-time.Hour), c.dawit.StaffID)
	}
	c.money[visit1] = waiterapp.Owed{Items: 5000, Billed: 5000, Paid: 5000}
	c.money[visit4] = waiterapp.Owed{Items: 10000, Billed: 10000}
	for table, want := range map[int][]string{2: {"T4"}, 4: {"T2"}, 3: {"T2", "T4"}} {
		if got := names(c.tables(c.dawit, "/tables/"+c.table[table].String()+"/pay-with")); !reflect.DeepEqual(got, want) {
			t.Errorf("table %d pays with %v, want %v", table, got, want)
		}
	}
	for _, who := range []*actor.Actor{c.hana, c.dawit} {
		path := "/tables/" + c.table[2].String() + "/pay-with"
		if who == c.dawit {
			path = "/tables/x/pay-with"
		}
		if a := c.get(who, path); a.status != http.StatusNotFound || a.code() != waiterapp.CodeNoTable {
			t.Errorf("%s: %d %s", path, a.status, a.body)
		}
	}
	if a := c.get(c.owner, "/tables/"+c.table[2].String()+"/pay-with"); a.status != http.StatusForbidden {
		t.Errorf("the owner: %d %s", a.status, a.body)
	}
}

// The tables guests may move to: free ones, by number. Table 1 has an
// order that waits, table 2 a visit, table 3 an alert; table 5 is switched
// off. Only table 4 is free.
func TestTablesToMoveTo(t *testing.T) {
	c := newCafe(t)
	for table, want := range map[int][]string{1: {"T4"}, 2: {"T4"}, 4: {}} {
		if got := names(c.tables(c.dawit, "/tables/"+c.table[table].String()+"/move-to")); !reflect.DeepEqual(got, want) {
			t.Errorf("from table %d: %v, want %v", table, got, want)
		}
	}
	for who, path := range map[*actor.Actor]string{c.hana: c.table[2].String(), c.dawit: "x"} {
		if a := c.get(who, "/tables/"+path+"/move-to"); a.status != http.StatusNotFound || a.code() != waiterapp.CodeNoTable {
			t.Errorf("%s: %d %s", path, a.status, a.body)
		}
	}
}
