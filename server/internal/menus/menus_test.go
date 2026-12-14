package menus_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/menus"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/photos"
)

// cafe is a cafe of three branches:
//
//	the owner
//	Bole       Sara (manager), Dawit (waiter)
//	Piassa     Meron (manager)
//	Kazanchis  no staff
type cafe struct {
	t        *testing.T
	db       *db.DB
	photos   *photos.Store
	photoDir string
	// stock answers the staff pages' menu what the stock says; nil for
	// nothing.
	stock menus.Stock

	bole, piassa, kazanchis           uuid.UUID
	owner, sara, dawit, meron         *actor.Actor
	ownerID, saraID, dawitID, meronID uuid.UUID
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	dataDir := t.TempDir()
	store, err := photos.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	c := &cafe{
		t: t, db: dbtest.New(t), photos: store, photoDir: filepath.Join(dataDir, "photos"),
		bole: uuid.New(), piassa: uuid.New(), kazanchis: uuid.New(),
		ownerID: uuid.New(), saraID: uuid.New(), dawitID: uuid.New(), meronID: uuid.New(),
	}
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa'), ($3, 'Kazanchis')`, c.bole, c.piassa, c.kazanchis)
	c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
		($1, NULL, 'owner',   'Almaz Tesfaye', '+251911234567', 'x'),
		($2, $5,   'manager', 'Sara Haile',    'M01',           'x'),
		($3, $5,   'waiter',  'Dawit Bekele',  '1042',          'x'),
		($4, $6,   'manager', 'Meron Ayele',   'M02',           'x')`,
		c.ownerID, c.saraID, c.dawitID, c.meronID, c.bole, c.piassa)
	c.owner = &actor.Actor{StaffID: c.ownerID, Role: actor.RoleOwner}
	c.sara = &actor.Actor{StaffID: c.saraID, Role: actor.RoleManager, BranchID: c.bole}
	c.dawit = &actor.Actor{StaffID: c.dawitID, Role: actor.RoleWaiter, BranchID: c.bole}
	c.meron = &actor.Actor{StaffID: c.meronID, Role: actor.RoleManager, BranchID: c.piassa}
	return c
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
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

// field is the first field error's field and code.
func (a answer) field() (string, string) {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	if len(e.Fields) == 0 {
		return "", ""
	}
	return e.Fields[0].Field, e.Fields[0].Code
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

// do sends a request as who. A []byte body is sent as it is, as a picture;
// any other body as JSON.
func (c *cafe) do(who *actor.Actor, method, path string, body any) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	clk := clock.NewFake(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	api := access.NewRouter(root.Group("/api/v1"), accesstest.As(who))
	menus.Register(api, c.db, audit.New(clk), c.photos)
	menus.RegisterManage(api, c.db, audit.New(clk), events.New(clk), c.photos, c.stock)
	var buf bytes.Buffer
	contentType := "application/json"
	switch b := body.(type) {
	case nil:
	case []byte:
		buf.Write(b)
		contentType = "image/png" // what a phone says; the server reads the content
	default:
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{c.t, rr.Code, rr.Body.Bytes()}
}

func (c *cafe) must(who *actor.Actor, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.do(who, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

// The helpers below make things through the API, as a page would.

func (c *cafe) menu(who *actor.Actor, name string, branch *uuid.UUID) menus.MenuSummary {
	c.t.Helper()
	var m menus.MenuSummary
	c.must(who, "POST", "/menus", map[string]any{"name": name, "branch_id": branch}, 201).decode(&m)
	return m
}

func (c *cafe) category(who *actor.Actor, menu uuid.UUID, name string) menus.MenuCategory {
	c.t.Helper()
	var cat menus.MenuCategory
	c.must(who, "POST", "/menus/"+menu.String()+"/categories", map[string]any{"name": name}, 201).decode(&cat)
	return cat
}

func (c *cafe) item(who *actor.Actor, menu, category uuid.UUID, name string, cents int64) menus.MenuItem {
	c.t.Helper()
	var i menus.MenuItem
	c.must(who, "POST", "/menus/"+menu.String()+"/items", map[string]any{"category_id": category, "name": name, "price_cents": cents}, 201).decode(&i)
	return i
}

func (c *cafe) read(who *actor.Actor, path string) menus.Menu {
	c.t.Helper()
	var m menus.Menu
	c.must(who, "GET", path, nil, 200).decode(&m)
	return m
}

func names(m menus.Menu) (cats, items []string) {
	for _, x := range m.Categories {
		cats = append(cats, x.Name)
	}
	for _, x := range m.Items {
		items = append(items, x.Name)
	}
	return cats, items
}

func same(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestMakingMenus(t *testing.T) {
	c := newCafe(t)

	shared := c.menu(c.sara, "Entoto menu", nil)
	if shared.BranchID != nil || shared.SourceMenuID != nil || !shared.Active {
		t.Errorf("a shared menu: %+v", shared)
	}
	bole := c.menu(c.sara, "Bole menu", &c.bole)
	if bole.BranchID == nil || *bole.BranchID != c.bole {
		t.Errorf("Bole's menu: %+v", bole)
	}
	// A branch serves from one menu.
	if a := c.do(c.sara, "POST", "/menus", map[string]any{"name": "Second", "branch_id": c.bole}); a.status != 409 || a.code() != menus.CodeBranchHasMenu {
		t.Errorf("a second menu switched on: %d %s", a.status, a.body)
	}
	// branch_id must be sent: null makes a shared menu, never a missing one.
	if a := c.do(c.sara, "POST", "/menus", map[string]any{"name": "Oops"}); a.status != 422 {
		t.Errorf("no branch_id: %d %s", a.status, a.body)
	} else if f, code := a.field(); f != "branch_id" || code != "required" {
		t.Errorf("no branch_id: %s %s", f, code)
	}
	// Another branch, no such branch, and a waiter.
	c.must(c.sara, "POST", "/menus", map[string]any{"name": "Piassa", "branch_id": c.piassa}, 404)
	c.must(c.owner, "POST", "/menus", map[string]any{"name": "Nowhere", "branch_id": uuid.New()}, 404)
	c.must(c.dawit, "POST", "/menus", map[string]any{"name": "Mine", "branch_id": c.bole}, 403)
	piassa := c.menu(c.owner, "Piassa menu", &c.piassa)

	// Sara lists the shared menus and Bole's; the owner, all; by name.
	var list menus.MenuSummaryList
	c.must(c.sara, "GET", "/menus", nil, 200).decode(&list)
	if len(list.Menus) != 2 || list.Menus[0].ID != bole.ID || list.Menus[1].ID != shared.ID {
		t.Errorf("Sara's menus: %+v", list.Menus)
	}
	c.must(c.owner, "GET", "/menus", nil, 200).decode(&list)
	if len(list.Menus) != 3 || list.Menus[2].ID != piassa.ID {
		t.Errorf("the owner's menus: %+v", list.Menus)
	}

	// Switched off, Bole has no menu; then a new one may be switched on,
	// and the old one may not come back beside it.
	path := "/menus/" + bole.ID.String()
	c.must(c.sara, "PATCH", path, map[string]any{"active": false, "name": "Old Bole menu"}, 200)
	c.must(c.dawit, "GET", "/branches/"+c.bole.String()+"/menu", nil, 404)
	c.menu(c.sara, "New Bole menu", &c.bole)
	if a := c.do(c.sara, "PATCH", path, map[string]any{"active": true}); a.status != 409 || a.code() != menus.CodeBranchHasMenu {
		t.Errorf("switching the old menu back on: %d %s", a.status, a.body)
	}

	// Another branch's menu looks like no menu.
	c.must(c.meron, "GET", path, nil, 404)
	c.must(c.meron, "PATCH", path, map[string]any{"name": "x"}, 404)
	c.must(c.sara, "GET", "/menus/"+uuid.NewString(), nil, 404)
}

func TestCategoriesAndItems(t *testing.T) {
	c := newCafe(t)
	m := c.menu(c.sara, "Bole menu", &c.bole)
	menuPath := "/menus/" + m.ID.String()

	drinks := c.category(c.sara, m.ID, "Hot drinks")
	food := c.category(c.sara, m.ID, "Food")
	if drinks.SortOrder != 0 || food.SortOrder != 1 || drinks.NameAm != nil {
		t.Errorf("categories: %+v %+v", drinks, food)
	}
	// Breakfast goes first.
	var breakfast menus.MenuCategory
	c.must(c.sara, "POST", menuPath+"/categories", map[string]any{"name": " Breakfast ", "name_am": "ቁርስ", "sort_order": 0}, 201).decode(&breakfast)
	if breakfast.Name != "Breakfast" || breakfast.NameAm == nil || *breakfast.NameAm != "ቁርስ" {
		t.Errorf("breakfast: %+v", breakfast)
	}

	macchiato := c.item(c.sara, m.ID, drinks.ID, "Macchiato", 2500)
	tea := c.item(c.sara, m.ID, drinks.ID, "Tea", 1500)
	tibs := c.item(c.sara, m.ID, food.ID, "Tibs", 18000)
	if macchiato.SortOrder != 0 || tea.SortOrder != 1 || tibs.SortOrder != 0 {
		t.Errorf("items are not put after the last one of their category: %d %d %d", macchiato.SortOrder, tea.SortOrder, tibs.SortOrder)
	}
	if len(macchiato.Sizes) != 0 || len(macchiato.Options) != 0 || macchiato.PhotoURL != nil || macchiato.SoldOut || !macchiato.Active {
		t.Errorf("a new item: %+v", macchiato)
	}

	// A category of another menu, a price out of range, no price.
	other := c.menu(c.sara, "Shared", nil)
	otherCat := c.category(c.sara, other.ID, "Elsewhere")
	for name, body := range map[string]map[string]any{
		"category_id": {"category_id": otherCat.ID, "name": "x", "price_cents": 1},
		"price_cents": {"category_id": drinks.ID, "name": "x", "price_cents": 100_000_001},
	} {
		a := c.do(c.sara, "POST", menuPath+"/items", body)
		if f, _ := a.field(); a.status != 422 || f != name {
			t.Errorf("a wrong %s: %d %s", name, a.status, a.body)
		}
	}
	if a := c.do(c.sara, "POST", menuPath+"/items", map[string]any{"category_id": drinks.ID, "name": "x"}); a.status != 422 {
		t.Errorf("no price: %d %s", a.status, a.body)
	}

	// The waiter app reads the menu in the order it shows.
	got := c.read(c.dawit, "/branches/"+c.bole.String()+"/menu")
	cats, items := names(got)
	if !same(cats, []string{"Breakfast", "Hot drinks", "Food"}) || !same(items, []string{"Macchiato", "Tea", "Tibs"}) {
		t.Errorf("the menu's order: %v %v", cats, items)
	}

	// An item is repriced, marked sold out, given an Amharic name, moved.
	var changed menus.MenuItem
	c.must(c.sara, "PATCH", "/menu-items/"+tea.ID.String(), map[string]any{"price_cents": 1800, "sold_out": true, "name_am": "ሻይ"}, 200).decode(&changed)
	if changed.PriceCents != 1800 || !changed.SoldOut || changed.NameAm == nil || changed.Sizes == nil {
		t.Errorf("the changed tea: %+v", changed)
	}
	c.must(c.sara, "PATCH", "/menu-items/"+tea.ID.String(), map[string]any{"name_am": nil, "category_id": breakfast.ID}, 200).decode(&changed)
	if changed.NameAm != nil || changed.CategoryID != breakfast.ID {
		t.Errorf("tea after clearing and moving: %+v", changed)
	}
	if a := c.do(c.sara, "PATCH", "/menu-items/"+tea.ID.String(), map[string]any{"category_id": otherCat.ID}); a.status != 422 {
		t.Errorf("moving to another menu's category: %d %s", a.status, a.body)
	}
	c.must(c.sara, "PATCH", "/menu-categories/"+food.ID.String(), map[string]any{"active": false, "name_am": "ምግብ"}, 200)

	// The manager reads everything, switched off or not.
	got = c.read(c.sara, menuPath)
	if len(got.Categories) != 3 || got.Categories[2].Active || got.Categories[2].NameAm == nil {
		t.Errorf("the categories after the changes: %+v", got.Categories)
	}

	// Another branch reaches none of it.
	c.must(c.meron, "POST", menuPath+"/categories", map[string]any{"name": "x"}, 404)
	c.must(c.meron, "POST", menuPath+"/items", map[string]any{"category_id": drinks.ID, "name": "x", "price_cents": 1}, 404)
	c.must(c.meron, "PATCH", "/menu-categories/"+drinks.ID.String(), map[string]any{"name": "x"}, 404)
	c.must(c.meron, "PATCH", "/menu-items/"+tibs.ID.String(), map[string]any{"name": "x"}, 404)
	c.must(c.meron, "GET", "/branches/"+c.bole.String()+"/menu", nil, 404)
	c.must(c.dawit, "PATCH", "/menu-items/"+tibs.ID.String(), map[string]any{"sold_out": true}, 403)
}

// GOO-127's "done when": editing a branch copy changes neither the shared
// menu nor other branches. And giving again adds only what is new (point 9).
func TestGivingASharedMenu(t *testing.T) {
	c := newCafe(t)
	shared := c.menu(c.owner, "Entoto menu", nil)
	drinks := c.category(c.owner, shared.ID, "Hot drinks")
	food := c.category(c.owner, shared.ID, "Food")
	macchiato := c.item(c.owner, shared.ID, drinks.ID, "Macchiato", 2500)
	c.item(c.owner, shared.ID, food.ID, "Tibs", 18000)
	off := c.item(c.owner, shared.ID, food.ID, "Kitfo", 20000)
	c.must(c.owner, "PATCH", "/menu-items/"+off.ID.String(), map[string]any{"active": false}, 200)
	// Sizes and options come with GOO-152's routes; a gift copies them already.
	c.exec(`INSERT INTO item_sizes (menu_id, item_id, name, price_cents) VALUES ($1, $2, 'Large', 3500)`, shared.ID, macchiato.ID)
	c.exec(`INSERT INTO item_options (menu_id, item_id, name, extra_price_cents) VALUES ($1, $2, 'Extra shot', 500)`, shared.ID, macchiato.ID)
	// Kazanchis already has its own menu.
	c.menu(c.owner, "Kazanchis menu", &c.kazanchis)

	give := func(who *actor.Actor, branches ...uuid.UUID) menus.GiveResult {
		t.Helper()
		var res menus.GiveResult
		c.must(who, "POST", "/menus/"+shared.ID.String()+"/give", map[string]any{"branch_ids": branches}, 200).decode(&res)
		return res
	}
	res := give(c.owner, c.bole, c.piassa, c.kazanchis)
	if len(res.Results) != 3 {
		t.Fatalf("results: %+v", res.Results)
	}
	for i, want := range []struct {
		branch  uuid.UUID
		outcome string
		items   int64
	}{{c.bole, "created", 2}, {c.piassa, "created", 2}, {c.kazanchis, "refused", 0}} {
		got := res.Results[i]
		if got.BranchID != want.branch || got.Outcome != want.outcome || got.ItemsAdded != want.items || (got.MenuID == nil) != (want.outcome == "refused") {
			t.Errorf("result %d: %+v, want %+v", i, got, want)
		}
	}
	boleMenu := c.read(c.sara, "/branches/"+c.bole.String()+"/menu")
	if boleMenu.SourceMenuID == nil || *boleMenu.SourceMenuID != shared.ID || boleMenu.Name != "Entoto menu" {
		t.Errorf("Bole's copy: %+v", boleMenu)
	}
	cats, items := names(boleMenu)
	if !same(cats, []string{"Hot drinks", "Food"}) || !same(items, []string{"Macchiato", "Tibs"}) {
		t.Errorf("Bole's copy holds %v %v", cats, items)
	}
	boleMacchiato := boleMenu.Items[0]
	if len(boleMacchiato.Sizes) != 1 || len(boleMacchiato.Options) != 1 || boleMacchiato.ID == macchiato.ID {
		t.Errorf("Bole's macchiato: %+v", boleMacchiato)
	}

	// Bole reprices its macchiato and drops its Food.
	c.must(c.sara, "PATCH", "/menu-items/"+boleMacchiato.ID.String(), map[string]any{"price_cents": 3000, "name": "Bole macchiato"}, 200)
	c.must(c.sara, "PATCH", "/menu-categories/"+boleMenu.Categories[1].ID.String(), map[string]any{"active": false}, 200)
	if got := c.read(c.owner, "/menus/"+shared.ID.String()); got.Items[0].PriceCents != 2500 || got.Items[0].Name != "Macchiato" || !got.Categories[1].Active {
		t.Errorf("the shared menu changed with Bole's copy: %+v", got)
	}
	if got := c.read(c.meron, "/branches/"+c.piassa.String()+"/menu"); got.Items[0].PriceCents != 2500 || !got.Categories[1].Active {
		t.Errorf("Piassa's copy changed with Bole's: %+v", got)
	}

	// The shared menu gains an item and a size; Sara gives it to Bole again.
	c.item(c.owner, shared.ID, drinks.ID, "Tea", 1500)
	c.exec(`INSERT INTO item_sizes (menu_id, item_id, name, price_cents) VALUES ($1, $2, 'Small', 2000)`, shared.ID, macchiato.ID)
	res = give(c.sara, c.bole)
	if r := res.Results[0]; r.Outcome != "updated" || r.ItemsAdded != 1 || *r.MenuID != boleMenu.ID {
		t.Errorf("giving again: %+v", r)
	}
	again := c.read(c.sara, "/branches/"+c.bole.String()+"/menu")
	_, items = names(again)
	if !same(items, []string{"Bole macchiato", "Tea", "Tibs"}) {
		t.Errorf("after giving again: %v", items)
	}
	if again.Items[0].PriceCents != 3000 || len(again.Items[0].Sizes) != 2 || again.Categories[1].Active {
		t.Errorf("Bole's own edits were not kept, or the new size is missing: %+v %+v", again.Items[0], again.Categories[1])
	}
	// Given a third time, nothing is new.
	if r := give(c.sara, c.bole).Results[0]; r.ItemsAdded != 0 {
		t.Errorf("a third gift added %d items", r.ItemsAdded)
	}

	// A manager gives to the manager's own branch only; a branch's own menu
	// cannot be given; a branch named twice is refused.
	c.must(c.sara, "POST", "/menus/"+shared.ID.String()+"/give", map[string]any{"branch_ids": []uuid.UUID{c.bole, c.piassa}}, 404)
	if a := c.do(c.owner, "POST", "/menus/"+again.ID.String()+"/give", map[string]any{"branch_ids": []uuid.UUID{c.piassa}}); a.status != 409 || a.code() != apierr.CodeConflict {
		t.Errorf("giving a branch's menu: %d %s", a.status, a.body)
	}
	c.must(c.owner, "POST", "/menus/"+shared.ID.String()+"/give", map[string]any{"branch_ids": []uuid.UUID{c.bole, c.bole}}, 422)
	c.must(c.owner, "POST", "/menus/"+shared.ID.String()+"/give", map[string]any{"branch_ids": []uuid.UUID{}}, 422)
}

// Every change is logged in the branch it belongs to; a shared menu's in
// none.
func TestTheLog(t *testing.T) {
	c := newCafe(t)
	shared := c.menu(c.sara, "Entoto menu", nil)
	cat := c.category(c.sara, shared.ID, "Hot drinks")
	item := c.item(c.sara, shared.ID, cat.ID, "Macchiato", 2500)
	c.must(c.sara, "PATCH", "/menu-items/"+item.ID.String(), map[string]any{"price_cents": 2600}, 200)
	c.must(c.sara, "POST", "/menus/"+shared.ID.String()+"/give", map[string]any{"branch_ids": []uuid.UUID{c.bole}}, 200)

	rows, err := c.db.Query(context.Background(), `SELECT action, staff_id, branch_id, details->>'outcome' FROM audit_log ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type entry struct {
		action  string
		by      uuid.UUID
		branch  *uuid.UUID
		outcome *string
	}
	var got []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.action, &e.by, &e.branch, &e.outcome); err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	want := []string{"menu.created", "menu_category.created", "menu_item.created", "menu_item.updated", "menu.given"}
	if len(got) != len(want) {
		t.Fatalf("the log: %+v", got)
	}
	for i, action := range want {
		e := got[i]
		inBole := e.branch != nil && *e.branch == c.bole
		if e.action != action || e.by != c.saraID || inBole != (action == "menu.given") || (e.branch != nil && !inBole) {
			t.Errorf("entry %d: %+v, want %s by Sara", i+1, e, action)
		}
	}
	if o := got[4].outcome; o == nil || *o != "created" {
		t.Errorf("the gift's outcome: %v", o)
	}
}

// actions is the audit log of one branch, or of no branch (nil), oldest
// first.
func (c *cafe) actions(branch *uuid.UUID) []string {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(), `SELECT action FROM audit_log WHERE branch_id IS NOT DISTINCT FROM $1 ORDER BY seq`, branch)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// GOO-152's "done when", first half: an item with 2 sizes and 3 options is
// saved.
func TestSizesAndOptions(t *testing.T) {
	c := newCafe(t)
	m := c.menu(c.sara, "Bole menu", &c.bole)
	cat := c.category(c.sara, m.ID, "Hot drinks")
	macchiato := c.item(c.sara, m.ID, cat.ID, "Macchiato", 2500)
	itemPath := "/menu-items/" + macchiato.ID.String()

	var small, large menus.ItemSize
	c.must(c.sara, "POST", itemPath+"/sizes", map[string]any{"name": "Small", "price_cents": 2000}, 201).decode(&small)
	c.must(c.sara, "POST", itemPath+"/sizes", map[string]any{"name": " Large ", "name_am": "ትልቅ", "price_cents": 3500}, 201).decode(&large)
	if small.ItemID != macchiato.ID || small.SortOrder != 0 || large.SortOrder != 1 || large.Name != "Large" || !large.Active {
		t.Errorf("sizes: %+v %+v", small, large)
	}
	var sugar menus.ItemOption
	c.must(c.sara, "POST", itemPath+"/options", map[string]any{"name": "Extra shot", "extra_price_cents": 500}, 201)
	c.must(c.sara, "POST", itemPath+"/options", map[string]any{"name": "No sugar"}, 201).decode(&sugar)
	c.must(c.sara, "POST", itemPath+"/options", map[string]any{"name": "Oat milk", "extra_price_cents": 800, "sort_order": 0}, 201)
	if sugar.ExtraPriceCents != 0 || sugar.SortOrder != 1 {
		t.Errorf("an option with no extra price: %+v", sugar)
	}

	// The waiter app reads them in the order it shows.
	got := c.read(c.dawit, "/branches/"+c.bole.String()+"/menu").Items[0]
	var sizes, options []string
	for _, s := range got.Sizes {
		sizes = append(sizes, s.Name)
	}
	for _, o := range got.Options {
		options = append(options, o.Name)
	}
	if !same(sizes, []string{"Small", "Large"}) || !same(options, []string{"Extra shot", "Oat milk", "No sugar"}) {
		t.Errorf("the macchiato's sizes %v and options %v", sizes, options)
	}

	// Changed, cleared, switched off.
	var changed menus.ItemSize
	c.must(c.sara, "PATCH", "/item-sizes/"+large.ID.String(), map[string]any{"price_cents": 3800, "name_am": nil}, 200).decode(&changed)
	if changed.PriceCents != 3800 || changed.NameAm != nil || changed.Name != "Large" {
		t.Errorf("the changed size: %+v", changed)
	}
	var off menus.ItemOption
	c.must(c.sara, "PATCH", "/item-options/"+sugar.ID.String(), map[string]any{"active": false, "extra_price_cents": 100}, 200).decode(&off)
	if off.Active || off.ExtraPriceCents != 100 {
		t.Errorf("the changed option: %+v", off)
	}

	// Wrong bodies.
	for _, tc := range []struct {
		method, path string
		body         map[string]any
		field        string
	}{
		{"POST", itemPath + "/sizes", map[string]any{"name": "Medium"}, "price_cents"},
		{"POST", itemPath + "/sizes", map[string]any{"name": "Huge", "price_cents": 100_000_001}, "price_cents"},
		{"POST", itemPath + "/options", map[string]any{"name": " "}, "name"},
		{"POST", itemPath + "/options", map[string]any{"name": "Honey", "extra_price_cents": -1}, "extra_price_cents"},
		{"PATCH", "/item-sizes/" + small.ID.String(), map[string]any{"sort_order": -1}, "sort_order"},
		{"PATCH", "/item-options/" + sugar.ID.String(), map[string]any{"extra_price_cents": -5}, "extra_price_cents"},
	} {
		a := c.do(c.sara, tc.method, tc.path, tc.body)
		if f, _ := a.field(); a.status != 422 || f != tc.field {
			t.Errorf("%s %s %v: %d %s, want 422 on %s", tc.method, tc.path, tc.body, a.status, a.body, tc.field)
		}
	}

	// Another branch reaches none of it; a waiter changes nothing.
	c.must(c.meron, "POST", itemPath+"/sizes", map[string]any{"name": "x", "price_cents": 1}, 404)
	c.must(c.meron, "POST", itemPath+"/options", map[string]any{"name": "x"}, 404)
	c.must(c.meron, "PATCH", "/item-sizes/"+small.ID.String(), map[string]any{"name": "x"}, 404)
	c.must(c.meron, "PATCH", "/item-options/"+sugar.ID.String(), map[string]any{"name": "x"}, 404)
	c.must(c.sara, "PATCH", "/item-sizes/"+uuid.NewString(), map[string]any{"name": "x"}, 404)
	c.must(c.dawit, "POST", itemPath+"/options", map[string]any{"name": "x"}, 403)

	want := []string{
		"menu.created", "menu_category.created", "menu_item.created",
		"item_size.created", "item_size.created",
		"item_option.created", "item_option.created", "item_option.created",
		"item_size.updated", "item_option.updated",
	}
	if got := c.actions(&c.bole); !same(got, want) {
		t.Errorf("Bole's log: %v", got)
	}
}

func photo(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 6))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func (c *cafe) files() []string {
	c.t.Helper()
	entries, err := os.ReadDir(c.photoDir)
	if err != nil {
		c.t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// GOO-152's "done when", second half: an oversized photo is refused. And a
// branch's copy shows the shared photo until the branch sets its own.
func TestPhotos(t *testing.T) {
	c := newCafe(t)
	shared := c.menu(c.owner, "Entoto menu", nil)
	cat := c.category(c.owner, shared.ID, "Food")
	tibs := c.item(c.owner, shared.ID, cat.ID, "Tibs", 18000)

	var item menus.MenuItem
	c.must(c.owner, "PUT", "/menu-items/"+tibs.ID.String()+"/photo", photo(t), 200).decode(&item)
	if item.PhotoURL == nil || !regexp.MustCompile(`^/photos/[a-z2-7]{26}\.png$`).MatchString(*item.PhotoURL) {
		t.Fatalf("photo_url: %v", item.PhotoURL)
	}
	sharedPhoto := *item.PhotoURL

	c.must(c.owner, "POST", "/menus/"+shared.ID.String()+"/give", map[string]any{"branch_ids": []uuid.UUID{c.bole}}, 200)
	boleTibs := c.read(c.sara, "/branches/"+c.bole.String()+"/menu").Items[0]
	if boleTibs.PhotoURL == nil || *boleTibs.PhotoURL != sharedPhoto {
		t.Errorf("Bole's copy shows %v, want the shared photo", boleTibs.PhotoURL)
	}
	bolePath := "/menu-items/" + boleTibs.ID.String() + "/photo"
	c.must(c.sara, "PUT", bolePath, photo(t), 200).decode(&item)
	if *item.PhotoURL == sharedPhoto {
		t.Error("Bole's new photo has the shared photo's name")
	}
	c.must(c.sara, "DELETE", bolePath, nil, 204)
	c.must(c.sara, "DELETE", bolePath, nil, 204) // no photo: the same answer
	if got := c.read(c.sara, "/branches/"+c.bole.String()+"/menu").Items[0].PhotoURL; got != nil {
		t.Errorf("Bole's photo after removing it: %v", *got)
	}
	if got := c.read(c.owner, "/menus/"+shared.ID.String()).Items[0].PhotoURL; got == nil || *got != sharedPhoto {
		t.Errorf("the shared photo changed with Bole's: %v", got)
	}

	// Refused: none of these leaves a file, and none removed one.
	before := c.files()
	if a := c.do(c.sara, "PUT", bolePath, []byte("<svg>not a photo</svg>")); a.status != 422 || a.code() != menus.CodePhotoNotAllowed {
		t.Errorf("not a picture: %d %s", a.status, a.body)
	}
	if a := c.do(c.sara, "PUT", bolePath, make([]byte, photos.MaxBytes+1)); a.status != 413 || a.code() != apierr.CodeBodyTooLarge {
		t.Errorf("an oversized photo: %d %s", a.status, a.body)
	}
	c.must(c.meron, "PUT", bolePath, photo(t), 404)
	c.must(c.meron, "DELETE", bolePath, nil, 404)
	c.must(c.dawit, "PUT", bolePath, photo(t), 403)
	if after := c.files(); len(before) != 2 || !slices.Equal(before, after) {
		t.Errorf("the photos folder held %v, then %v", before, after)
	}

	if got := c.actions(nil); !same(got, []string{"menu.created", "menu_category.created", "menu_item.created", "menu_item.photo_set"}) {
		t.Errorf("the shared menu's log: %v", got)
	}
	if got := c.actions(&c.bole); !same(got, []string{"menu.given", "menu_item.photo_set", "menu_item.photo_removed"}) {
		t.Errorf("Bole's log: %v", got)
	}
}
