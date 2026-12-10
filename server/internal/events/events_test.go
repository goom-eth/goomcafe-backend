package events_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
)

// cafe is two branches, their people and two guest phones, a hub that runs,
// and a server whose lines are opened as one of them: ?as=dawit.
type cafe struct {
	t      *testing.T
	db     *db.DB
	clock  *clock.Fake
	log    *events.Log
	hub    *events.Hub
	url    string
	bole   uuid.UUID
	piassa uuid.UUID
	who    map[string]events.Viewer
	// loggedOut makes every line's recheck fail.
	loggedOut atomic.Bool
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	database := dbtest.New(t)
	clk := clock.NewFake(time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC))
	c := &cafe{
		t: t, db: database, clock: clk, log: events.New(clk),
		hub:  events.NewHub(database, slog.New(slog.DiscardHandler), events.Options{Clock: clk, Beat: 50 * time.Millisecond}),
		bole: uuid.New(), piassa: uuid.New(),
	}
	if _, err := database.Exec(context.Background(), `INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa); err != nil {
		t.Fatal(err)
	}
	staff := func(role actor.Role, branch uuid.UUID) events.Viewer {
		return events.Staff(actor.Actor{StaffID: uuid.New(), Role: role, BranchID: branch})
	}
	c.who = map[string]events.Viewer{
		"owner":  staff(actor.RoleOwner, uuid.Nil),
		"sara":   staff(actor.RoleManager, c.bole),
		"meron":  staff(actor.RoleManager, c.piassa),
		"dawit":  staff(actor.RoleWaiter, c.bole),
		"abel":   staff(actor.RoleWaiter, c.bole),
		"hana":   staff(actor.RoleWaiter, c.piassa),
		"phone1": {GuestID: uuid.New(), BranchID: c.bole},
		"phone2": {GuestID: uuid.New(), BranchID: c.bole},
	}

	ctx, cancel := context.WithCancel(context.Background())
	running := make(chan struct{})
	go func() { _ = c.hub.Run(ctx); close(running) }()
	t.Cleanup(func() { cancel(); <-running })

	recheck := func(*http.Request) error {
		if c.loggedOut.Load() {
			return errors.New("the login ended")
		}
		return nil
	}
	srv := httptest.NewServer(httpx.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		v, ok := c.who[r.URL.Query().Get("as")]
		if !ok {
			return fmt.Errorf("nobody called %q", r.URL.Query().Get("as"))
		}
		return c.hub.Serve(w, r, v, recheck)
	}))
	t.Cleanup(srv.Close)
	c.url = srv.URL
	return c
}

// record writes one event in its own transaction, and returns its number.
func (c *cafe) record(e events.Event) int64 {
	c.t.Helper()
	ctx := context.Background()
	var id int64
	err := c.db.InTx(ctx, func(tx db.Tx) error {
		if err := c.log.Record(ctx, tx, e); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT max(id) FROM events`).Scan(&id)
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

// message is one block of the event stream.
type message struct {
	id      string
	event   string
	data    string
	comment string
}

type line struct {
	t    *testing.T
	body io.ReadCloser
	in   chan message
}

// open opens a line as who; lastID is sent as Last-Event-ID unless "".
func (c *cafe) open(who, lastID string) *line {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.url+"/?as="+who, nil)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		c.t.Fatalf("open as %s: %d %s", who, res.StatusCode, res.Header.Get("Content-Type"))
	}
	l := &line{t: c.t, body: res.Body, in: make(chan message, 1000)}
	go func() {
		defer close(l.in)
		r := bufio.NewReader(res.Body)
		var m message
		for {
			text, err := r.ReadString('\n')
			if err != nil {
				return
			}
			text = strings.TrimSuffix(text, "\n")
			switch {
			case text == "":
				if m != (message{}) {
					l.in <- m
				}
				m = message{}
			case strings.HasPrefix(text, ":"):
				m.comment = strings.TrimSpace(text[1:])
			default:
				k, v, _ := strings.Cut(text, ": ")
				switch k {
				case "id":
					m.id = v
				case "event":
					m.event = v
				case "data":
					m.data = v
				}
			}
		}
	}()
	c.t.Cleanup(func() { l.body.Close() })
	return l
}

// next is the next event, skipping the retry line and the comments.
func (l *line) next() message {
	l.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case m, ok := <-l.in:
			if !ok {
				l.t.Fatal("the line ended")
			}
			if m.event != "" {
				return m
			}
		case <-timeout:
			l.t.Fatal("no event came")
		}
	}
}

// ready reads the ready event and returns the number it gives.
func (l *line) ready() int64 {
	l.t.Helper()
	m := l.next()
	n, _ := strconv.ParseInt(m.id, 10, 64)
	if m.event != "ready" || m.data != fmt.Sprintf(`{"last_event_id":%d}`, n) {
		l.t.Fatalf("want ready, got %+v", m)
	}
	return n
}

// ids reads n events and returns their numbers.
func (l *line) ids(n int) []int64 {
	l.t.Helper()
	out := make([]int64, 0, n)
	for range n {
		m := l.next()
		id, err := strconv.ParseInt(m.id, 10, 64)
		if err != nil {
			l.t.Fatalf("an event with no number: %+v", m)
		}
		out = append(out, id)
	}
	return out
}

// quiet checks that no further event comes for a while.
func (l *line) quiet() {
	l.t.Helper()
	timeout := time.After(300 * time.Millisecond)
	for {
		select {
		case m, ok := <-l.in:
			if ok && m.event != "" {
				l.t.Errorf("an event too many: %+v", m)
			}
			if !ok {
				return
			}
		case <-timeout:
			return
		}
	}
}

// ended waits for the server to close the line.
func (l *line) ended() {
	l.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case _, ok := <-l.in:
			if !ok {
				return
			}
		case <-timeout:
			l.t.Fatal("the line is still open")
		}
	}
}

// The order test of rule 4: many writers at once, and no screen ever sees a
// number before a smaller one, nor misses one.
func TestEventsArriveInOrder(t *testing.T) {
	c := newCafe(t)
	sara := c.open("sara", "")
	sara.ready()

	const writers, each = 16, 25
	ctx := context.Background()
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range each {
				err := c.db.InTx(ctx, func(tx db.Tx) error {
					if err := c.log.Record(ctx, tx, events.Event{Kind: "order.sent", BranchID: c.bole}); err != nil {
						return err
					}
					// Commit a little later, while others wait for their turn.
					time.Sleep(time.Duration(rand.IntN(2000)) * time.Microsecond)
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()

	got := sara.ids(writers * each)
	var want []int64
	rows, err := c.db.Query(ctx, `SELECT id FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the line received %d events, the database holds %d; out of order or missing:\n%v\n%v", len(got), len(want), got, want)
	}
	sara.quiet()
}

// The drop test: a screen that drops during service, and comes back with
// its last number, ends with exactly what the database holds.
func TestADroppedScreenCatchesUp(t *testing.T) {
	c := newCafe(t)
	sara := c.open("sara", "")
	start := sara.ready()
	order := events.Event{Kind: "order.sent", BranchID: c.bole}
	first := []int64{c.record(order), c.record(order), c.record(order)}
	if got := sara.ids(3); !reflect.DeepEqual(got, first) {
		t.Fatalf("live: %v, want %v (after %d)", got, first, start)
	}
	sara.body.Close()

	// While the screen is away: Bole's events, and Piassa's, which are not
	// Sara's.
	var missed []int64
	for i := range 6 {
		if i%3 == 2 {
			c.record(events.Event{Kind: "order.sent", BranchID: c.piassa})
			continue
		}
		missed = append(missed, c.record(order))
	}
	newest := c.record(events.Event{Kind: "visit.opened", BranchID: c.piassa})

	back := c.open("sara", strconv.FormatInt(first[2], 10))
	if got := back.ids(len(missed)); !reflect.DeepEqual(got, missed) {
		t.Errorf("caught up %v, want %v", got, missed)
	}
	// ready is where the line is up to: at least what it caught up, at most
	// the newest event (the hub may not have sent Piassa's last one yet).
	if n := back.ready(); n < missed[len(missed)-1] || n > newest {
		t.Errorf("ready says %d, want from %d to %d", n, missed[len(missed)-1], newest)
	}
	// And the line goes on live.
	live := c.record(order)
	if got := back.ids(1); got[0] != live {
		t.Errorf("after catching up: %v, want %d", got, live)
	}
}

// Each screen receives its own part: waiters what is theirs, managers their
// branch, the owner everything, a guest phone its own; live and when
// catching up alike.
func TestEachScreenGetsItsPart(t *testing.T) {
	c := newCafe(t)
	names := []string{"owner", "sara", "meron", "dawit", "abel", "hana", "phone1", "phone2"}
	live := map[string]*line{}
	for _, n := range names {
		live[n] = c.open(n, "")
		live[n].ready()
	}
	table, order := uuid.New(), uuid.New()
	e1 := c.record(events.Event{Kind: "order.sent", BranchID: c.bole, TableID: table, OrderID: order,
		To: events.Audience{Waiters: []uuid.UUID{c.who["dawit"].StaffID}, Guests: []uuid.UUID{c.who["phone1"].GuestID}}})
	e2 := c.record(events.Event{Kind: "request.alert", BranchID: c.bole, TableID: table, To: events.Audience{AllWaiters: true}})
	e3 := c.record(events.Event{Kind: "request.opened", BranchID: c.piassa, To: events.Audience{AllWaiters: true}})
	e4 := c.record(events.Event{Kind: "menu.changed", BranchID: c.bole, To: events.Audience{AllGuests: true}})
	e5 := c.record(events.Event{Kind: "visit.bill", BranchID: c.bole})
	want := map[string][]int64{
		"owner":  {e1, e2, e3, e4, e5},
		"sara":   {e1, e2, e4, e5},
		"meron":  {e3},
		"dawit":  {e1, e2},
		"abel":   {e2},
		"hana":   {e3},
		"phone1": {e1, e4},
		"phone2": {e4},
	}
	for _, n := range names {
		if got := live[n].ids(len(want[n])); !reflect.DeepEqual(got, want[n]) {
			t.Errorf("%s received %v live, want %v", n, got, want[n])
		}
		live[n].quiet()

		back := c.open(n, "0")
		if got := back.ids(len(want[n])); !reflect.DeepEqual(got, want[n]) {
			t.Errorf("%s caught up %v, want %v", n, got, want[n])
		}
		back.ready()
	}

	// A manager's screen gets the IDs; a guest's, no branch, table or visit.
	// (A waiter's: TestAWaitersLineIsTheApps.)
	staff := c.open("sara", "0").next()
	var data map[string]any
	if err := json.Unmarshal([]byte(staff.data), &data); err != nil {
		t.Fatal(err)
	}
	if data["kind"] != "order.sent" || data["branch_id"] != c.bole.String() || data["table_id"] != table.String() ||
		data["order_id"] != order.String() || data["visit_id"] != nil || data["request_id"] != nil || data["at"] != "2026-12-10T17:00:00Z" {
		t.Errorf("a person's event: %s", staff.data)
	}
	guest := c.open("phone1", "0").next()
	if want := fmt.Sprintf(`{"id":%d,"kind":"order.sent","at":"2026-12-10T17:00:00Z","order_id":"%s","request_id":null}`, e1, order); guest.data != want {
		t.Errorf("a guest's event: %s\nwant %s", guest.data, want)
	}
}

// A screen away longer than the events are kept, or holding a number this
// server never gave, reads everything again.
func TestAScreenAwayTooLongReloads(t *testing.T) {
	c := newCafe(t)
	order := events.Event{Kind: "order.sent", BranchID: c.bole}
	old := c.record(order)
	c.record(order)
	c.clock.Advance(events.Keep + time.Hour)
	if err := c.hub.DeleteOld(context.Background()); err != nil {
		t.Fatal(err)
	}
	newest := c.record(order)

	if m := c.open("sara", strconv.FormatInt(old, 10)).next(); m.event != "reload" {
		t.Errorf("after the events were deleted: %+v", m)
	}
	if m := c.open("sara", strconv.FormatInt(newest+100, 10)).next(); m.event != "reload" {
		t.Errorf("a number never given: %+v", m)
	}
	// The waiter app is refused instead, before the line opens.
	if status, code := c.refused("dawit", strconv.FormatInt(old, 10)); status != http.StatusConflict || code != "too_old" {
		t.Errorf("a waiter after the events were deleted: %d %s", status, code)
	}
	// Up to date: nothing to catch up. A number that is not one: from now.
	for _, last := range []string{strconv.FormatInt(newest, 10), "yesterday"} {
		if n := c.open("sara", last).ready(); n != newest {
			t.Errorf("Last-Event-ID %q: ready at %d, want %d", last, n, newest)
		}
	}
}

func TestOldEventsAreDeleted(t *testing.T) {
	c := newCafe(t)
	c.record(events.Event{Kind: "order.sent", BranchID: c.bole})
	c.clock.Advance(events.Keep - time.Minute)
	kept := c.record(events.Event{Kind: "order.sent", BranchID: c.bole})
	c.clock.Advance(2 * time.Minute)
	if err := c.hub.DeleteOld(context.Background()); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	rows, _ := c.db.Query(context.Background(), `SELECT id FROM events`)
	for rows.Next() {
		var id int64
		_ = rows.Scan(&id)
		ids = append(ids, id)
	}
	if !reflect.DeepEqual(ids, []int64{kept}) {
		t.Errorf("left %v, want %v", ids, []int64{kept})
	}
}

// A quiet line gets a comment now and then, and closes when its login ends.
func TestAQuietLineStaysOpenWhileItsLoginHolds(t *testing.T) {
	c := newCafe(t)
	dawit := c.open("dawit", "")
	dawit.ready()
	timeout := time.After(10 * time.Second)
	for comments := 0; comments < 2; {
		select {
		case m := <-dawit.in:
			if m.comment == "ping" {
				comments++
			}
		case <-timeout:
			t.Fatal("no comment came")
		}
	}
	c.loggedOut.Store(true)
	dawit.ended()
}

// A waiter's line is in the waiter app's words (its contract, WaiterEvent):
// the kind the feature chose, the table and its name, and whether the
// table is the waiter's.
func TestAWaitersLineIsTheApps(t *testing.T) {
	c := newCafe(t)
	var table uuid.UUID
	if err := c.db.QueryRow(context.Background(), `
		WITH a AS (INSERT INTO areas (branch_id, name) VALUES ($1, 'Inside') RETURNING id)
		INSERT INTO tables (branch_id, area_id, number, sticker_code) SELECT $1, id, 4, 'sticker-code-4' FROM a RETURNING id`,
		c.bole).Scan(&table); err != nil {
		t.Fatal(err)
	}
	dawit, abel := c.open("dawit", ""), c.open("abel", "")
	dawit.ready()
	abel.ready()
	his := []uuid.UUID{c.who["dawit"].StaffID}
	c.record(events.Event{Kind: "order.sent", BranchID: c.bole, TableID: table, To: events.Audience{Waiters: his}, WaiterKind: events.NewOrder})
	c.record(events.Event{Kind: "request.alert", BranchID: c.bole, TableID: table, To: events.Audience{Waiters: his, AllWaiters: true}, WaiterKind: events.ThirdCall})
	c.record(events.Event{Kind: "request.opened", BranchID: c.bole, TableID: table, To: events.Audience{AllWaiters: true}, WaiterKind: events.Called})
	c.record(events.Event{Kind: "menu.changed", BranchID: c.bole, To: events.Audience{AllWaiters: true}})

	t4 := fmt.Sprintf(`"table_id":"%s","table_name":"T4","at":"2026-12-10T17:00:00Z"`, table)
	whole := `"table_id":"","table_name":"","at":"2026-12-10T17:00:00Z"`
	want := map[*line][]string{
		dawit: {
			`new_order {"kind":"new_order",` + t4 + `,"mine":true}`,
			`all_waiters {"kind":"all_waiters",` + t4 + `,"mine":true}`,
			// A table with no waiter is everyone's.
			`called {"kind":"called",` + t4 + `,"mine":true}`,
			`changed {"kind":"changed",` + whole + `,"mine":false}`,
		},
		abel: {
			`all_waiters {"kind":"all_waiters",` + t4 + `,"mine":false}`,
			`called {"kind":"called",` + t4 + `,"mine":true}`,
			`changed {"kind":"changed",` + whole + `,"mine":false}`,
		},
	}
	for l, msgs := range want {
		for _, w := range msgs {
			if m := l.next(); m.event+" "+m.data != w {
				t.Errorf("got  %s %s\nwant %s", m.event, m.data, w)
			}
		}
		l.quiet()
	}
}

// refused opens a line that the server refuses, and returns its status and
// code.
func (c *cafe) refused(who, lastID string) (int, string) {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.url+"/?as="+who, nil)
	req.Header.Set("Last-Event-ID", lastID)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	var body struct{ Code string }
	_ = json.NewDecoder(res.Body).Decode(&body)
	return res.StatusCode, body.Code
}

// When the server stops, every line closes at once, and no new one opens.
func TestStoppingClosesEveryLine(t *testing.T) {
	c := newCafe(t)
	var lines []*line
	for _, n := range []string{"owner", "sara", "phone1"} {
		l := c.open(n, "")
		l.ready()
		lines = append(lines, l)
	}
	if n := c.hub.Open(); n != 3 {
		t.Errorf("%d lines open, want 3", n)
	}
	c.hub.Stop()
	for _, l := range lines {
		l.ended()
	}
	res, err := http.Get(c.url + "/?as=sara")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a line opened while stopping: %d", res.StatusCode)
	}
}

// An event of a transaction that is undone is never sent.
func TestAnUndoneChangeSendsNothing(t *testing.T) {
	c := newCafe(t)
	sara := c.open("sara", "")
	sara.ready()
	ctx := context.Background()
	undone := errors.New("undone")
	err := c.db.InTx(ctx, func(tx db.Tx) error {
		if err := c.log.Record(ctx, tx, events.Event{Kind: "order.sent", BranchID: c.bole}); err != nil {
			return err
		}
		return undone
	})
	if !errors.Is(err, undone) {
		t.Fatal(err)
	}
	kept := c.record(events.Event{Kind: "order.confirmed", BranchID: c.bole})
	if got := sara.ids(1); got[0] != kept {
		t.Errorf("received %v, want only %d", got, kept)
	}
}

func TestRecordRefusesAMistake(t *testing.T) {
	c := newCafe(t)
	ctx := context.Background()
	for _, e := range []events.Event{
		{Kind: "sent", BranchID: c.bole},
		{Kind: "Order.Sent", BranchID: c.bole},
		{Kind: "order.sent"},
	} {
		err := c.db.InTx(ctx, func(tx db.Tx) error { return c.log.Record(ctx, tx, e) })
		if err == nil {
			t.Errorf("%+v was recorded", e)
		}
	}
	// And the database refuses to change an event.
	c.record(events.Event{Kind: "order.sent", BranchID: c.bole})
	if _, err := c.db.Exec(ctx, `UPDATE events SET kind = 'order.refused'`); err == nil {
		t.Error("an event was changed")
	}
}
