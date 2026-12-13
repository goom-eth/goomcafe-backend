package ratings_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/ratings"
)

var now = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

// cafe is a branch, Bole, after a few visits:
//
//   - paid: table 1, settled by Dawit. Almaz's phone ordered tibs and a
//     coffee, which the manager took off; Dawit added a beer by mouth.
//     Biruk's phone sat at the table and ordered nothing.
//   - group: table 2, paid together with table 3 and settled by Hana.
//     Saba's phone ordered kitfo.
//   - open: table 4, not paid yet. unpaid: table 5, closed unpaid.
//
// Piassa is another branch, with its own manager.
type cafe struct {
	t         *testing.T
	db        *db.DB
	ratings   *ratings.Ratings
	bole      uuid.UUID
	piassa    uuid.UUID
	dawit     uuid.UUID
	hana      uuid.UUID
	manager   *actor.Actor
	elsewhere *actor.Actor // Piassa's manager

	paid, group, open, unpaid uuid.UUID
	almaz, biruk, saba        uuid.UUID // phones that see a visit, and ordered at it
	looker                    uuid.UUID // a phone at Almaz's table whose only order was refused
	atOpen, atUnpaid, nowhere uuid.UUID // phones at the open and unpaid visits, and one with no visit

	tibs, coffee, beer, kitfo uuid.UUID // order lines
	tibsItem, kitfoItem       uuid.UUID // the menu's items
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	c := &cafe{
		t: t, db: dbtest.New(t), bole: uuid.New(), piassa: uuid.New(), dawit: uuid.New(), hana: uuid.New(),
		paid: uuid.New(), group: uuid.New(), open: uuid.New(), unpaid: uuid.New(),
		almaz: uuid.New(), biruk: uuid.New(), saba: uuid.New(), looker: uuid.New(), atOpen: uuid.New(), atUnpaid: uuid.New(), nowhere: uuid.New(),
		tibs: uuid.New(), coffee: uuid.New(), beer: uuid.New(), kitfo: uuid.New(),
		tibsItem: uuid.New(), kitfoItem: uuid.New(),
	}
	c.ratings = ratings.New(c.db, clock.NewFake(now))
	manager, other := uuid.New(), uuid.New()
	c.manager = &actor.Actor{StaffID: manager, Role: actor.RoleManager, BranchID: c.bole}
	c.elsewhere = &actor.Actor{StaffID: other, Role: actor.RoleManager, BranchID: c.piassa}
	menu := uuid.New()
	tables := [6]uuid.UUID{}
	for i := range tables {
		tables[i] = uuid.New()
	}

	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa)
	c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
	          ($1, $5, 'waiter', 'Dawit', 'dawit', 'h'), ($2, $5, 'waiter', 'Hana', 'hana', 'h'),
	          ($3, $5, 'manager', 'Meron', 'meron', 'h'), ($4, $6, 'manager', 'Chala', 'chala', 'h')`,
		c.dawit, c.hana, manager, other, c.bole, c.piassa)
	c.exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $1, 'Hall')`, c.bole)
	for i, id := range tables[1:] {
		c.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES ($1, $2, $2, $3, $4)`,
			id, c.bole, i+1, "sticker-bole-"+id.String())
	}
	c.exec(`INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Menu')`, menu, c.bole)
	c.exec(`INSERT INTO menu_categories (id, menu_id, name) VALUES ($1, $1, 'Food')`, menu)
	c.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, name_am, price_cents) VALUES
	          ($1, $3, $3, 'Tibs', 'ጥብስ', 43000), ($2, $3, $3, 'Kitfo', NULL, 54000)`, c.tibsItem, c.kitfoItem, menu)

	// The visits. The group's other table, 3, is settled with it.
	groupMate := uuid.New()
	c.exec(`INSERT INTO table_visits (id, branch_id, table_id, state, opened_at, opened_by, closed_at, closed_by) VALUES
	          ($1, $7, $8, 'settled', $13, $14, $13, $14),
	          ($2, $7, $9, 'settled', $13, $15, $13, $15),
	          ($3, $7, $10, 'settled', $13, $15, $13, $15),
	          ($4, $7, $11, 'open', $13, $14, NULL, NULL),
	          ($5, $7, $12, 'closed_unpaid', $13, $14, $13, $6)`,
		c.paid, c.group, groupMate, c.open, c.unpaid, manager, c.bole,
		tables[1], tables[2], tables[3], tables[4], tables[5], now.Add(-time.Hour), c.dawit, c.hana)

	// The phones.
	for _, p := range []struct {
		id    uuid.UUID
		table uuid.UUID
		visit *uuid.UUID
	}{
		{c.almaz, tables[1], &c.paid}, {c.biruk, tables[1], &c.paid}, {c.looker, tables[1], &c.paid}, {c.saba, tables[2], &c.group},
		{c.atOpen, tables[4], &c.open}, {c.atUnpaid, tables[5], &c.unpaid}, {c.nowhere, tables[4], nil},
	} {
		c.exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
		        VALUES ($1, $2, $3, $4, 'sticker', $5, $6)`, p.id, p.id.String(), c.bole, p.table, p.visit, now)
	}

	// The orders: Almaz's and Saba's, and Dawit's by mouth.
	byPhone, byMouth, sabas := uuid.New(), uuid.New(), uuid.New()
	c.exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, guest_device_id, sent_by, state, sent_at, handled_by, handled_at) VALUES
	          ($1, $4, $5, $6, 'guest', gen_random_uuid(), $7, NULL, 'confirmed', $8, $9, $8),
	          ($2, $4, $5, $6, 'waiter', gen_random_uuid(), NULL, $9, 'confirmed', $8, $9, $8),
	          ($3, $4, $10, $11, 'guest', gen_random_uuid(), $12, NULL, 'confirmed', $8, $13, $8)`,
		byPhone, byMouth, sabas, c.bole, tables[1], c.paid, c.almaz, now.Add(-time.Hour), c.dawit,
		tables[2], c.group, c.saba, c.hana)
	c.exec(`INSERT INTO order_items (id, order_id, position, item_id, name, quantity, unit_price_cents, state, cancelled_by, cancelled_at, cancel_reason) VALUES
	          ($1, $5, 0, $8, 'Tibs', 1, 43000, 'confirmed', NULL, NULL, NULL),
	          ($2, $5, 1, $8, 'Coffee', 1, 5000, 'cancelled', $10, $11, 'Spilt'),
	          ($3, $6, 0, $8, 'Beer', 1, 6000, 'confirmed', NULL, NULL, NULL),
	          ($4, $7, 0, $9, 'Kitfo', 1, 54000, 'confirmed', NULL, NULL, NULL)`,
		c.tibs, c.coffee, c.beer, c.kitfo, byPhone, byMouth, sabas, c.tibsItem, c.kitfoItem, manager, now)
	// Biruk's order, confirmed; the looker's, refused.
	c.exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, guest_device_id, state, sent_at, handled_by, handled_at) VALUES
	          (gen_random_uuid(), $1, $2, $3, 'guest', gen_random_uuid(), $4, 'confirmed', $6, $7, $6),
	          (gen_random_uuid(), $1, $2, $3, 'guest', gen_random_uuid(), $5, 'refused', $6, $7, $6)`,
		c.bole, tables[1], c.paid, c.biruk, c.looker, now.Add(-time.Hour), c.dawit)
	return c
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatalf("%s: %v", sql, err)
	}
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

func (a answer) field(name string) string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	for _, f := range e.Fields {
		if f.Field == name {
			return f.Code
		}
	}
	return ""
}

func (a answer) decode(v any) {
	a.t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

// asPhone sends a request as a guest's phone.
func (c *cafe) asPhone(phone uuid.UUID, method, path string, body any) answer {
	c.t.Helper()
	guard := func(access.Level) httpx.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(actor.WithGuest(r.Context(), actor.Guest{PhoneID: phone, BranchID: c.bole})))
			})
		}
	}
	return c.send(guard, method, path, body)
}

// as sends a request as a person of the staff.
func (c *cafe) as(who *actor.Actor, method, path string) answer {
	c.t.Helper()
	return c.send(accesstest.As(who), method, path, nil)
}

func (c *cafe) send(guard access.Guard, method, path string, body any) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	c.ratings.Register(access.NewRouter(root.Group("/api/v1"), guard))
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
	return answer{c.t, rr.Code, rr.Body.Bytes()}
}

func (c *cafe) rating(phone uuid.UUID) ratings.GuestRating {
	c.t.Helper()
	a := c.asPhone(phone, "GET", "/guest/rating", nil)
	if a.status != 200 {
		c.t.Fatalf("rating: %d %s", a.status, a.body)
	}
	var out ratings.GuestRating
	a.decode(&out)
	return out
}

func (c *cafe) branch(who *actor.Actor, branch uuid.UUID) ratings.BranchRatings {
	c.t.Helper()
	a := c.as(who, "GET", "/branches/"+branch.String()+"/ratings")
	if a.status != 200 {
		c.t.Fatalf("branch ratings: %d %s", a.status, a.body)
	}
	var out ratings.BranchRatings
	a.decode(&out)
	return out
}

func stars(n int) map[string]any { return map[string]any{"stars": n} }

func thumb(item uuid.UUID, t string) map[string]any {
	return map[string]any{"order_item_id": item.String(), "thumb": t}
}

func TestWhatAPhoneMayRate(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	if a := c.asPhone(c.nowhere, "GET", "/guest/rating", nil); a.status != 409 || a.code() != ratings.CodeVisitNotOpen {
		t.Errorf("no visit: %d %s", a.status, a.body)
	}
	for _, phone := range []uuid.UUID{c.atOpen, c.atUnpaid} {
		if got := c.rating(phone); got.CanRate || got.Stars != nil || got.Dishes == nil || len(got.Dishes) != 0 {
			t.Errorf("not settled: %+v", got)
		}
	}
	if got := c.rating(c.almaz); !got.CanRate || got.Stars != nil || len(got.Dishes) != 0 {
		t.Errorf("settled: %+v", got)
	}
	if got := c.rating(c.looker); got.CanRate {
		t.Errorf("settled, with no order confirmed: %+v", got)
	}
}

// Only a phone that sent an order the waiter confirmed gives stars
// (GOO-171): one whose only order was refused, or that sent none, opened
// the sticker and no more.
func TestOnlyAPhoneThatOrderedGivesStars(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	if a := c.asPhone(c.looker, "POST", "/guest/rating/stars", stars(1)); a.status != 409 || a.code() != ratings.CodeDidNotOrder {
		t.Errorf("a refused order's phone: %d %s", a.status, a.body)
	}
	// A phone at Almaz's table that sent nothing.
	bystander := uuid.New()
	c.exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
	        SELECT $1, $2, branch_id, table_id, sticker_code, visit_id, seen_at FROM guest_devices WHERE id = $3`,
		bystander, bystander.String(), c.almaz)
	if a := c.asPhone(bystander, "POST", "/guest/rating/stars", stars(1)); a.status != 409 || a.code() != ratings.CodeDidNotOrder {
		t.Errorf("a phone with no order: %d %s", a.status, a.body)
	}
	if got := c.branch(c.manager, c.bole); len(got.Waiters) != 0 {
		t.Errorf("the looker's stars counted: %+v", got.Waiters)
	}
}

// Stars before the visit is settled, or for one closed unpaid, are refused;
// and so is a thumb. A phone with no visit has nothing to rate.
func TestARatingBeforeSettlingIsRefused(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	for _, phone := range []uuid.UUID{c.atOpen, c.atUnpaid} {
		if a := c.asPhone(phone, "POST", "/guest/rating/stars", stars(5)); a.status != 409 || a.code() != ratings.CodeVisitNotSettled {
			t.Errorf("stars: %d %s", a.status, a.body)
		}
		if a := c.asPhone(phone, "POST", "/guest/rating/dishes", thumb(c.tibs, "up")); a.status != 409 || a.code() != ratings.CodeVisitNotSettled {
			t.Errorf("thumb: %d %s", a.status, a.body)
		}
	}
	if a := c.asPhone(c.nowhere, "POST", "/guest/rating/stars", stars(5)); a.status != 409 || a.code() != ratings.CodeVisitNotOpen {
		t.Errorf("no visit: %d %s", a.status, a.body)
	}
}

// Every phone at the table gives its stars once, and they reach the
// waiter who settled: for tables that paid together, the one who settled
// the group.
func TestStarsReachTheWaiterWhoSettled(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	a := c.asPhone(c.almaz, "POST", "/guest/rating/stars", stars(5))
	var got ratings.GuestRating
	if a.status != 201 {
		t.Fatalf("Almaz's stars: %d %s", a.status, a.body)
	}
	a.decode(&got)
	if !got.CanRate || got.Stars == nil || *got.Stars != 5 {
		t.Errorf("Almaz's rating: %+v", got)
	}
	if a := c.asPhone(c.biruk, "POST", "/guest/rating/stars", stars(4)); a.status != 201 {
		t.Errorf("Biruk's stars: %d %s", a.status, a.body)
	}
	if a := c.asPhone(c.almaz, "POST", "/guest/rating/stars", stars(1)); a.status != 409 || a.code() != ratings.CodeAlreadyRated {
		t.Errorf("Almaz again: %d %s", a.status, a.body)
	}
	if a := c.asPhone(c.saba, "POST", "/guest/rating/stars", stars(3)); a.status != 201 {
		t.Errorf("Saba's stars: %d %s", a.status, a.body)
	}
	if got := c.rating(c.almaz); *got.Stars != 5 {
		t.Errorf("Almaz's stars after her second try: %d", *got.Stars)
	}

	got2 := c.branch(c.manager, c.bole)
	want := []ratings.WaiterStars{
		{StaffID: c.dawit, Name: "Dawit", Ratings: 2, StarsAverage: 4.5},
		{StaffID: c.hana, Name: "Hana", Ratings: 1, StarsAverage: 3},
	}
	if len(got2.Waiters) != len(want) || got2.Waiters[0] != want[0] || got2.Waiters[1] != want[1] {
		t.Errorf("waiters: %+v, want %+v", got2.Waiters, want)
	}
}

// Two taps of the same stars at once give one rating.
func TestTwoTapsAtOnceRateOnce(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	var wg sync.WaitGroup
	answers := make([]answer, 2)
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = c.asPhone(c.almaz, "POST", "/guest/rating/stars", stars(5))
		}()
	}
	wg.Wait()
	created, refused := 0, 0
	for _, a := range answers {
		switch {
		case a.status == 201:
			created++
		case a.status == 409 && a.code() == ratings.CodeAlreadyRated:
			refused++
		default:
			t.Errorf("%d %s", a.status, a.body)
		}
	}
	if created != 1 || refused != 1 {
		t.Errorf("%d created, %d refused", created, refused)
	}
}

// A thumb is for a dish of the phone's own order, confirmed and not taken
// off, once; each dish's thumbs show on the branch's list.
func TestThumbsForTheGuestsOwnDishes(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	a := c.asPhone(c.almaz, "POST", "/guest/rating/dishes", thumb(c.tibs, "up"))
	if a.status != 201 {
		t.Fatalf("Almaz's tibs: %d %s", a.status, a.body)
	}
	var got ratings.GuestRating
	a.decode(&got)
	if len(got.Dishes) != 1 || got.Dishes[0] != (ratings.DishThumb{OrderItemID: c.tibs, Thumb: "up"}) || got.Stars != nil {
		t.Errorf("Almaz's rating: %+v", got)
	}
	if a := c.asPhone(c.almaz, "POST", "/guest/rating/dishes", thumb(c.tibs, "down")); a.status != 409 || a.code() != ratings.CodeAlreadyRated {
		t.Errorf("tibs again: %d %s", a.status, a.body)
	}

	// Not hers to rate: a line taken off, the waiter's by mouth, another
	// table's dish, one that does not exist. Nor Biruk's: he sent nothing.
	for _, c2 := range []struct {
		phone, item uuid.UUID
	}{{c.almaz, c.coffee}, {c.almaz, c.beer}, {c.almaz, c.kitfo}, {c.almaz, uuid.New()}, {c.biruk, c.tibs}} {
		if a := c.asPhone(c2.phone, "POST", "/guest/rating/dishes", thumb(c2.item, "up")); a.status != 422 || a.field("order_item_id") != "invalid" {
			t.Errorf("%s: %d %s", c2.item, a.status, a.body)
		}
	}
	if a := c.asPhone(c.saba, "POST", "/guest/rating/dishes", thumb(c.kitfo, "down")); a.status != 201 {
		t.Errorf("Saba's kitfo: %d %s", a.status, a.body)
	}

	got2 := c.branch(c.manager, c.bole)
	am := "ጥብስ"
	want := []ratings.DishRatings{
		{ItemID: c.kitfoItem, Name: "Kitfo", Down: 1},
		{ItemID: c.tibsItem, Name: "Tibs", NameAm: &am, Up: 1},
	}
	if len(got2.Dishes) != 2 || got2.Waiters == nil || len(got2.Waiters) != 0 {
		t.Fatalf("dishes: %+v, waiters %+v", got2.Dishes, got2.Waiters)
	}
	for i := range want {
		g, w := got2.Dishes[i], want[i]
		if g.ItemID != w.ItemID || g.Name != w.Name || g.Up != w.Up || g.Down != w.Down || (g.NameAm == nil) != (w.NameAm == nil) {
			t.Errorf("dish %d: %+v, want %+v", i, g, w)
		}
	}
}

func TestWhatARatingRefuses(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	for _, tc := range []struct {
		path, field, code string
		body              any
	}{
		{"/guest/rating/stars", "stars", "out_of_range", stars(6)},
		{"/guest/rating/stars", "stars", "out_of_range", stars(0)},
		{"/guest/rating/stars", "stars", "required", map[string]any{}},
		{"/guest/rating/dishes", "thumb", "invalid", thumb(c.tibs, "meh")},
		{"/guest/rating/dishes", "thumb", "required", map[string]any{"order_item_id": c.tibs.String()}},
		{"/guest/rating/dishes", "order_item_id", "required", map[string]any{"thumb": "up"}},
		{"/guest/rating/dishes", "order_item_id", "invalid", map[string]any{"order_item_id": "tibs", "thumb": "up"}},
	} {
		if a := c.asPhone(c.almaz, "POST", tc.path, tc.body); a.status != 422 || a.field(tc.field) != tc.code {
			t.Errorf("%s %v: %d %s", tc.path, tc.body, a.status, a.body)
		}
	}
	if a := c.asPhone(c.almaz, "POST", "/guest/rating/stars", map[string]any{"stars": 5, "comment": "nice"}); a.status != 400 {
		t.Errorf("an unknown field: %d %s", a.status, a.body)
	}
}

// The branch's list is its manager's, and the owner's; another branch's
// manager, and a waiter, may not read it.
func TestWhoReadsTheBranchsRatings(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	path := "/branches/" + c.bole.String() + "/ratings"
	owner := &actor.Actor{StaffID: uuid.New(), Role: actor.RoleOwner}
	if got := c.branch(owner, c.bole); got.Waiters == nil || got.Dishes == nil {
		t.Errorf("the owner: %+v", got)
	}
	if a := c.as(c.elsewhere, "GET", path); a.status != 404 {
		t.Errorf("another branch's manager: %d %s", a.status, a.body)
	}
	waiter := &actor.Actor{StaffID: c.dawit, Role: actor.RoleWaiter, BranchID: c.bole}
	if a := c.as(waiter, "GET", path); a.status != 403 {
		t.Errorf("a waiter: %d %s", a.status, a.body)
	}
	if a := c.as(owner, "GET", "/branches/"+uuid.New().String()+"/ratings"); a.status != 404 {
		t.Errorf("no such branch: %d %s", a.status, a.body)
	}
}

// A rating stays as it was given.
func TestARatingIsNeverChanged(t *testing.T) {
	t.Parallel()
	c := newCafe(t)
	if a := c.asPhone(c.almaz, "POST", "/guest/rating/stars", stars(5)); a.status != 201 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	ctx := context.Background()
	if _, err := c.db.Exec(ctx, `UPDATE ratings SET stars = 1`); !restricted(err) {
		t.Errorf("changing it: %v", err)
	}
	if _, err := c.db.Exec(ctx, `DELETE FROM ratings`); !restricted(err) {
		t.Errorf("removing it: %v", err)
	}
}

// restricted reports whether err is the database refusing the change
// (restrict_violation).
func restricted(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23001"
}
