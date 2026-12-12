package app_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/yeardata"
)

// The rush-hour test (GOO-27), against a test server over HTTPS, through
// Caddy, as the phones would (deploy/test/rushhour.sh). A branch of its
// own, "Rush hour <time>", with 40 tables, 6 waiters and a manager, serves
// a rush: each table orders once a minute, half of it from two guests'
// phones (which the table's waiter confirms when the order reaches his
// open line) and half by mouth; after ten orders, a guest asks for the
// bill, and the waiter takes it, two visits in five by a bank receipt
// checked with Goom Verify (the fake), the others in cash. Then new guests
// sit down. Every waiter, the manager and every guest's phone keep their
// open line all along; the manager's floor is read every minute.
//
// Time can run faster: GOOMCAFE_RUSH_SPEED=10 (the default) makes each
// table order every 6 seconds, ten times the rush. GOOMCAFE_RUSH_MINUTES
// (default 5) is how long it runs, in real minutes. Every limit stays as in
// a cafe: a guest's phone orders less than 6 times a minute, a waiter
// checks fewer than 4 receipts a minute, and the phones open stickers less
// than 120 times a minute between them, although here they share one
// address.
//
// It passes without delays (point 18, decided by Abreham on 2026-12-12):
// 95 of every 100 answers inside 300 ms, 99 inside 1 second, every event
// on a waiter's or the manager's line within 1 second of the change, and
// no answer that is not the one expected.
//
// With GOOMCAFE_TEST_SERVER_DATABASE_URL, the database first holds a year
// of two busy branches (package yeardata), as a cafe would after a year:
// made once, the first time.
func TestTheRushHourOnATestServer(t *testing.T) {
	base := os.Getenv("GOOMCAFE_TEST_SERVER_URL")
	if base == "" {
		t.Skip("GOOMCAFE_TEST_SERVER_URL is not set: deploy/test/rushhour.sh runs this against a test server")
	}
	speed := envFloat(t, "GOOMCAFE_RUSH_SPEED", 10)
	minutes := envFloat(t, "GOOMCAFE_RUSH_MINUTES", 5)
	const (
		tables       = 40
		waiters      = 6
		ordersPerVis = 10
		phones       = 2
	)
	tick := time.Duration(float64(time.Minute) / speed) // one order per table
	length := time.Duration(minutes * float64(time.Minute))

	if url := os.Getenv("GOOMCAFE_TEST_SERVER_DATABASE_URL"); url != "" {
		aYearOfService(t, url)
	}

	ts := newTestServer(t, base)
	ts.login(os.Getenv("GOOMCAFE_TEST_SERVER_PHONE"), os.Getenv("GOOMCAFE_TEST_SERVER_PASSWORD"))

	// --- The branch, set up by the owner -------------------------------------
	name := "Rush hour " + time.Now().UTC().Format("2006-01-02 15:04:05")
	branch := ts.id("POST", "/branches", map[string]any{"name": name}, 201)
	t.Logf("the branch %q, %s: %d tables, %d waiters, an order every %v per table, for %v",
		name, branch, tables, waiters, tick, length)
	menu := ts.id("POST", "/menus", map[string]any{"name": name, "branch_id": branch}, 201)
	drinks := ts.id("POST", "/menus/"+menu+"/categories", map[string]any{"name": "Drinks"}, 201)
	food := ts.id("POST", "/menus/"+menu+"/categories", map[string]any{"name": "Food"}, 201)
	var items []string
	for i, price := range []int{2500, 3000, 3500, 4000, 4500, 6000} {
		items = append(items, ts.id("POST", "/menus/"+menu+"/items", map[string]any{
			"category_id": drinks, "name": fmt.Sprintf("Drink %d", i+1), "price_cents": price}, 201))
	}
	for i, price := range []int{18000, 22000, 26000, 30000, 35000, 45000} {
		items = append(items, ts.id("POST", "/menus/"+menu+"/items", map[string]any{
			"category_id": food, "name": fmt.Sprintf("Dish %d", i+1), "price_cents": price}, 201))
	}
	// The best sellers have recipes, so that confirming them moves stock.
	ingredients := "/branches/" + branch + "/ingredients"
	coffee := ts.id("POST", ingredients, map[string]any{"name": "Coffee", "unit": "g"}, 201)
	injera := ts.id("POST", ingredients, map[string]any{"name": "Injera", "unit": "piece"}, 201)
	beef := ts.id("POST", ingredients, map[string]any{"name": "Beef", "unit": "g"}, 201)
	recipe := func(item string, pairs ...any) {
		var lines []map[string]any
		for i := 0; i < len(pairs); i += 2 {
			lines = append(lines, map[string]any{"ingredient_id": pairs[i], "amount": pairs[i+1]})
		}
		ts.do("PUT", "/menu-items/"+item+"/recipe", map[string]any{"lines": lines}, 200, nil)
	}
	recipe(items[0], coffee, 18)
	recipe(items[1], coffee, 18)
	recipe(items[6], injera, 2, beef, 250)
	recipe(items[7], injera, 2)
	ts.do("POST", "/branches/"+branch+"/stock-entries", map[string]any{"kind": "delivered", "lines": []map[string]any{
		{"ingredient_id": coffee, "amount": 100000}, {"ingredient_id": injera, "amount": 20000}, {"ingredient_id": beef, "amount": 1000000},
	}}, 201, nil)

	hall := ts.id("POST", "/branches/"+branch+"/areas", map[string]any{"name": "Hall"}, 201)
	tableIDs := make([]string, tables)
	for n := range tables {
		tableIDs[n] = ts.id("POST", "/branches/"+branch+"/tables", map[string]any{"area_id": hall, "number": n + 1}, 201)
	}
	var sheet struct {
		Stickers []struct {
			Number int    `json:"number"`
			URL    string `json:"url"`
		} `json:"stickers"`
	}
	ts.do("GET", "/branches/"+branch+"/stickers", nil, 200, &sheet)
	stickers := make([]string, tables)
	for _, s := range sheet.Stickers {
		_, stickers[s.Number-1], _ = strings.Cut(s.URL, "/t/")
	}

	// The branch's own telebirr account, beside the cafe's: what a receipt
	// is checked against.
	var accounts struct {
		Accounts []map[string]any `json:"accounts"`
	}
	ts.do("GET", "/bank-accounts", nil, 200, &accounts)
	mine := []map[string]any{{"branch_id": branch, "bank": "telebirr", "number": "0911" + fmt.Sprint(rand.IntN(900000)+100000)}}
	for _, a := range accounts.Accounts {
		mine = append(mine, map[string]any{"branch_id": a["branch_id"], "bank": a["bank"], "number": a["number"]})
	}
	ts.do("PUT", "/bank-accounts", map[string]any{"accounts": mine}, 200, nil)

	// The staff, with the codes the server gives them.
	const pin = "4739"
	staff := func(name, role string) (id, code string) {
		var made struct {
			ID   string `json:"id"`
			Code string `json:"code"`
		}
		ts.do("POST", "/branches/"+branch+"/staff", map[string]any{"name": name, "role": role, "pin": pin}, 201, &made)
		return made.ID, made.Code
	}
	_, managerCode := staff("Rush Manager", "manager")
	waiterIDs, waiterCodes := make([]string, waiters), make([]string, waiters)
	for w := range waiters {
		waiterIDs[w], waiterCodes[w] = staff(fmt.Sprintf("Rush Waiter %d", w+1), "waiter")
	}
	// The shift: the tables shared among the waiters.
	shift := ts.id("POST", "/branches/"+branch+"/shifts", map[string]any{"name": "Rush"}, 201)
	var list []map[string]string
	for n, id := range tableIDs {
		list = append(list, map[string]string{"table_id": id, "staff_id": waiterIDs[n%waiters]})
	}
	ts.do("PUT", "/shifts/"+shift+"/assignments", map[string]any{"assignments": list}, 200, nil)
	ts.do("POST", "/shifts/"+shift+"/open", nil, 200, nil)

	// --- The rush ------------------------------------------------------------
	r := &rush{t: t, base: ts.base, client: ts.client}
	// The server must have heard Goom Verify's banks before a check.
	waiterTokens := make([]string, waiters)
	for w := range waiters {
		var signed struct {
			Token string `json:"token"`
		}
		r.must(r.send("", nil, "", "POST", "/sessions", map[string]string{
			"staff_code": waiterCodes[w], "pin": pin, "device_id": uuid.NewString()}, 200, &signed))
		waiterTokens[w] = signed.Token
	}
	for heard := time.Now().Add(90 * time.Second); ; time.Sleep(time.Second) {
		var tiles struct {
			CheckedAt *time.Time `json:"checked_at"`
		}
		r.must(r.send(waiterTokens[0], nil, "", "GET", "/branches/"+branch+"/banks", nil, 200, &tiles))
		if tiles.CheckedAt != nil {
			break
		}
		if time.Now().After(heard) {
			t.Fatal("the server has not heard Goom Verify's banks in 90 seconds: is the goomverify key stored?")
		}
	}
	var managerLogin struct {
		Token string `json:"token"`
	}
	r.must(r.send("", nil, "", "POST", "/auth/login/staff", map[string]string{"code": managerCode, "pin": pin}, 200, &managerLogin))
	r.reset() // only the rush counts

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var everyone sync.WaitGroup

	// Each waiter's phone, as the waiter app: on its open line, a table
	// with an order that waits; the app reads the table, and the waiter
	// confirms what waits there.
	for w := range waiters {
		line := r.open(ctx, "/events", waiterTokens[w], nil, true)
		everyone.Go(func() {
			for e := range line {
				if (e.Kind != "new_order" && e.Kind != "extra_order") || e.TableID == "" {
					continue
				}
				var detail struct {
					Orders []struct {
						ID    string `json:"id"`
						Lines []struct {
							State string `json:"state"`
						} `json:"lines"`
					} `json:"orders"`
				}
				if !r.check(r.send(waiterTokens[w], nil, "", "GET", "/tables/"+e.TableID, nil, 200, &detail)) {
					continue
				}
				for _, o := range detail.Orders {
					if slices.ContainsFunc(o.Lines, func(l struct {
						State string `json:"state"`
					}) bool {
						return l.State == "waiting"
					}) {
						r.check(r.send(waiterTokens[w], nil, uuid.NewString(), "POST",
							"/tables/"+e.TableID+"/orders/"+o.ID+"/confirm", nil, 204, nil))
					}
				}
			}
		})
	}
	// The manager: the open line, and the floor once a minute.
	managerLine := r.open(ctx, "/events", managerLogin.Token, nil, true)
	everyone.Go(func() {
		// Read, so that its events' times are measured.
		for range managerLine {
		}
	})
	everyone.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(tick): // a minute of the rush
				r.check(r.send(managerLogin.Token, nil, "", "GET", "/branches/"+branch+"/tables", nil, 200, nil))
			}
		}
	})

	start := time.Now()
	end := start.Add(length)
	var tablesDone sync.WaitGroup
	var visits, receipts, cash, orders atomic.Int64
	for n := range tables {
		waiter := waiterTokens[n%waiters]
		table := tableIDs[n]
		tablesDone.Go(func() {
			rnd := rand.New(rand.NewPCG(uint64(n), uint64(start.UnixNano())))
			// The tables do not all sit down at once: over one visit's time.
			time.Sleep(time.Duration(n) * tick * ordersPerVis / tables)
			for v := 0; time.Now().Add(tick * ordersPerVis).Before(end.Add(tick)); v++ {
				guests := make([]*guestPhone, phones)
				for p := range guests {
					if guests[p] = r.join(ctx, stickers[n]); guests[p] == nil {
						return
					}
				}
				next := time.Now()
				for o := range ordersPerVis {
					lines := []map[string]any{{"item_id": items[rnd.IntN(len(items))], "quantity": 1 + rnd.IntN(2)}}
					if o%2 == 0 {
						// From a guest's phone; the waiter confirms it.
						g := guests[(o/2)%phones]
						var sent struct {
							ID string `json:"id"`
						}
						if !r.check(r.send("", g.cookie, "", "POST", "/guest/orders", map[string]any{
							"client_id": uuid.NewString(), "items": lines}, 201, &sent)) {
							continue
						}
						if !g.confirmed(sent.ID, 10*time.Second) {
							r.fail("table %d: the order %s was not confirmed in 10 seconds", n+1, sent.ID)
						}
					} else {
						for _, l := range lines {
							l["qty"] = l["quantity"]
							delete(l, "quantity")
						}
						r.check(r.send(waiter, nil, "", "POST", "/tables/"+table+"/by-mouth", map[string]any{"lines": lines}, 204, nil))
					}
					orders.Add(1)
					if o < ordersPerVis-1 {
						next = next.Add(tick)
						time.Sleep(time.Until(next))
					}
				}
				// The bill, and the payment.
				r.check(r.send("", guests[0].cookie, "", "POST", "/guest/calls", map[string]any{"kind": "bill"}, 200, nil))
				var now struct {
					Summary struct {
						Due  int `json:"due"`
						Paid int `json:"paid"`
					} `json:"summary"`
				}
				if r.check(r.send(waiter, nil, "", "GET", "/tables/"+table, nil, 200, &now)) {
					left := now.Summary.Due - now.Summary.Paid
					var paid struct {
						Outcome string `json:"outcome"`
						Closed  bool   `json:"closed"`
					}
					var ok bool
					if v%5 == 1 || v%5 == 3 {
						birr := (left + 99) / 100
						ok = r.check(r.send(waiter, nil, uuid.NewString(), "POST", "/tables/"+table+"/payments/check", map[string]any{
							"bank": "telebirr", "reference": fmt.Sprintf("RUSH%010d-%d", rnd.Int64N(1e10), birr),
							"read_from": "typed", "first_try": time.Now().UTC()}, 200, &paid))
						receipts.Add(1)
					} else {
						ok = r.check(r.send(waiter, nil, uuid.NewString(), "POST", "/tables/"+table+"/payments/cash",
							map[string]any{"amount": left}, 200, &paid))
						cash.Add(1)
					}
					if ok && (paid.Outcome != "verified" || !paid.Closed) {
						r.fail("table %d: paying %d santim answered %+v", n+1, left, paid)
					}
				}
				visits.Add(1)
				for _, g := range guests {
					g.leave()
				}
				next = next.Add(tick)
				time.Sleep(time.Until(next))
			}
		})
	}
	tablesDone.Wait()
	took := time.Since(start)
	stop()
	everyone.Wait()

	// --- Without delays? -------------------------------------------------------
	lat, lags, errs := r.results()
	t.Logf("%v: %d visits paid (%d by a checked receipt, %d in cash), %d orders; %d answers, %d events on the staff's lines",
		took.Round(time.Second), visits.Load(), receipts.Load(), cash.Load(), orders.Load(), len(lat), len(lags))
	p95, p99, worst := percentile(lat, 95), percentile(lat, 99), percentile(lat, 100)
	t.Logf("the answers: 95%% inside %v, 99%% inside %v, the slowest %v", p95, p99, worst)
	lag99, lagWorst := percentile(lags, 99), percentile(lags, 100)
	t.Logf("the events: 99%% within %v, the latest %v; by kind %v", lag99, lagWorst, r.kinds)
	// Each kind of failure once, with how often it happened.
	kinds := map[string]int{}
	var order []string
	for _, e := range errs {
		k := anID.ReplaceAllString(e, "…")
		if kinds[k] == 0 {
			order = append(order, k)
		}
		kinds[k]++
	}
	for _, k := range order {
		t.Errorf("%d times: %s", kinds[k], k)
	}
	if p95 > 300*time.Millisecond {
		t.Errorf("95%% of the answers took up to %v: more than 300 ms", p95)
	}
	if p99 > time.Second {
		t.Errorf("99%% of the answers took up to %v: more than 1 second", p99)
	}
	if lagWorst > time.Second {
		t.Errorf("an event reached a line %v after the change: more than 1 second", lagWorst)
	}
	// The visits the timetable holds: a table sits down late by its number,
	// and starts a visit only if it ends by the end. Nine in ten of them must
	// be paid; a slow answer may push the last one out.
	var planned int64
	for n := range tables {
		sat := time.Duration(n) * tick * ordersPerVis / tables
		planned += int64(max(0, (length+tick-sat)/(tick*ordersPerVis)))
	}
	if wantVisits := planned * 9 / 10; visits.Load() < wantVisits {
		t.Errorf("only %d visits were paid of the %d planned; at least %d were expected", visits.Load(), planned, wantVisits)
	}
}

// anID is what differs between two failures of the same kind.
var anID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|table \d+|RUSH[0-9]+-[0-9]+`)

// rush is the test's phones: every request they send is timed.
type rush struct {
	t      *testing.T
	base   string
	client *http.Client

	mu    sync.Mutex
	lat   []time.Duration // every answer's time
	lags  []time.Duration // every event's time to the staff's lines
	kinds map[string]int  // the events on the staff's lines, by kind
	errs  []string
}

func (r *rush) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lat, r.lags, r.errs = nil, nil, nil
}

func (r *rush) results() ([]time.Duration, []time.Duration, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lat), slices.Clone(r.lags), slices.Clone(r.errs)
}

func (r *rush) fail(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

// check records err, and says whether there was none.
func (r *rush) check(err error) bool {
	if err != nil {
		r.fail("%v", err)
		return false
	}
	return true
}

// must stops the test on err: for the steps before the rush.
func (r *rush) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

// send sends body as JSON, as a staff token or a guest's cookie, with an
// Idempotency-Key when key is not empty; it times the answer, wants
// status, and reads the answer into out.
func (r *rush) send(token string, cookie *http.Cookie, key, method, path string, body any, status int, out any) error {
	var in io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		in = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, r.base+path, in)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	sent := time.Now()
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	took := time.Since(sent)
	r.mu.Lock()
	r.lat = append(r.lat, took)
	r.mu.Unlock()
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if resp.StatusCode != status {
		return fmt.Errorf("%s %s: %d %s, want %d", method, path, resp.StatusCode, bytes.TrimSpace(answer), status)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			return fmt.Errorf("%s %s: %w: %s", method, path, err, answer)
		}
	}
	return nil
}

// lineEvent is what the rush reads of an event.
type lineEvent struct {
	Kind    string    `json:"kind"`
	At      time.Time `json:"at"`
	TableID string    `json:"table_id"`
	OrderID string    `json:"order_id"`
}

// open opens a line, as a staff token or a guest's cookie, and passes on
// its events until ctx ends or the line closes. On a staff line (staff),
// each event's time from the change to the phone is measured.
func (r *rush) open(ctx context.Context, path, token string, cookie *http.Cookie, staff bool) <-chan lineEvent {
	out := make(chan lineEvent, 64)
	req, err := http.NewRequestWithContext(ctx, "GET", r.base+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	// An open line has no time limit: the client's 30 seconds are for
	// answers.
	client := *r.client
	client.Timeout = 0
	resp, err := client.Do(req)
	if err != nil {
		r.fail("GET %s: %v", path, err)
		close(out)
		return out
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		r.fail("GET %s: %d", path, resp.StatusCode)
		close(out)
		return out
	}
	go func() {
		defer close(out)
		defer resp.Body.Close()
		lines := bufio.NewReader(resp.Body)
		for {
			text, err := lines.ReadString('\n')
			if err != nil {
				if ctx.Err() == nil {
					r.fail("the line %s closed: %v", path, err)
				}
				return
			}
			data, ok := strings.CutPrefix(strings.TrimSpace(text), "data: ")
			if !ok {
				continue
			}
			var e lineEvent
			if json.Unmarshal([]byte(data), &e) != nil || e.Kind == "" {
				continue
			}
			if staff && !e.At.IsZero() {
				lag := time.Since(e.At)
				r.mu.Lock()
				r.lags = append(r.lags, lag)
				if r.kinds == nil {
					r.kinds = map[string]int{}
				}
				r.kinds[e.Kind]++
				r.mu.Unlock()
			}
			select {
			case out <- e:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

// guestPhone is a guest's phone at a table: its cookie, and its line.
type guestPhone struct {
	cookie *http.Cookie
	stop   context.CancelFunc

	mu      sync.Mutex
	done    map[string]bool // its orders confirmed
	changed chan struct{}
}

// join opens a sticker as a new guest's phone, with its open line.
func (r *rush) join(ctx context.Context, sticker string) *guestPhone {
	req, err := http.NewRequest("POST", r.base+"/guest/tables/"+sticker+"/join", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	sent := time.Now()
	resp, err := r.client.Do(req)
	if err != nil {
		r.fail("joining %s: %v", sticker, err)
		return nil
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	r.mu.Lock()
	r.lat = append(r.lat, time.Since(sent))
	r.mu.Unlock()
	g := &guestPhone{done: map[string]bool{}, changed: make(chan struct{})}
	for _, c := range resp.Cookies() {
		if c.Name == "goomcafe_guest" {
			g.cookie = &http.Cookie{Name: c.Name, Value: c.Value}
		}
	}
	if resp.StatusCode != http.StatusOK || g.cookie == nil {
		r.fail("joining %s: %d", sticker, resp.StatusCode)
		return nil
	}
	lineCtx, stop := context.WithCancel(ctx)
	g.stop = stop
	line := r.open(lineCtx, "/guest/events", "", g.cookie, false)
	go func() {
		for e := range line {
			if e.Kind == "order.confirmed" {
				g.mu.Lock()
				g.done[e.OrderID] = true
				close(g.changed)
				g.changed = make(chan struct{})
				g.mu.Unlock()
			}
		}
	}()
	return g
}

// confirmed waits, at most wait, until the phone's line says that its
// order is confirmed.
func (g *guestPhone) confirmed(order string, wait time.Duration) bool {
	deadline := time.After(wait)
	for {
		g.mu.Lock()
		done, changed := g.done[order], g.changed
		g.mu.Unlock()
		if done {
			return true
		}
		select {
		case <-changed:
		case <-deadline:
			return false
		}
	}
}

func (g *guestPhone) leave() { g.stop() }

// percentile is the time inside which p% of the times are (100: the
// slowest).
func percentile(times []time.Duration, p int) time.Duration {
	if len(times) == 0 {
		return 0
	}
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	i := (len(sorted)*p+99)/100 - 1
	return sorted[max(0, min(i, len(sorted)-1))]
}

func envFloat(t *testing.T, name string, def float64) float64 {
	t.Helper()
	s := os.Getenv(name)
	if s == "" {
		return def
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 {
		t.Fatalf("%s=%q is not a positive number", name, s)
	}
	return f
}

// aYearOfService fills the test server's database with a year of two busy
// branches, once: a database that has it already is left as it is.
func aYearOfService(t *testing.T, url string) {
	t.Helper()
	ctx := context.Background()
	database, err := db.Open(ctx, url, db.Options{MaxConns: 2})
	if err != nil {
		t.Fatalf("the test server's database: %v", err)
	}
	defer database.Close()
	var visits int64
	if err := database.QueryRow(ctx, `SELECT count(*) FROM table_visits`).Scan(&visits); err != nil {
		t.Fatal(err)
	}
	if visits >= 200_000 {
		t.Logf("the database holds %d visits already: a year of service", visits)
		return
	}
	start := time.Now()
	made, err := yeardata.Make(ctx, database, yeardata.Default)
	if err != nil {
		t.Fatalf("a year of service: %v", err)
	}
	t.Logf("a year of service made in %v: %d visits, %d orders", time.Since(start).Round(time.Second),
		made.Rows["table_visits"], made.Rows["orders"])
}
