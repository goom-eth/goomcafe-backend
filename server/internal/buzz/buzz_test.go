package buzz_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/buzz"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/logx"
)

// --- The cafe -----------------------------------------------------------------------

// phones stands in for the relay: it remembers what reached each token.
type phones struct {
	mu   sync.Mutex
	got  []string // "token: text"
	data []map[string]string
	down bool
	gone map[string]bool // tokens Google no longer knows
}

func (p *phones) Send(_ context.Context, token, text string, data map[string]string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		return errors.New("the relay answered 503")
	}
	if p.gone[token] {
		return buzz.ErrTokenGone
	}
	p.got = append(p.got, token+": "+text)
	p.data = append(p.data, data)
	return nil
}

// takeData returns the data of what reached the phones since the last call.
func (p *phones) takeData() []map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.data
	p.data = nil
	return out
}

// take returns what reached the phones since the last call.
func (p *phones) take() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.got
	p.got = nil
	return out
}

// cafe is Bole in service: tables 1 to 4, an open shift that gives 1 to
// Dawit (setting: important, the default), 2 to Abel (all) and 3 to Liya
// (silent); 4 has no waiter; Abel helps at 1. Yonas is a waiter with no
// table today. Each waiter's phone has a token but Liya's.
type cafe struct {
	t      *testing.T
	db     *db.DB
	clock  *clock.Fake
	phones *phones
	buzz   *buzz.Buzzes
	events *events.Log

	bole                     uuid.UUID
	sara                     *actor.Actor
	dawit, abel, liya, yonas *actor.Actor
	table                    map[int]uuid.UUID
	visit                    uuid.UUID // table 2's
	dawitPhone, abelPhone    uuid.UUID
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	database := dbtest.New(t)
	clk := clock.NewFake(time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC))
	p := &phones{}
	c := &cafe{
		t: t, db: database, clock: clk, phones: p, events: events.New(clk),
		buzz: buzz.New(database, p, slog.New(slog.DiscardHandler), clk),
		bole: uuid.New(), table: map[int]uuid.UUID{},
	}
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, c.bole)
	person := func(role actor.Role, name, login, setting string) *actor.Actor {
		a := &actor.Actor{StaffID: uuid.New(), Role: role, BranchID: c.bole}
		c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash, on_shift) VALUES ($1, $2, $3, $4, $5, 'x', true)`,
			a.StaffID, c.bole, string(role), name, login)
		if setting != "" {
			c.exec(`INSERT INTO buzz_settings (staff_id, setting) VALUES ($1, $2)`, a.StaffID, setting)
		}
		return a
	}
	c.sara = person(actor.RoleManager, "Sara Haile", "M01", "")
	c.dawit = person(actor.RoleWaiter, "Dawit Bekele", "1042", "")
	c.abel = person(actor.RoleWaiter, "Abel Girma", "1043", "all")
	c.liya = person(actor.RoleWaiter, "Liya Mesfin", "1044", "silent")
	c.yonas = person(actor.RoleWaiter, "Yonas Kebede", "1045", "all")
	phone := func(a *actor.Actor, token string) uuid.UUID {
		id := uuid.New()
		var tok *string
		if token != "" {
			tok = &token
		}
		c.exec(`INSERT INTO staff_devices (id, staff_id, phone_id, push_token, last_seen_at) VALUES ($1, $2, $3, $4, $5)`,
			id, a.StaffID, "phone-"+id.String(), tok, clk.Now())
		a.DeviceID = id
		return id
	}
	c.dawitPhone = phone(c.dawit, "tok-dawit")
	c.abelPhone = phone(c.abel, "tok-abel")
	phone(c.liya, "")
	phone(c.yonas, "tok-yonas")

	area := uuid.New()
	c.exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $2, 'Hall')`, area, c.bole)
	for n := 1; n <= 4; n++ {
		c.table[n] = uuid.New()
		c.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES ($1, $2, $3, $4, $5)`,
			c.table[n], c.bole, area, n, fmt.Sprintf("sticker-%d-%s", n, c.table[n]))
	}
	shift := uuid.New()
	c.exec(`INSERT INTO shifts (id, branch_id, name, state, opened_at) VALUES ($1, $2, 'Saturday', 'open', $3)`, shift, c.bole, clk.Now())
	for n, w := range map[int]*actor.Actor{1: c.dawit, 2: c.abel, 3: c.liya} {
		c.exec(`INSERT INTO shift_assignments (shift_id, branch_id, table_id, staff_id) VALUES ($1, $2, $3, $4)`, shift, c.bole, c.table[n], w.StaffID)
	}
	c.exec(`INSERT INTO shift_helpers (shift_id, branch_id, table_id, staff_id) VALUES ($1, $2, $3, $4)`, shift, c.bole, c.table[1], c.abel.StaffID)
	c.visit = uuid.New()
	c.exec(`INSERT INTO table_visits (id, branch_id, table_id, state, opened_at, opened_by) VALUES ($1, $2, $3, 'open', $4, $5)`,
		c.visit, c.bole, c.table[2], clk.Now(), c.abel.StaffID)
	return c
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

// waiterOf is the table's waiter in the open shift, or nil.
func (c *cafe) waiterOf(n int) *uuid.UUID {
	switch n {
	case 1:
		return &c.dawit.StaffID
	case 2:
		return &c.abel.StaffID
	case 3:
		return &c.liya.StaffID
	}
	return nil
}

// visitOf is the table's open visit: table 2 has one.
func (c *cafe) visitOf(n int) *uuid.UUID {
	if n == 2 {
		return &c.visit
	}
	return nil
}

// happen records the event of a request at a table, as live service does:
// a call or "bill please" ("call", "bill"), or a guest's order ("order").
// It returns the request.
func (c *cafe) happen(kind string, n int, request uuid.UUID) uuid.UUID {
	c.t.Helper()
	return c.happenAs(kind, n, request, "")
}

// happenAs is happen, with what the waiter app is told of it (empty:
// changed).
func (c *cafe) happenAs(kind string, n int, request uuid.UUID, told events.WaiterKind) uuid.UUID {
	c.t.Helper()
	ctx := context.Background()
	err := c.db.InTx(ctx, func(tx db.Tx) error {
		visit := c.visitOf(n)
		e := events.Event{Kind: kind, BranchID: c.bole, TableID: c.table[n], RequestID: request, WaiterKind: told}
		if visit != nil {
			e.VisitID = *visit
		}
		return c.events.Record(ctx, tx, e)
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return request
}

// request makes a request at table n: a call, "bill please", or a guest's
// order, with the order.
func (c *cafe) request(kind string, n int) uuid.UUID {
	c.t.Helper()
	var order *uuid.UUID
	if kind == "order" {
		phone, o := uuid.New(), uuid.New()
		c.exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
			SELECT $1, $2, branch_id, id, sticker_code, $4, $5 FROM tables WHERE id = $3`,
			phone, "code-"+phone.String(), c.table[n], c.visitOf(n), c.clock.Now())
		c.exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, guest_device_id, state, sent_at)
			VALUES ($1, $2, $3, $4, 'guest', $5, $6, 'waiting', $7)`, o, c.bole, c.table[n], c.visitOf(n), uuid.New(), phone, c.clock.Now())
		order = &o
	} else {
		// A table has one open call and one open "bill please": the
		// earlier one was handled.
		c.exec(`UPDATE requests SET state = 'ended', ended_at = $3, end_reason = 'handled'
			WHERE table_id = $1 AND kind = $2 AND state <> 'ended'`, c.table[n], kind, c.clock.Now())
	}
	id := uuid.New()
	c.exec(`INSERT INTO requests (id, branch_id, table_id, visit_id, kind, order_id, waiter_id, opened_at, last_tap_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)`, id, c.bole, c.table[n], c.visitOf(n), kind, order, c.waiterOf(n), c.clock.Now())
	return id
}

func (c *cafe) run() {
	c.t.Helper()
	if err := c.buzz.Run(context.Background()); err != nil {
		c.t.Fatal(err)
	}
}

// made is every buzz made, as "login: text", by event, then by login.
func (c *cafe) made() []string {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(),
		`SELECT s.login || ': ' || b.text FROM buzzes b JOIN staff s ON s.id = b.staff_id ORDER BY b.event_id, s.login`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// outcomes is how the buzzes ended, in order.
func (c *cafe) outcomes() []string {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(), `SELECT coalesce(outcome, 'waiting') FROM buzzes ORDER BY id`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// --- What buzzes whom -------------------------------------------------------------------

// Each setting, for each kind of thing: important buzzes a table's first
// order and "bill please"; all buzzes everything; silent buzzes nothing but
// a third tap, which buzzes every waiter of the shift.
func TestEachSetting(t *testing.T) {
	c := newCafe(t)
	c.happen("order.sent", 1, c.request("order", 1)) // Dawit: the table's first order
	c.happen("order.sent", 2, c.request("order", 2)) // Abel: a later order, the visit is open
	c.happen("request.opened", 3, c.request("bill", 3))
	call := c.request("call", 1)
	c.happen("request.opened", 1, call)
	c.happen("request.tapped", 1, call)
	c.happen("request.opened", 2, c.request("call", 2))
	c.happen("order.sent", 4, c.request("order", 4)) // no waiter: the shift's waiters
	c.happen("request.alert", 3, c.request("call", 3))
	// Events that never buzz.
	c.happen("order.confirmed", 1, uuid.Nil)
	c.happen("request.ended", 1, call)
	c.run()

	want := []string{
		"1042: Table 1: new order",
		"1043: Table 2: new order",
		"1043: Table 2: calling",
		"1042: Table 4: new order",
		"1043: Table 4: new order",
		"1042: Table 3: third call",
		"1043: Table 3: third call",
		"1044: Table 3: third call",
	}
	if got := c.made(); !reflect.DeepEqual(got, want) {
		t.Errorf("the buzzes:\n got %q\nwant %q", got, want)
	}

	// Reading again makes nothing twice.
	c.run()
	if got := c.made(); len(got) != len(want) {
		t.Errorf("a second run made %d buzzes", len(got)-len(want))
	}

	// The setting counts from the next event; a waiter switched off is not
	// buzzed.
	c.exec(`UPDATE buzz_settings SET setting = 'silent' WHERE staff_id = $1`, c.abel.StaffID)
	c.exec(`INSERT INTO buzz_settings (staff_id, setting) VALUES ($1, 'all')`, c.dawit.StaffID)
	c.exec(`UPDATE staff SET active = false WHERE id = $1`, c.liya.StaffID)
	c.happen("request.opened", 2, c.request("call", 2))
	c.happen("request.opened", 1, c.request("call", 1))
	c.happen("request.alert", 3, c.request("call", 3))
	c.run()
	want = append(want, "1042: Table 1: calling", "1042: Table 3: third call", "1043: Table 3: third call")
	if got := c.made(); !reflect.DeepEqual(got, want) {
		t.Errorf("after the changes:\n got %q\nwant %q", got, want)
	}
}

// With no shift open, a table has no waiter, and every waiter of the branch
// is buzzed by their setting.
func TestNoShiftOpen(t *testing.T) {
	c := newCafe(t)
	c.exec(`UPDATE shifts SET state = 'closed', closed_at = $1`, c.clock.Now())
	c.happen("request.opened", 4, c.request("bill", 4))
	c.run()
	want := []string{"1042: Table 4: bill please", "1043: Table 4: bill please", "1045: Table 4: bill please"}
	if got := c.made(); !reflect.DeepEqual(got, want) {
		t.Errorf("the buzzes: %q", got)
	}
}

// A waiter who is not ready for their shift is not buzzed, not even by a
// third tap. Their screens still change: the open line tells them.
func TestOffShift(t *testing.T) {
	c := newCafe(t)
	c.exec(`UPDATE staff SET on_shift = false WHERE id = $1`, c.dawit.StaffID)
	c.happen("order.sent", 1, c.request("order", 1))
	c.happen("request.alert", 3, c.request("call", 3))
	c.run()
	want := []string{"1043: Table 3: third call", "1044: Table 3: third call"}
	if got := c.made(); !reflect.DeepEqual(got, want) {
		t.Errorf("the buzzes: %q", got)
	}
}

// --- One a minute ---------------------------------------------------------------------------

// A person gets one buzz a minute at most: the first at once; the later ones
// of the minute together, at its end.
func TestOneBuzzAMinute(t *testing.T) {
	c := newCafe(t)
	call := c.request("call", 2)
	c.happen("request.opened", 2, call)
	c.run()
	if got := c.phones.take(); !reflect.DeepEqual(got, []string{"tok-abel: Table 2: calling"}) {
		t.Fatalf("the first buzz: %q", got)
	}

	c.clock.Advance(10 * time.Second)
	c.happen("request.tapped", 2, call)
	c.happen("order.sent", 2, c.request("order", 2))
	c.run()
	c.clock.Advance(49 * time.Second)
	c.run()
	if got := c.phones.take(); len(got) != 0 {
		t.Fatalf("inside the minute: %q", got)
	}
	c.clock.Advance(time.Second)
	c.run()
	if got := c.phones.take(); !reflect.DeepEqual(got, []string{"tok-abel: 2 new things"}) {
		t.Fatalf("at the end of the minute: %q", got)
	}

	// The next waits for the minute after that one; one alone says itself.
	c.clock.Advance(20 * time.Second)
	c.happen("request.tapped", 2, call)
	c.run()
	c.clock.Advance(39 * time.Second)
	c.run()
	if got := c.phones.take(); len(got) != 0 {
		t.Fatalf("inside the second minute: %q", got)
	}
	c.clock.Advance(time.Second)
	c.run()
	if got := c.phones.take(); !reflect.DeepEqual(got, []string{"tok-abel: Table 2: calling again"}) {
		t.Fatalf("at the end of the second minute: %q", got)
	}

	// Each person has their own minute.
	c.happen("request.opened", 1, c.request("bill", 1))
	c.run()
	if got := c.phones.take(); !reflect.DeepEqual(got, []string{"tok-dawit: Table 1: bill please"}) {
		t.Errorf("Dawit's first: %q", got)
	}
}

// What a buzz tells the app besides its text (GOO-39): the event's number
// and the app's kind of it, as the open line sends them, its table, and how
// many buzzes it stands for. An event the open line does not buzz for sends
// the text alone.
func TestWhatTheAppIsTold(t *testing.T) {
	c := newCafe(t)
	bill := c.request("bill", 2)
	c.happenAs("request.opened", 2, bill, events.BillPlease)
	c.run()
	c.phones.take()
	got := c.phones.takeData()
	if len(got) != 1 || got[0]["kind"] != "bill_please" || got[0]["table_id"] != c.table[2].String() ||
		got[0]["table_name"] != "T2" || got[0]["count"] != "1" || got[0]["event_id"] == "" || len(got[0]) != 5 {
		t.Fatalf("the first buzz's data: %v", got)
	}
	first := got[0]["event_id"]

	// A minute's buzzes, as one: how many, and the last one's event.
	c.clock.Advance(10 * time.Second)
	c.happenAs("request.tapped", 2, bill, events.Called)
	c.happenAs("request.opened", 2, c.request("call", 2), events.Called)
	c.run()
	c.clock.Advance(50 * time.Second)
	c.run()
	if text := c.phones.take(); !reflect.DeepEqual(text, []string{"tok-abel: 2 new things"}) {
		t.Fatalf("the minute's buzz: %q", text)
	}
	got = c.phones.takeData()
	if len(got) != 1 || got[0]["kind"] != "called" || got[0]["count"] != "2" || got[0]["event_id"] == first {
		t.Errorf("the minute's data: %v (the first was event %s)", got, first)
	}

	// Recorded as "changed" on the open line: the text alone.
	c.clock.Advance(time.Minute)
	c.happen("request.tapped", 2, bill)
	c.run()
	if text, data := c.phones.take(), c.phones.takeData(); len(text) != 1 || len(data) != 1 || data[0] != nil {
		t.Errorf("an event the open line calls changed: %q %v", text, data)
	}
}

// What cannot go: a phone with no token; a relay that is down; a buzz
// whose moment has passed.
func TestWhenABuzzCannotGo(t *testing.T) {
	c := newCafe(t)
	c.exec(`UPDATE buzz_settings SET setting = 'important' WHERE staff_id = $1`, c.liya.StaffID)
	c.happen("request.opened", 3, c.request("bill", 3))
	c.phones.down = true
	c.happen("request.opened", 2, c.request("bill", 2))
	c.run()
	if got := c.outcomes(); !reflect.DeepEqual(got, []string{"no_phone", "failed"}) {
		t.Errorf("no phone, and the relay down: %v", got)
	}

	// A failed buzz counts for the minute; then the relay is back, but the
	// server was stopped for three minutes: what waited is too old.
	c.phones.down = false
	c.clock.Advance(30 * time.Second)
	c.happen("request.opened", 2, c.request("call", 2))
	c.run()
	if got := c.phones.take(); len(got) != 0 {
		t.Errorf("inside the failed buzz's minute: %q", got)
	}
	c.clock.Advance(3 * time.Minute)
	c.run()
	if got := c.outcomes(); !reflect.DeepEqual(got, []string{"no_phone", "failed", "late"}) {
		t.Errorf("after the stop: %v", got)
	}
	if got := c.phones.take(); len(got) != 0 {
		t.Errorf("a late buzz was sent: %q", got)
	}

	// A late buzz does not count for the minute: the next goes at once.
	c.happen("request.opened", 2, c.request("call", 2))
	c.run()
	if got := c.phones.take(); !reflect.DeepEqual(got, []string{"tok-abel: Table 2: calling"}) {
		t.Errorf("after a late one: %q", got)
	}
}

// A token Google no longer knows (the relay's 410) is dropped: the next
// buzzes find no phone, until the app gives its token again.
func TestATokenGoogleDropped(t *testing.T) {
	c := newCafe(t)
	c.phones.gone = map[string]bool{"tok-abel": true}
	c.happen("request.opened", 2, c.request("bill", 2))
	c.run()
	if got := c.outcomes(); !reflect.DeepEqual(got, []string{"failed"}) {
		t.Errorf("to a dropped token: %v", got)
	}
	var tok *string
	if err := c.db.QueryRow(context.Background(), `SELECT push_token FROM staff_devices WHERE id = $1`, c.abelPhone).Scan(&tok); err != nil {
		t.Fatal(err)
	}
	if tok != nil {
		t.Errorf("Abel's phone keeps the dropped token %q", *tok)
	}

	c.clock.Advance(61 * time.Second)
	c.happen("request.opened", 2, c.request("call", 2))
	c.run()
	if got := c.outcomes(); !reflect.DeepEqual(got, []string{"failed", "no_phone"}) {
		t.Errorf("after the token was dropped: %v", got)
	}

	// The app signs in again and gives its new token.
	if a := c.do(c.abel, "PUT", "/me/push-token", map[string]string{"token": "tok-abel-2"}); a.status != 204 {
		t.Fatalf("PUT: %d %s", a.status, a.body)
	}
	c.clock.Advance(61 * time.Second)
	c.happen("request.opened", 2, c.request("call", 2))
	c.run()
	if got := c.phones.take(); len(got) != 1 || !strings.HasPrefix(got[0], "tok-abel-2: ") {
		t.Errorf("to the new token: %q", got)
	}
}

// --- The routes ---------------------------------------------------------------------------------

type answer struct {
	status int
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

func (c *cafe) do(who *actor.Actor, method, path string, body any) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	c.buzz.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)))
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
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{rr.Code, rr.Body.Bytes()}
}

func TestTheSetting(t *testing.T) {
	c := newCafe(t)
	setting := func(who *actor.Actor) string {
		t.Helper()
		a := c.do(who, "GET", "/me/buzz", nil)
		var s buzz.Setting
		if err := json.Unmarshal(a.body, &s); a.status != 200 || err != nil {
			t.Fatalf("GET /me/buzz: %d %s", a.status, a.body)
		}
		return s.Setting
	}
	if got := setting(c.dawit); got != "important" {
		t.Errorf("the default: %s", got)
	}
	if a := c.do(c.dawit, "PUT", "/me/buzz", map[string]string{"setting": "all"}); a.status != 204 {
		t.Fatalf("PUT: %d %s", a.status, a.body)
	}
	if got := setting(c.dawit); got != "all" {
		t.Errorf("after PUT: %s", got)
	}
	if a := c.do(c.dawit, "PUT", "/me/buzz", map[string]string{"setting": "loud"}); a.status != 400 || a.code() != "bad_request" {
		t.Errorf("a setting that does not exist: %d %s", a.status, a.body)
	}
	if a := c.do(nil, "GET", "/me/buzz", nil); a.status != 401 {
		t.Errorf("with no login: %d", a.status)
	}
}

// "Ready for my shift" is kept with the waiter (GOO-163).
func TestReadyForMyShift(t *testing.T) {
	c := newCafe(t)
	onShift := func() bool {
		t.Helper()
		var on bool
		if err := c.db.QueryRow(context.Background(), `SELECT on_shift FROM staff WHERE id = $1`, c.dawit.StaffID).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}
	// (The cafe's waiters start on shift; a new waiter starts off:
	// TestAWaiterSignsIn.)
	for _, want := range []bool{false, true} {
		if a := c.do(c.dawit, "PUT", "/me/shift", map[string]bool{"on_shift": want}); a.status != 204 {
			t.Fatalf("PUT %v: %d %s", want, a.status, a.body)
		}
		if got := onShift(); got != want {
			t.Errorf("on shift %v, want %v", got, want)
		}
	}
	if a := c.do(c.dawit, "PUT", "/me/shift", map[string]any{}); a.status != 400 || a.code() != "bad_request" {
		t.Errorf("no on_shift: %d %s", a.status, a.body)
	}
}

func TestThePushToken(t *testing.T) {
	c := newCafe(t)
	tokenOf := func(device uuid.UUID) *string {
		t.Helper()
		var tok *string
		if err := c.db.QueryRow(context.Background(), `SELECT push_token FROM staff_devices WHERE id = $1`, device).Scan(&tok); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	if a := c.do(c.dawit, "PUT", "/me/push-token", map[string]string{"token": "tok-new"}); a.status != 204 {
		t.Fatalf("PUT: %d %s", a.status, a.body)
	}
	if got := tokenOf(c.dawitPhone); got == nil || *got != "tok-new" {
		t.Errorf("the token: %v", got)
	}

	// A login with no phone has no token to give.
	if a := c.do(c.sara, "PUT", "/me/push-token", map[string]string{"token": "tok-sara"}); a.status != 403 {
		t.Errorf("a manager: %d", a.status)
	}
	for _, bad := range []string{"", strings.Repeat("x", 4097)} {
		if a := c.do(c.dawit, "PUT", "/me/push-token", map[string]string{"token": bad}); a.status != 422 {
			t.Errorf("a token of %d characters: %d", len(bad), a.status)
		}
	}

	// The same app, joined again as Abel's phone: the old row gives it up.
	if a := c.do(c.abel, "PUT", "/me/push-token", map[string]string{"token": "tok-new"}); a.status != 204 {
		t.Fatalf("PUT as Abel: %d", a.status)
	}
	if got := tokenOf(c.dawitPhone); got != nil {
		t.Errorf("Dawit's old row keeps %q", *got)
	}

	// A phone removed after the login was checked.
	c.exec(`UPDATE staff_devices SET removed_at = $1, removed_by = $2 WHERE id = $3`, c.clock.Now(), c.sara.StaffID, c.abelPhone)
	if a := c.do(c.abel, "PUT", "/me/push-token", map[string]string{"token": "tok-other"}); a.status != 403 || a.code() != apierr.CodeForbidden {
		t.Errorf("a removed phone: %d %s", a.status, a.body)
	}
}

// --- The relay ---------------------------------------------------------------------------------------

func TestTheRelay(t *testing.T) {
	const key = "a-buzz-key-of-thirty-two-letters"
	var got struct {
		path, auth string
		body       map[string]any
	}
	status := http.StatusAccepted
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.auth = r.Method+" "+r.URL.Path, r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		got.body = nil
		_ = json.Unmarshal(raw, &got.body)
		w.WriteHeader(status)
	}))
	defer srv.Close()

	stored := logx.Secret(key)
	var storeErr error
	relay := buzz.NewRelay(srv.URL, func(context.Context) (logx.Secret, error) { return stored, storeErr })
	data := map[string]string{"event_id": "42", "kind": "called", "table_id": "t-2", "table_name": "T2", "count": "1"}
	if err := relay.Send(context.Background(), "tok-abel", "Table 2: calling", data); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"token": "tok-abel", "text": "Table 2: calling",
		"data": map[string]any{"event_id": "42", "kind": "called", "table_id": "t-2", "table_name": "T2", "count": "1"}}
	if got.path != "POST /v1/buzzes" || got.auth != "Bearer "+key || !reflect.DeepEqual(got.body, want) {
		t.Errorf("the relay got %+v", got)
	}
	// With no data, none is sent: an older relay takes the buzz as before.
	if err := relay.Send(context.Background(), "tok-abel", "Table 2: calling", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.body["data"]; ok {
		t.Errorf("no data, but the relay got %+v", got.body)
	}

	// A key stored again is used from the next buzz.
	stored = key + "-new"
	if err := relay.Send(context.Background(), "tok-abel", "Table 2: calling", nil); err != nil || got.auth != "Bearer "+key+"-new" {
		t.Errorf("after a new key: err %v, sent with another key", err)
	}

	status = http.StatusGone
	if err := relay.Send(context.Background(), "tok-abel", "Table 2: calling", nil); !errors.Is(err, buzz.ErrTokenGone) {
		t.Errorf("410: %v, not ErrTokenGone", err)
	}

	status = http.StatusUnauthorized
	err := relay.Send(context.Background(), "tok-abel", "Table 2: calling", nil)
	if err == nil || strings.Contains(err.Error(), "tok-abel") || strings.Contains(err.Error(), key) {
		t.Errorf("a refusal: %v", err)
	}

	// No key stored: nothing is sent, and the error says how to store one.
	got.path, storeErr = "", errors.New("the key is not stored")
	err = relay.Send(context.Background(), "tok-abel", "Table 2: calling", nil)
	if err == nil || !strings.Contains(err.Error(), "goomcafe keys set buzz") || got.path != "" {
		t.Errorf("no key: err %v, the relay got %q", err, got.path)
	}
}

// --- Taking a buzz away (19 December 2026) ------------------------------------------------------------

// end ends a request, as live service does.
func (c *cafe) end(request uuid.UUID) {
	c.t.Helper()
	c.exec(`UPDATE requests SET state = 'ended', ended_at = $2, end_reason = 'handled' WHERE id = $1`, request, c.clock.Now())
}

// Once what it was about is done, a buzz leaves the phone: the app is told,
// once, with what is left at the table. Only an app that knows it.
func TestABuzzGoesWhenItIsDone(t *testing.T) {
	c := newCafe(t)
	if a := c.do(c.abel, "PUT", "/me/push-token", map[string]any{"token": "tok-abel", "clears": true}); a.status != 204 {
		t.Fatalf("PUT: %d %s", a.status, a.body)
	}
	quiet := func(what string) {
		t.Helper()
		c.run()
		if got := c.phones.takeData(); len(got) != 0 {
			t.Errorf("%s: %v", what, got)
		}
	}
	sent := c.request("order", 2)
	c.happenAs("order.sent", 2, sent, events.ExtraOrder)
	c.run()
	if got := c.phones.takeData(); len(got) != 1 || got[0]["kind"] != "extra_order" || got[0]["quiet"] != "" {
		t.Fatalf("the order: %v", got)
	}
	quiet("nothing new")
	c.clock.Advance(time.Minute)
	call := c.request("call", 2)
	c.happenAs("request.opened", 2, call, events.Called)
	c.run()
	c.phones.takeData()

	// The call is handled, the order still waits; then the order is confirmed.
	c.end(call)
	c.run()
	table := map[string]string{"kind": "done", "table_id": c.table[2].String(), "table_name": "T2", "left": "extra_order"}
	if got := c.phones.takeData(); len(got) != 1 || !reflect.DeepEqual(got[0], table) {
		t.Errorf("the call handled: %v, want %v", got, table)
	}
	quiet("told once")
	c.end(sent)
	c.run()
	delete(table, "left")
	if got := c.phones.takeData(); len(got) != 1 || !reflect.DeepEqual(got[0], table) {
		t.Errorf("the order confirmed: %v, want %v", got, table)
	}
	quiet("told once more")

	// A third call reaches every waiter. The others' apps are older ones:
	// they are not told, as they would show "done" as a buzz.
	c.clock.Advance(time.Minute)
	c.phones.take()
	third := c.request("call", 1)
	c.happenAs("request.alert", 1, third, events.ThirdCall)
	c.run()
	if got := c.phones.take(); len(got) < 2 {
		t.Fatalf("the third call: %q", got)
	}
	c.end(third)
	c.run()
	if got := c.phones.take(); !reflect.DeepEqual(got, []string{"tok-abel: done"}) {
		t.Errorf("the third call handled: %q", got)
	}
}

// After a minute's wait, an app that takes buzzes away gets one for each
// table, the first with the sound; what was done meanwhile is never sent.
func TestAMinutesBuzzesForEachTable(t *testing.T) {
	c := newCafe(t)
	c.exec(`UPDATE staff_devices SET push_clears = true WHERE id = $1`, c.abelPhone)
	c.exec(`UPDATE shift_assignments SET staff_id = $1`, c.abel.StaffID) // every table of the shift is Abel's
	c.happenAs("request.opened", 2, c.request("bill", 2), events.BillPlease)
	c.run()
	c.phones.take()
	c.phones.takeData()

	c.clock.Advance(10 * time.Second)
	gone := c.request("call", 3)
	c.happenAs("request.opened", 3, gone, events.Called)
	one := c.request("call", 1)
	c.happenAs("request.opened", 1, one, events.Called)
	c.happenAs("request.tapped", 1, one, events.Called)
	c.happenAs("order.sent", 2, c.request("order", 2), events.ExtraOrder)
	c.exec(`UPDATE requests SET waiter_id = $1`, c.abel.StaffID)
	c.run()
	c.end(gone)
	c.clock.Advance(50 * time.Second)
	c.run()
	got := c.phones.takeData()
	if len(got) != 2 || got[0]["table_name"] != "T2" || got[0]["kind"] != "extra_order" || got[0]["quiet"] != "" ||
		got[1]["table_name"] != "T1" || got[1]["quiet"] != "1" || got[0]["count"] != "1" || got[1]["count"] != "1" {
		t.Errorf("the minute's buzzes: %v", got)
	}
	if o := c.outcomes(); !reflect.DeepEqual(o, []string{"sent", "done", "sent", "sent", "sent"}) {
		t.Errorf("how they ended: %v", o)
	}
}
