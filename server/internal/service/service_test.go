package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/service"
)

// cafe is a cafe of two branches during service:
//
//	Bole     Sara (manager); Dawit, Abel (waiters)
//	         tables 1 to 4; the open shift gives 1 and 2 to Dawit, 3 to
//	         Abel, and 4 to nobody
//	         its menu: a macchiato in sizes, with options; tibs, with an
//	         option; shiro, sold out; a dish switched off; an item in a
//	         category switched off
//	Piassa   Meron (manager), Hana (waiter); table 1 and a menu of one item
type cafe struct {
	t     *testing.T
	db    *db.DB
	clock *clock.Fake
	svc   *service.Service
	hub   *events.Hub

	bole, piassa                            uuid.UUID
	owner, sara, dawit, abel, meron, hana   *actor.Actor
	table                                   map[int]uuid.UUID // Bole's, by number
	sticker                                 map[int]string
	piassaTable                             uuid.UUID
	piassaSticker                           string
	macchiato, tibs, shiro, offDish, hidden uuid.UUID
	small, large, offSize                   uuid.UUID
	noSugar, extraShot, offOption, injera   uuid.UUID
	piassaItem                              uuid.UUID
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	database := dbtest.New(t)
	clk := clock.NewFake(time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC))
	hub := events.NewHub(database, slog.New(slog.DiscardHandler), events.Options{Clock: clk})
	c := &cafe{
		t: t, db: database, clock: clk, hub: hub,
		svc:  service.New(database, audit.New(clk), events.New(clk), hub, clk),
		bole: uuid.New(), piassa: uuid.New(), table: map[int]uuid.UUID{}, sticker: map[int]string{},
	}
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa)
	person := func(role actor.Role, branch uuid.UUID, name, login string) *actor.Actor {
		a := &actor.Actor{StaffID: uuid.New(), Role: role, BranchID: branch}
		var b *uuid.UUID
		if branch != uuid.Nil {
			b = &branch
		}
		c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES ($1, $2, $3, $4, $5, 'x')`,
			a.StaffID, b, string(role), name, login)
		return a
	}
	c.owner = person(actor.RoleOwner, uuid.Nil, "Almaz Tesfaye", "+251911234567")
	c.sara = person(actor.RoleManager, c.bole, "Sara Haile", "M01")
	c.dawit = person(actor.RoleWaiter, c.bole, "Dawit Bekele", "1042")
	c.abel = person(actor.RoleWaiter, c.bole, "Abel Girma", "1043")
	c.meron = person(actor.RoleManager, c.piassa, "Meron Ayele", "M02")
	c.hana = person(actor.RoleWaiter, c.piassa, "Hana Tadesse", "2077")

	hall, garden := uuid.New(), uuid.New()
	c.exec(`INSERT INTO areas (id, branch_id, name, name_am) VALUES ($1, $2, 'Hall', 'አዳራሽ'), ($3, $4, 'Garden', NULL)`, hall, c.bole, garden, c.piassa)
	addTable := func(branch, area uuid.UUID, number int) (uuid.UUID, string) {
		id := uuid.New()
		code := fmt.Sprintf("sticker%d%s", number, id.String()[:8])
		c.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES ($1, $2, $3, $4, $5)`, id, branch, area, number, code)
		return id, code
	}
	for n := 1; n <= 4; n++ {
		c.table[n], c.sticker[n] = addTable(c.bole, hall, n)
	}
	c.piassaTable, c.piassaSticker = addTable(c.piassa, garden, 1)

	shift := uuid.New()
	c.exec(`INSERT INTO shifts (id, branch_id, name, state, opened_at) VALUES ($1, $2, 'Saturday', 'open', $3)`, shift, c.bole, clk.Now())
	for n, waiter := range map[int]*actor.Actor{1: c.dawit, 2: c.dawit, 3: c.abel} {
		c.exec(`INSERT INTO shift_assignments (shift_id, branch_id, table_id, staff_id) VALUES ($1, $2, $3, $4)`, shift, c.bole, c.table[n], waiter.StaffID)
	}

	menu, piassaMenu := uuid.New(), uuid.New()
	c.exec(`INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Bole menu'), ($3, $4, 'Piassa menu')`, menu, c.bole, piassaMenu, c.piassa)
	category := func(menu uuid.UUID, name string, active bool) uuid.UUID {
		id := uuid.New()
		c.exec(`INSERT INTO menu_categories (id, menu_id, name, active) VALUES ($1, $2, $3, $4)`, id, menu, name, active)
		return id
	}
	drinks, food, off := category(menu, "Drinks", true), category(menu, "Food", true), category(menu, "Winter", false)
	item := func(menu, category uuid.UUID, name string, nameAm *string, price int, soldOut, active bool) uuid.UUID {
		id := uuid.New()
		c.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, name_am, price_cents, sold_out, active) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			id, menu, category, name, nameAm, price, soldOut, active)
		return id
	}
	am := func(s string) *string { return &s }
	c.macchiato = item(menu, drinks, "Macchiato", am("ማኪያቶ"), 5000, false, true)
	c.tibs = item(menu, food, "Tibs", am("ጥብስ"), 48000, false, true)
	c.shiro = item(menu, food, "Shiro", nil, 30000, true, true)
	c.offDish = item(menu, food, "Kitfo", nil, 52000, false, false)
	c.hidden = item(menu, off, "Mulled wine", nil, 9000, false, true)
	c.piassaItem = item(piassaMenu, category(piassaMenu, "Drinks", true), "Tea", nil, 2000, false, true)
	size := func(item uuid.UUID, name string, nameAm *string, price int, active bool) uuid.UUID {
		id := uuid.New()
		c.exec(`INSERT INTO item_sizes (id, menu_id, item_id, name, name_am, price_cents, active) VALUES ($1, $2, $3, $4, $5, $6, $7)`, id, menu, item, name, nameAm, price, active)
		return id
	}
	c.small = size(c.macchiato, "Small", nil, 4000, true)
	c.large = size(c.macchiato, "Large", am("ትልቅ"), 6000, true)
	c.offSize = size(c.macchiato, "Huge", nil, 9000, false)
	option := func(item uuid.UUID, name string, extra int, active bool) uuid.UUID {
		id := uuid.New()
		c.exec(`INSERT INTO item_options (id, menu_id, item_id, name, extra_price_cents, active) VALUES ($1, $2, $3, $4, $5, $6)`, id, menu, item, name, extra, active)
		return id
	}
	c.noSugar = option(c.macchiato, "No sugar", 0, true)
	c.extraShot = option(c.macchiato, "Extra shot", 1500, true)
	c.offOption = option(c.macchiato, "Honey", 500, false)
	c.injera = option(c.tibs, "Extra injera", 1000, true)
	return c
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

// --- Calling the routes -------------------------------------------------------------

// phone is a guest's phone: the cookie it was given.
type phone struct{ cookie *http.Cookie }

type answer struct {
	t      *testing.T
	status int
	body   []byte
	header http.Header
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

func (a answer) fields() map[string]string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

func (a answer) decode(v any) {
	a.t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

// handler is the service's routes, as who (staff) or a phone (guest) calls
// them.
func (c *cafe) handler(who *actor.Actor) http.Handler {
	root := httpx.NewRouter()
	staff := accesstest.As(who)
	guard := func(level access.Level) httpx.Middleware {
		if level == access.Guest {
			return c.svc.Guard()
		}
		return staff(level)
	}
	api := access.NewRouter(root.Group("/api/v1"), guard)
	c.svc.Register(api, api)
	return root
}

func (c *cafe) send(who *actor.Actor, from *phone, method, path string, body any) answer {
	c.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if from != nil && from.cookie != nil {
		req.AddCookie(from.cookie)
	}
	rr := httptest.NewRecorder()
	c.handler(who).ServeHTTP(rr, req)
	return answer{c.t, rr.Code, rr.Body.Bytes(), rr.Header()}
}

// as calls a staff route; guest a guest route.
func (c *cafe) as(who *actor.Actor, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.send(who, nil, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

func (c *cafe) guest(p *phone, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.send(nil, p, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

// join opens a sticker with the phone (nil for a new one), and returns the
// phone with its cookie.
func (c *cafe) join(p *phone, sticker string) (*phone, service.GuestVisit) {
	c.t.Helper()
	if p == nil {
		p = &phone{}
	}
	a := c.guest(p, "POST", "/guest/tables/"+sticker+"/join", nil, 200)
	var cookie *http.Cookie
	for _, ck := range (&http.Response{Header: a.header}).Cookies() {
		if ck.Name == "goomcafe_guest" {
			cookie = ck
		}
	}
	if cookie == nil || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode ||
		cookie.Path != "/api/v1/guest" || cookie.MaxAge != 86400 {
		c.t.Fatalf("the phone's cookie: %+v", cookie)
	}
	var view service.GuestVisit
	a.decode(&view)
	return &phone{cookie: &http.Cookie{Name: cookie.Name, Value: cookie.Value}}, view
}

// line is one line of an order's body.
func line(item uuid.UUID, quantity int, size *uuid.UUID, options ...uuid.UUID) map[string]any {
	l := map[string]any{"item_id": item, "quantity": quantity}
	if size != nil {
		l["size_id"] = size
	}
	if options != nil {
		l["option_ids"] = options
	}
	return l
}

func order(lines ...map[string]any) map[string]any {
	return map[string]any{"client_id": uuid.New(), "items": lines}
}

func (c *cafe) sendOrder(p *phone, body map[string]any) service.GuestOrder {
	c.t.Helper()
	var o service.GuestOrder
	c.guest(p, "POST", "/guest/orders", body, 201).decode(&o)
	return o
}

func (c *cafe) tableNow(who *actor.Actor, n int) service.TableService {
	c.t.Helper()
	var t service.TableService
	c.as(who, "GET", "/tables/"+c.table[n].String()+"/service", nil, 200).decode(&t)
	return t
}

func (c *cafe) visitOf(p *phone) service.GuestVisit {
	c.t.Helper()
	var v service.GuestVisit
	c.guest(p, "GET", "/guest/visit", nil, 200).decode(&v)
	return v
}

func refuse(item uuid.UUID, reason string) map[string]any {
	return map[string]any{"refused": []map[string]any{{"item_id": item, "reason": reason}}}
}

// --- What the database holds ------------------------------------------------------

// event is an event, as the database holds it.
type event struct {
	Kind       string
	Order      *uuid.UUID
	Request    *uuid.UUID
	Waiters    []uuid.UUID
	AllWaiters bool
	Guests     []uuid.UUID
	AllGuests  bool
	// Told is what the waiter app is told.
	Told string
}

func (c *cafe) lastEvent() int64 {
	c.t.Helper()
	var id int64
	if err := c.db.QueryRow(context.Background(), `SELECT coalesce(max(id), 0) FROM events`).Scan(&id); err != nil {
		c.t.Fatal(err)
	}
	return id
}

// eventsAfter is every event after the number, in order.
func (c *cafe) eventsAfter(after int64) []event {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(),
		`SELECT kind, order_id, request_id, waiters, all_waiters, guests, all_guests, waiter_kind FROM events WHERE id > $1 ORDER BY id`, after)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	var out []event
	for rows.Next() {
		var e event
		if err := rows.Scan(&e.Kind, &e.Order, &e.Request, &e.Waiters, &e.AllWaiters, &e.Guests, &e.AllGuests, &e.Told); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func kinds(list []event) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.Kind
	}
	return out
}

// told is what the waiter app is told of each event.
func told(list []event) []string {
	out := make([]string, len(list))
	for i, e := range list {
		out[i] = e.Told
	}
	return out
}

// phoneID is the row of a phone, by its order.
func (c *cafe) phoneOf(order uuid.UUID) uuid.UUID {
	c.t.Helper()
	var id uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT guest_device_id FROM orders WHERE id = $1`, order).Scan(&id); err != nil {
		c.t.Fatal(err)
	}
	return id
}

func (c *cafe) audit() []string {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(), `SELECT action || ' ' || thing_id || ' by ' || staff_id FROM audit_log ORDER BY seq`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func ids(list ...uuid.UUID) []uuid.UUID { return list }

// --- A guest orders, a waiter confirms -------------------------------------------------

// The heart of service: a guest's phone sends an order, it waits for the
// table's waiter, the waiter confirms it, and the table's visit opens.
func TestAGuestOrdersAndTheWaiterConfirms(t *testing.T) {
	c := newCafe(t)
	p, first := c.join(nil, c.sticker[1])
	if first.Table.Number != 1 || first.Table.AreaName != "Hall" || *first.Table.AreaNameAm != "አዳራሽ" ||
		first.WaiterName == nil || *first.WaiterName != "Dawit" || first.Visit != nil || len(first.Orders) != 0 {
		t.Errorf("the phone opens %+v", first)
	}

	mark := c.lastEvent()
	body := order(
		line(c.macchiato, 2, &c.large, c.noSugar, c.extraShot),
		line(c.tibs, 1, nil, c.injera),
	)
	body["items"].([]map[string]any)[1]["note"] = "  Well done  "
	sent := c.sendOrder(p, body)
	if sent.State != "waiting" || !sent.Mine || sent.Source != "guest" || sent.TotalCents != 0 || len(sent.Items) != 2 {
		t.Fatalf("sent: %+v", sent)
	}
	mac, tibs := sent.Items[0], sent.Items[1]
	if mac.Name != "Macchiato" || *mac.SizeName != "Large" || *mac.SizeNameAm != "ትልቅ" || mac.UnitPriceCents != 7500 ||
		mac.LineCents != 15000 || len(mac.Options) != 2 || mac.Options[1].Name != "Extra shot" || mac.State != "waiting" {
		t.Errorf("the macchiato: %+v", mac)
	}
	if tibs.UnitPriceCents != 49000 || tibs.SizeName != nil || *tibs.Note != "Well done" {
		t.Errorf("the tibs: %+v", tibs)
	}
	// The same order again answers the first, and sends nothing new.
	var again service.GuestOrder
	c.guest(p, "POST", "/guest/orders", body, 200).decode(&again)
	if again.ID != sent.ID {
		t.Errorf("sent twice: %s, then %s", sent.ID, again.ID)
	}

	// Dawit's table shows it, waiting, with its request to Dawit.
	table := c.tableNow(c.dawit, 1)
	if table.WaiterID == nil || *table.WaiterID != c.dawit.StaffID || table.Visit != nil ||
		len(table.Orders) != 1 || len(table.Requests) != 1 {
		t.Fatalf("table 1: %+v", table)
	}
	req := table.Requests[0]
	if req.Kind != "order" || *req.OrderID != sent.ID || *req.WaiterID != c.dawit.StaffID || req.Taps != 1 ||
		req.State != "open" || !req.RestingUntil.Equal(c.clock.Now().Add(2*time.Minute)) {
		t.Errorf("the order's request: %+v", req)
	}
	phoneID := c.phoneOf(sent.ID)
	got := c.eventsAfter(mark)
	if !reflect.DeepEqual(kinds(got), []string{"order.sent", "request.opened"}) ||
		!reflect.DeepEqual(got[0].Waiters, ids(c.dawit.StaffID)) || got[0].AllWaiters || !reflect.DeepEqual(got[0].Guests, ids(phoneID)) {
		t.Errorf("events of sending: %+v", got)
	}
	if !reflect.DeepEqual(told(got), []string{"new_order", "changed"}) {
		t.Errorf("the waiter app is told %v", told(got))
	}

	// Dawit confirms it.
	c.clock.Advance(time.Minute)
	mark = c.lastEvent()
	var confirmed service.Order
	c.as(c.dawit, "POST", "/orders/"+sent.ID.String()+"/confirm", map[string]any{}, 200).decode(&confirmed)
	if confirmed.State != "confirmed" || *confirmed.HandledBy != c.dawit.StaffID || !confirmed.HandledAt.Equal(c.clock.Now()) ||
		confirmed.VisitID == nil || confirmed.TotalCents != 64000 || confirmed.Items[0].State != "confirmed" {
		t.Errorf("confirmed: %+v", confirmed)
	}
	table = c.tableNow(c.dawit, 1)
	if table.Visit == nil || table.Visit.ID != *confirmed.VisitID || table.Visit.State != "open" ||
		table.Visit.OpenedBy != c.dawit.StaffID || table.Visit.TotalCents != 64000 || len(table.Requests) != 0 {
		t.Errorf("table 1 after: %+v", table)
	}
	got = c.eventsAfter(mark)
	if !reflect.DeepEqual(kinds(got), []string{"visit.opened", "order.confirmed", "request.ended"}) ||
		!reflect.DeepEqual(got[1].Guests, ids(phoneID)) || *got[2].Request != req.ID {
		t.Errorf("events of confirming: %+v", got)
	}
	if !reflect.DeepEqual(told(got), []string{"changed", "changed", "changed"}) {
		t.Errorf("the waiter app is told %v", told(got))
	}
	// The phone is attached to the visit, and sees it.
	view := c.visitOf(p)
	if view.Visit == nil || view.Visit.State != "open" || len(view.Orders) != 1 || view.Orders[0].State != "confirmed" ||
		view.TotalCents != 64000 || len(view.Requests) != 0 {
		t.Errorf("the phone: %+v", view)
	}

	// Prices do not change after confirmation: the menu's do, the order's
	// stay, and the database refuses to change them.
	c.exec(`UPDATE menu_items SET price_cents = 99000, name = 'Big tibs' WHERE id = $1`, c.tibs)
	c.exec(`UPDATE item_sizes SET price_cents = 8000 WHERE id = $1`, c.large)
	if after := c.tableNow(c.sara, 1).Orders[0]; !reflect.DeepEqual(after, confirmed) {
		t.Errorf("after the menu changed:\n%+v\nwant\n%+v", after, confirmed)
	}
	if _, err := c.db.Exec(context.Background(), `UPDATE order_items SET unit_price_cents = 1 WHERE order_id = $1`, sent.ID); err == nil {
		t.Error("an item's price was changed")
	}
	if _, err := c.db.Exec(context.Background(), `DELETE FROM order_items WHERE order_id = $1`, sent.ID); err == nil {
		t.Error("an item was deleted")
	}

	// Confirming again: somebody was first.
	if a := c.send(c.sara, nil, "POST", "/orders/"+sent.ID.String()+"/confirm", map[string]any{}); a.status != 409 || a.code() != "order_already_handled" {
		t.Errorf("confirming twice: %d %s", a.status, a.body)
	}
}

// When two confirm the same order at the same moment, one wins.
func TestTwoConfirmAtOnce(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	sent := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	var wg sync.WaitGroup
	statuses := make([]int, 2)
	for i, who := range []*actor.Actor{c.dawit, c.sara} {
		wg.Go(func() {
			statuses[i] = c.send(who, nil, "POST", "/orders/"+sent.ID.String()+"/confirm", map[string]any{}).status
		})
	}
	wg.Wait()
	slices.Sort(statuses)
	if !reflect.DeepEqual(statuses, []int{200, 409}) {
		t.Errorf("two confirmed at once: %v", statuses)
	}
	var visits int
	_ = c.db.QueryRow(context.Background(), `SELECT count(*) FROM table_visits`).Scan(&visits)
	if visits != 1 {
		t.Errorf("%d visits", visits)
	}
}

// A waiter refuses items with a reason. Sold out marks the item sold out on
// the branch's menu (point 13); every item refused refuses the order.
func TestRefusingItems(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	sent := c.sendOrder(p, order(line(c.tibs, 1, nil), line(c.macchiato, 1, &c.small)))
	mark := c.lastEvent()
	var o service.Order
	c.as(c.dawit, "POST", "/orders/"+sent.ID.String()+"/confirm", refuse(sent.Items[0].ID, "sold_out"), 200).decode(&o)
	if o.State != "confirmed" || o.Items[0].State != "refused" || *o.Items[0].RefusedReason != "sold_out" ||
		o.Items[1].State != "confirmed" || o.TotalCents != 4000 {
		t.Errorf("refusing the tibs: %+v", o)
	}
	if want := []string{"menu_item.sold_out " + c.tibs.String() + " by " + c.dawit.StaffID.String()}; !reflect.DeepEqual(c.audit(), want) {
		t.Errorf("the log: %v", c.audit())
	}
	got := c.eventsAfter(mark)
	if !reflect.DeepEqual(kinds(got), []string{"visit.opened", "order.confirmed", "request.ended", "menu.changed"}) ||
		!got[3].AllGuests || !got[3].AllWaiters {
		t.Errorf("events: %+v", got)
	}
	// The next guest who orders tibs is told.
	a := c.send(nil, p, "POST", "/guest/orders", order(line(c.tibs, 1, nil), line(c.shiro, 1, nil)))
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	if a.status != 409 || e.Code != "item_sold_out" || fmt.Sprint(e.Details["item_ids"]) != fmt.Sprint([]string{c.tibs.String(), c.shiro.String()}) {
		t.Errorf("ordering what is sold out: %d %s", a.status, a.body)
	}

	// Every item refused: the order is refused, and opens no visit.
	q, _ := c.join(nil, c.sticker[2])
	other := c.sendOrder(q, order(line(c.macchiato, 1, &c.small)))
	c.as(c.dawit, "POST", "/orders/"+other.ID.String()+"/confirm", refuse(other.Items[0].ID, "other"), 200).decode(&o)
	if o.State != "refused" || o.VisitID != nil || o.Items[0].State != "refused" || *o.Items[0].RefusedReason != "other" || o.TotalCents != 0 {
		t.Errorf("refusing every item: %+v", o)
	}
	if table := c.tableNow(c.dawit, 2); table.Visit != nil || len(table.Orders) != 0 || len(table.Requests) != 0 {
		t.Errorf("table 2 after a refused order: %+v", table)
	}
	// The phone still sees its order, refused.
	if view := c.visitOf(q); len(view.Orders) != 1 || view.Orders[0].State != "refused" || view.Visit != nil {
		t.Errorf("the phone after its order was refused: %+v", view)
	}

	// A refusal of an item that is not of the order, or twice.
	third := c.sendOrder(q, order(line(c.macchiato, 1, &c.large)))
	path := "/orders/" + third.ID.String() + "/confirm"
	if a := c.send(c.dawit, nil, "POST", path, refuse(sent.Items[1].ID, "other")); a.status != 422 || a.fields()["refused"] != "not_found" {
		t.Errorf("refusing another order's item: %d %s", a.status, a.body)
	}
	twice := map[string]any{"refused": []map[string]any{
		{"item_id": third.Items[0].ID, "reason": "other"}, {"item_id": third.Items[0].ID, "reason": "sold_out"},
	}}
	if a := c.send(c.dawit, nil, "POST", path, twice); a.status != 422 || a.fields()["refused.1.item_id"] != "duplicate" {
		t.Errorf("refusing an item twice: %d %s", a.status, a.body)
	}
	if a := c.send(c.dawit, nil, "POST", path, refuse(third.Items[0].ID, "rude")); a.status != 422 || a.fields()["refused.0.reason"] != "invalid" {
		t.Errorf("an unknown reason: %d %s", a.status, a.body)
	}
}

// Confirming a table confirms every order waiting there, from every phone,
// into one visit.
func TestConfirmingATable(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[3])
	q, _ := c.join(nil, c.sticker[3])
	first := c.sendOrder(p, order(line(c.tibs, 2, nil, c.injera)))
	c.clock.Advance(time.Second)
	second := c.sendOrder(q, order(line(c.macchiato, 1, &c.small), line(c.macchiato, 1, &c.large)))
	// Before a visit, every phone at the table sees every order there
	// (the website's handoff, C5), with no code yet.
	if view := c.visitOf(p); len(view.Orders) != 2 || view.Orders[0].ID != first.ID || !view.Orders[0].Mine ||
		view.Orders[1].ID != second.ID || view.Orders[1].Mine || view.Orders[0].Code != nil {
		t.Errorf("phone p sees %+v", view.Orders)
	}

	var table service.TableService
	c.as(c.abel, "POST", "/tables/"+c.table[3].String()+"/orders/confirm", refuse(second.Items[1].ID, "other"), 200).decode(&table)
	if table.Visit == nil || table.Visit.TotalCents != 98000+4000 || len(table.Orders) != 2 ||
		table.Orders[0].State != "confirmed" || table.Orders[1].Items[1].State != "refused" || len(table.Requests) != 0 {
		t.Errorf("table 3 confirmed: %+v", table)
	}
	// Both phones are of the visit now, and see both orders.
	for _, ph := range []*phone{p, q} {
		if view := c.visitOf(ph); view.Visit == nil || len(view.Orders) != 2 || view.TotalCents != 102000 {
			t.Errorf("a phone of the visit sees %+v", view)
		}
	}
	// With nothing waiting, it changes nothing.
	c.as(c.abel, "POST", "/tables/"+c.table[3].String()+"/orders/confirm", map[string]any{}, 200)
	// Another branch's table is not found.
	c.as(c.hana, "POST", "/tables/"+c.table[3].String()+"/orders/confirm", map[string]any{}, 404)
}

// --- Orders by mouth --------------------------------------------------------------------

func TestAnOrderByMouth(t *testing.T) {
	c := newCafe(t)
	path := "/tables/" + c.table[4].String() + "/orders"
	body := order(line(c.macchiato, 3, &c.large, c.noSugar))
	mark := c.lastEvent()
	var o service.Order
	c.as(c.abel, "POST", path, body, 201).decode(&o)
	if o.State != "confirmed" || o.Source != "waiter" || *o.SentBy != c.abel.StaffID || *o.HandledBy != c.abel.StaffID ||
		o.VisitID == nil || o.TotalCents != 18000 || o.Items[0].State != "confirmed" {
		t.Errorf("by mouth: %+v", o)
	}
	// Table 4 has no waiter: every waiter is told.
	got := c.eventsAfter(mark)
	if !reflect.DeepEqual(kinds(got), []string{"visit.opened", "order.added"}) || !got[1].AllWaiters || len(got[1].Waiters) != 0 {
		t.Errorf("events: %+v", got)
	}
	// The same client ID again: the first order, nothing new.
	var again service.Order
	c.as(c.abel, "POST", path, body, 200).decode(&again)
	if again.ID != o.ID {
		t.Errorf("added twice: %s, then %s", o.ID, again.ID)
	}
	// A second order joins the visit.
	var second service.Order
	c.as(c.sara, "POST", path, order(line(c.tibs, 1, nil)), 201).decode(&second)
	if *second.VisitID != *o.VisitID {
		t.Errorf("a second order opened another visit")
	}
	if table := c.tableNow(c.abel, 4); table.Visit.TotalCents != 18000+48000 || table.WaiterID != nil {
		t.Errorf("table 4: %+v", table)
	}

	// Another branch's waiter does not find the table; what is sold out is
	// refused.
	c.as(c.hana, "POST", path, order(line(c.tibs, 1, nil)), 404)
	if a := c.send(c.abel, nil, "POST", path, order(line(c.shiro, 1, nil))); a.status != 409 || a.code() != "item_sold_out" {
		t.Errorf("by mouth, sold out: %d %s", a.status, a.body)
	}
}

// What the menu does not hold is refused, item by item.
func TestAnOrderMustBeOnTheMenu(t *testing.T) {
	c := newCafe(t)
	path := "/tables/" + c.table[1].String() + "/orders"
	for name, tc := range map[string]struct {
		line  map[string]any
		field string
		code  string
	}{
		"an item switched off":               {line(c.offDish, 1, nil), "items.0.item_id", "not_found"},
		"an item in a category switched off": {line(c.hidden, 1, nil), "items.0.item_id", "not_found"},
		"another branch's item":              {line(c.piassaItem, 1, nil), "items.0.item_id", "not_found"},
		"no such item":                       {line(uuid.New(), 1, nil), "items.0.item_id", "not_found"},
		"a size missing":                     {line(c.macchiato, 1, nil), "items.0.size_id", "required"},
		"a size switched off":                {line(c.macchiato, 1, &c.offSize), "items.0.size_id", "not_found"},
		"a size for an item that has none":   {line(c.tibs, 1, &c.small), "items.0.size_id", "not_found"},
		"an option switched off":             {line(c.macchiato, 1, &c.small, c.offOption), "items.0.option_ids.0", "not_found"},
		"another item's option":              {line(c.tibs, 1, nil, c.noSugar), "items.0.option_ids.0", "not_found"},
		"an option twice":                    {line(c.macchiato, 1, &c.small, c.noSugar, c.noSugar), "items.0.option_ids.1", "duplicate"},
		"no quantity":                        {line(c.tibs, 0, nil), "items.0.quantity", "out_of_range"},
		"too many":                           {line(c.tibs, 51, nil), "items.0.quantity", "out_of_range"},
		"a note too long":                    {map[string]any{"item_id": c.tibs, "quantity": 1, "note": string(make([]byte, 141))}, "items.0.note", "too_long"},
		"an ID that is not one":              {map[string]any{"item_id": "tibs", "quantity": 1}, "items.0.item_id", "invalid"},
	} {
		a := c.send(c.dawit, nil, "POST", path, order(tc.line))
		if a.status != 422 || a.fields()[tc.field] != tc.code {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	if a := c.send(c.dawit, nil, "POST", path, map[string]any{"client_id": uuid.New(), "items": []any{}}); a.status != 422 || a.fields()["items"] != "required" {
		t.Errorf("no items: %d %s", a.status, a.body)
	}
	if a := c.send(c.dawit, nil, "POST", path, map[string]any{"items": []any{line(c.tibs, 1, nil)}}); a.status != 422 || a.fields()["client_id"] != "required" {
		t.Errorf("no client ID: %d %s", a.status, a.body)
	}
	var n int
	_ = c.db.QueryRow(context.Background(), `SELECT count(*) FROM orders`).Scan(&n)
	if n != 0 {
		t.Errorf("%d orders were made of mistakes", n)
	}
}

// --- Cancelling ----------------------------------------------------------------------

func TestAManagerCancelsAConfirmedItem(t *testing.T) {
	c := newCafe(t)
	b := bills{}
	c.svc.UseBills(b)
	var o service.Order
	c.as(c.dawit, "POST", "/tables/"+c.table[1].String()+"/orders", order(line(c.tibs, 1, nil), line(c.macchiato, 2, &c.small)), 201).decode(&o)
	path := "/order-items/" + o.Items[0].ID.String() + "/cancel"

	c.as(c.dawit, "POST", path, map[string]any{"reason": "Wrong table"}, 403)
	c.as(c.meron, "POST", path, map[string]any{"reason": "Wrong table"}, 404)
	if a := c.send(c.sara, nil, "POST", path, map[string]any{"reason": "  "}); a.status != 422 || a.fields()["reason"] != "required" {
		t.Errorf("no reason: %d %s", a.status, a.body)
	}

	// What is paid stays paid (GOO-172): with less than the tibs left to
	// pay, it is not cancelled.
	b[*o.VisitID] = 48000 - 1
	if a := c.send(c.sara, nil, "POST", path, map[string]any{"reason": "Wrong table"}); a.status != 409 || a.code() != "already_paid" {
		t.Errorf("cancelling what is paid: %d %s", a.status, a.body)
	}
	b[*o.VisitID] = 48000

	c.clock.Advance(10 * time.Minute)
	mark := c.lastEvent()
	var after service.Order
	c.as(c.sara, "POST", path, map[string]any{"reason": "  Brought to the wrong table "}, 200).decode(&after)
	it := after.Items[0]
	if it.State != "cancelled" || *it.CancelledBy != c.sara.StaffID || !it.CancelledAt.Equal(c.clock.Now()) ||
		*it.CancelReason != "Brought to the wrong table" || after.TotalCents != 8000 || len(after.Items) != 2 {
		t.Errorf("cancelled: %+v", after)
	}
	if want := []string{"order_item.cancelled " + it.ID.String() + " by " + c.sara.StaffID.String()}; !reflect.DeepEqual(c.audit(), want) {
		t.Errorf("the log: %v", c.audit())
	}
	if got := c.eventsAfter(mark); !reflect.DeepEqual(kinds(got), []string{"order_item.cancelled"}) {
		t.Errorf("events: %+v", got)
	}
	// Only a confirmed item is cancelled.
	if a := c.send(c.owner, nil, "POST", path, map[string]any{"reason": "Again"}); a.status != 409 || a.code() != "conflict" {
		t.Errorf("cancelling twice: %d %s", a.status, a.body)
	}
	p, _ := c.join(nil, c.sticker[2])
	waiting := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	if a := c.send(c.sara, nil, "POST", "/order-items/"+waiting.Items[0].ID.String()+"/cancel", map[string]any{"reason": "No"}); a.status != 409 {
		t.Errorf("cancelling a waiting item: %d %s", a.status, a.body)
	}

	// Part of an item (0.18.0): one of the 2 macchiatos comes off, and the
	// other stays confirmed. None, or more than it has, is refused.
	part := "/order-items/" + o.Items[1].ID.String() + "/cancel"
	for _, n := range []int{0, 3, 100} {
		if a := c.send(c.sara, nil, "POST", part, map[string]any{"reason": "Spilt", "quantity": n}); a.status != 422 || a.fields()["quantity"] != "out_of_range" {
			t.Errorf("cancelling %d of 2: %d %s", n, a.status, a.body)
		}
	}
	c.as(c.sara, "POST", part, map[string]any{"reason": "One was spilt", "quantity": 1}, 200).decode(&after)
	if it := after.Items[1]; it.State != "confirmed" || it.Quantity != 1 || it.CancelledBy != nil || after.TotalCents != 4000 {
		t.Errorf("one of 2 cancelled: %+v", after)
	}
	var details map[string]any
	if err := c.db.QueryRow(context.Background(), `SELECT details FROM audit_log WHERE thing_id = $1`, o.Items[1].ID).Scan(&details); err != nil {
		t.Fatal(err)
	}
	wantDetails := map[string]any{"quantity": map[string]any{"from": 2.0, "to": 1.0}, "reason": map[string]any{"from": nil, "to": "One was spilt"}}
	if !reflect.DeepEqual(details, wantDetails) {
		t.Errorf("the log of one of 2: %v", details)
	}
	// The last one, as many as it has: cancelled whole.
	c.as(c.sara, "POST", part, map[string]any{"reason": "Both spilt", "quantity": 1}, 200).decode(&after)
	if it := after.Items[1]; it.State != "cancelled" || it.Quantity != 1 || *it.CancelReason != "Both spilt" || after.TotalCents != 0 {
		t.Errorf("the last one cancelled: %+v", after)
	}

	// A visit paid, or closed unpaid, keeps its bill.
	var o2 service.Order
	c.as(c.dawit, "POST", "/tables/"+c.table[3].String()+"/orders", order(line(c.tibs, 1, nil)), 201).decode(&o2)
	if _, err := c.db.Exec(context.Background(),
		`UPDATE table_visits SET state = 'closed_unpaid', closed_at = now(), closed_by = $2 WHERE id = $1`,
		*o2.VisitID, c.sara.StaffID); err != nil {
		t.Fatal(err)
	}
	closed := "/order-items/" + o2.Items[0].ID.String() + "/cancel"
	if a := c.send(c.sara, nil, "POST", closed, map[string]any{"reason": "Late"}); a.status != 409 || a.code() != "visit_already_settled" {
		t.Errorf("cancelling on a closed visit: %d %s", a.status, a.body)
	}
}

// --- What a guest's phone may see and do (point 15) -------------------------------------------

func TestWhatAPhoneSees(t *testing.T) {
	c := newCafe(t)
	early, _ := c.join(nil, c.sticker[1])
	p, _ := c.join(nil, c.sticker[1])
	mine := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	// Another phone at the table sees p's order before a waiter confirms
	// it (the website's handoff, C5), as not its own.
	if view := c.visitOf(early); len(view.Orders) != 1 || view.Orders[0].Mine || view.Visit != nil {
		t.Errorf("another phone before the visit: %+v", view)
	}
	c.as(c.dawit, "POST", "/orders/"+mine.ID.String()+"/confirm", map[string]any{}, 200)
	// It reaches the visit by opening the sticker again.
	if view := c.visitOf(early); view.Visit != nil {
		t.Errorf("a phone that did not open the sticker again sees the visit: %+v", view)
	}
	_, again := c.join(early, c.sticker[1])
	if again.Visit == nil || len(again.Orders) != 1 || again.Orders[0].Mine {
		t.Errorf("after opening the sticker again: %+v", again)
	}
	// Opening it again keeps the phone's code.
	same, _ := c.join(p, c.sticker[1])
	if same.cookie.Value != p.cookie.Value {
		t.Error("a phone whose code holds got a new one")
	}

	// A phone at another table sees nothing of this one.
	other, _ := c.join(nil, c.sticker[2])
	if view := c.visitOf(other); len(view.Orders) != 0 || view.Visit != nil || view.Table.Number != 2 {
		t.Errorf("a phone at table 2: %+v", view)
	}

	// With no cookie, or one that is not a code: 401. From another site: 403.
	if a := c.send(nil, nil, "GET", "/guest/visit", nil); a.status != 401 {
		t.Errorf("no cookie: %d", a.status)
	}
	if a := c.send(nil, &phone{cookie: &http.Cookie{Name: "goomcafe_guest", Value: "guessed"}}, "GET", "/guest/visit", nil); a.status != 401 {
		t.Errorf("a guessed code: %d", a.status)
	}
	req := httptest.NewRequest("GET", "/api/v1/guest/visit", nil)
	req.AddCookie(p.cookie)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rr := httptest.NewRecorder()
	c.handler(nil).ServeHTTP(rr, req)
	if rr.Code != 403 {
		t.Errorf("from another site: %d", rr.Code)
	}

	// A sticker that is replaced cuts its phones off; the new one opens the
	// table again.
	c.exec(`UPDATE tables SET sticker_code = 'replacedsticker1' WHERE id = $1`, c.table[1])
	c.guest(p, "GET", "/guest/visit", nil, 401)
	c.guest(p, "POST", "/guest/tables/"+c.sticker[1]+"/join", nil, 404)
	if _, view := c.join(p, "replacedsticker1"); view.Visit == nil {
		t.Errorf("the new sticker: %+v", view)
	}
	// A code lasts a day from the last time its phone opened a sticker.
	c.clock.Advance(24*time.Hour + time.Second)
	c.guest(p, "GET", "/guest/visit", nil, 401)
	if fresh, _ := c.join(p, "replacedsticker1"); fresh.cookie.Value == p.cookie.Value {
		t.Error("a code that ended was kept")
	}
	// A sticker of a table switched off opens nothing.
	c.exec(`UPDATE tables SET active = false WHERE id = $1`, c.table[2])
	c.guest(nil, "POST", "/guest/tables/"+c.sticker[2]+"/join", nil, 404)
}

// A phone whose visit is over opens the sticker again before it orders.
func TestAPhoneWhoseVisitIsOver(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	sent := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.as(c.dawit, "POST", "/orders/"+sent.ID.String()+"/confirm", map[string]any{}, 200)
	// Payments (phase B4) close a visit; here the database does.
	c.exec(`UPDATE table_visits SET state = 'settled', closed_at = now()`)
	if a := c.send(nil, p, "POST", "/guest/orders", order(line(c.tibs, 1, nil))); a.status != 409 || a.code() != "visit_not_open" {
		t.Errorf("ordering after the visit: %d %s", a.status, a.body)
	}
	// It still sees its visit, paid.
	if view := c.visitOf(p); view.Visit == nil || view.Visit.State != "settled" || len(view.Orders) != 1 {
		t.Errorf("the phone after its visit: %+v", view)
	}
	// Opening the sticker again leaves the paid visit behind.
	_, view := c.join(p, c.sticker[1])
	if view.Visit != nil || len(view.Orders) != 0 {
		t.Errorf("after opening the sticker again: %+v", view)
	}
	c.sendOrder(p, order(line(c.tibs, 1, nil)))
}

// A phone that sends too much is slowed down, and so is a table.
func TestOrdersAreLimited(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	for range 6 {
		c.sendOrder(p, order(line(c.tibs, 1, nil)))
	}
	a := c.send(nil, p, "POST", "/guest/orders", order(line(c.tibs, 1, nil)))
	if a.status != 429 || a.code() != "too_many" || a.header.Get("Retry-After") == "" {
		t.Errorf("the seventh order in a minute: %d %s", a.status, a.body)
	}
	// Sending the same order again is not a new one, and is not limited.
	c.clock.Advance(10 * time.Second)
	last := order(line(c.tibs, 1, nil))
	c.guest(p, "POST", "/guest/orders", last, 201)
	c.guest(p, "POST", "/guest/orders", last, 200)

	// Many phones at one table: the table's limit.
	c.clock.Advance(time.Hour)
	sent := 0
	for range 30 {
		q, _ := c.join(nil, c.sticker[2])
		if c.send(nil, q, "POST", "/guest/orders", order(line(c.tibs, 1, nil))).status == 201 {
			sent++
		}
	}
	if sent != 20 {
		t.Errorf("%d orders from table 2 in a moment, want 20", sent)
	}
}

// The phone's open line brings the events of its visit.
func TestAPhonesLine(t *testing.T) {
	c := newCafe(t)
	ctx, cancel := context.WithCancel(context.Background())
	running := make(chan struct{})
	go func() { _ = c.hub.Run(ctx); close(running) }()
	t.Cleanup(func() { cancel(); <-running })

	p, _ := c.join(nil, c.sticker[1])
	srv := httptest.NewServer(c.handler(nil))
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/guest/events", nil)
	req.AddCookie(p.cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("the phone's line: %d", res.StatusCode)
	}
	lines := make(chan string, 100)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := res.Body.Read(buf)
			if n > 0 {
				lines <- string(buf[:n])
			}
			if err != nil {
				close(lines)
				return
			}
		}
	}()
	// seen is everything the line brought so far.
	seen := ""
	waitFor := func(text string) {
		t.Helper()
		timeout := time.After(10 * time.Second)
		for !strings.Contains(seen, text) {
			select {
			case s, ok := <-lines:
				if !ok {
					t.Fatalf("the line ended before %q: %s", text, seen)
				}
				seen += s
			case <-timeout:
				t.Fatalf("no %q on the line: %s", text, seen)
			}
		}
	}
	waitFor("event: ready")
	sent := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	waitFor("event: order.sent")
	waitFor(`"order_id":"` + sent.ID.String() + `"`)
	c.as(c.dawit, "POST", "/orders/"+sent.ID.String()+"/confirm", map[string]any{}, 200)
	waitFor("event: order.confirmed")
}

func TestTablesPayingTogetherSeeEachOthersOrders(t *testing.T) {
	c := newCafe(t)
	one, _ := c.join(nil, c.sticker[1])
	two, _ := c.join(nil, c.sticker[2])
	first := c.sendOrder(one, order(line(c.tibs, 1, nil)))
	second := c.sendOrder(two, order(line(c.macchiato, 2, &c.small)))
	c.as(c.dawit, "POST", "/orders/"+first.ID.String()+"/confirm", map[string]any{}, 200)
	c.as(c.dawit, "POST", "/orders/"+second.ID.String()+"/confirm", map[string]any{}, 200)
	if a := c.guest(one, "GET", "/guest/visit", nil, 200); !strings.Contains(string(a.body), `"together_orders":[]`) {
		t.Errorf("paying alone: %s", a.body)
	}

	var visitOne, visitTwo uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT id FROM table_visits WHERE table_id = $1`, c.table[1]).Scan(&visitOne); err != nil {
		t.Fatal(err)
	}
	if err := c.db.QueryRow(context.Background(), `SELECT id FROM table_visits WHERE table_id = $1`, c.table[2]).Scan(&visitTwo); err != nil {
		t.Fatal(err)
	}
	group := uuid.New()
	c.exec(`INSERT INTO pay_groups (id, branch_id, made_by, made_at) VALUES ($1, $2, $3, $4)`, group, c.bole, c.dawit.StaffID, c.clock.Now())
	c.exec(`INSERT INTO pay_group_visits (pay_group_id, branch_id, visit_id, position) VALUES ($1, $2, $3, 0), ($1, $2, $4, 1)`,
		group, c.bole, visitOne, visitTwo)

	seen := c.visitOf(one)
	if len(seen.Orders) != 1 || len(seen.TogetherOrders) != 1 || seen.TogetherOrders[0].ID != second.ID || seen.TogetherOrders[0].Mine {
		t.Errorf("table 1, paying with table 2: %+v", seen)
	}
	if seen.TotalCents != 48000 {
		t.Errorf("table 1's total counts table 2's orders: %d", seen.TotalCents)
	}
	if seen := c.visitOf(two); len(seen.TogetherOrders) != 1 || seen.TogetherOrders[0].ID != first.ID {
		t.Errorf("table 2, paying with table 1: %+v", seen.TogetherOrders)
	}

	// Undone, the tables pay alone again.
	c.exec(`UPDATE pay_groups SET state = 'undone', undone_by = $2, undone_at = $3 WHERE id = $1`, group, c.dawit.StaffID, c.clock.Now())
	if seen := c.visitOf(one); len(seen.TogetherOrders) != 0 {
		t.Errorf("after the group was undone: %+v", seen.TogetherOrders)
	}
}
