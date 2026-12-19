package guest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/guest"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
)

// The codes of the tables below.
const (
	sevenCode = "AAAAAAAAAAAAAAAAAAAAAAAAA7" // Bole, Terrace, table 7
	threeCode = "AAAAAAAAAAAAAAAAAAAAAAAAA3" // Bole, Upstairs, table 3: no Amharic name
)

// newCafe makes a cafe with one branch, two areas and two tables, straight
// in the database.
func newCafe(t *testing.T) *db.DB {
	t.Helper()
	database := dbtest.New(t)
	bole, terrace, upstairs := uuid.New(), uuid.New(), uuid.New()
	exec(t, database, `INSERT INTO cafe (name, languages, calendar, vat_rate_bp) VALUES ('Entoto Cafe', ARRAY['am', 'en'], 'ethiopian', 1500)`)
	exec(t, database, `INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, bole)
	exec(t, database, `INSERT INTO areas (id, branch_id, name, name_am) VALUES ($1, $3, 'Terrace', 'በረንዳ'), ($2, $3, 'Upstairs', NULL)`,
		terrace, upstairs, bole)
	exec(t, database, `INSERT INTO tables (branch_id, area_id, number, sticker_code) VALUES ($1, $2, 7, $4), ($1, $3, 3, $5)`,
		bole, terrace, upstairs, sevenCode, threeCode)
	return database
}

func exec(t *testing.T, database *db.DB, sql string, args ...any) {
	t.Helper()
	if _, err := database.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// open asks what a sticker code opens, with no login.
func open(t *testing.T, database *db.DB, code string) (int, []byte) {
	t.Helper()
	root := httpx.NewRouter()
	guest.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(nil)), database)
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/guest/tables/"+code, nil))
	return rr.Code, rr.Body.Bytes()
}

func TestASticker(t *testing.T) {
	database := newCafe(t)

	status, body := open(t, database, sevenCode)
	if status != 200 {
		t.Fatalf("status %d: %s", status, body)
	}
	var got guest.Table
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields() // exactly the contract's fields
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	am := "በረንዳ"
	want := guest.Table{
		Cafe:   guest.Cafe{Name: "Entoto Cafe", Languages: []string{"am", "en"}},
		Branch: guest.Branch{Name: "Bole"},
		Table:  guest.TableInfo{Number: 7, AreaName: "Terrace", AreaNameAm: &am},
		Menu:   guest.Menu{Categories: []guest.MenuCategory{}, Items: []guest.MenuItem{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// Empty lists are [], and a missing Amharic name is null: never left out.
	if !strings.Contains(string(body), `"menu":{"categories":[],"items":[]}`) {
		t.Errorf("the menu is not two empty lists: %s", body)
	}
	_, body = open(t, database, threeCode)
	if !strings.Contains(string(body), `"area_name_am":null`) {
		t.Errorf("no Amharic name is not null: %s", body)
	}
	if !strings.Contains(string(body), `"logo_url":null`) || !strings.Contains(string(body), `"cover_url":null`) ||
		!strings.Contains(string(body), `"branch":{"name":"Bole","name_am":null`) {
		t.Errorf("no logo, cover or Amharic branch name is not null: %s", body)
	}

	// The cafe's logo, the branch's cover and Amharic name (the website's
	// handoff, C4).
	exec(t, database, `UPDATE cafe SET logo = 'logo.webp'`)
	exec(t, database, `UPDATE branches SET name_am = 'ቦሌ', cover = 'cover.webp'`)
	_, body = open(t, database, sevenCode)
	got = guest.Table{}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Cafe.LogoURL == nil || *got.Cafe.LogoURL != "/photos/logo.webp" || got.Branch.NameAm == nil || *got.Branch.NameAm != "ቦሌ" ||
		got.Branch.CoverURL == nil || *got.Branch.CoverURL != "/photos/cover.webp" {
		t.Errorf("with a logo, a cover and an Amharic name: %+v %+v", got.Cafe, got.Branch)
	}
}

// Whatever the reason, a sticker that opens nothing answers the same.
func TestAStickerThatOpensNothing(t *testing.T) {
	for _, c := range []struct {
		name, code, sql string
	}{
		{"a code that never existed", "BBBBBBBBBBBBBBBBBBBBBBBBB7", ""},
		{"a code too short to be one", "AAAA", ""},
		{"a code too long to be one", strings.Repeat("A", 65), ""},
		{"a replaced code", sevenCode, `UPDATE tables SET sticker_code = 'CCCCCCCCCCCCCCCCCCCCCCCCC7' WHERE number = 7`},
		{"a table switched off", sevenCode, `UPDATE tables SET active = false WHERE number = 7`},
		{"an area switched off", sevenCode, `UPDATE areas SET active = false WHERE name = 'Terrace'`},
		{"a branch switched off", sevenCode, `UPDATE branches SET active = false`},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := newCafe(t)
			if c.sql != "" {
				exec(t, database, c.sql)
			}
			status, body := open(t, database, c.code)
			if status != 404 || !strings.Contains(string(body), "This sticker opens no table.") {
				t.Errorf("status %d: %s; want 404, with the same message every time", status, body)
			}
		})
	}
}

// The guest sees the menu the branch serves from, and on it only what is
// switched on, in the menu's order. A sold-out item is shown, marked.
func TestTheGuestsMenu(t *testing.T) {
	database := newCafe(t)
	var bole uuid.UUID
	if err := database.QueryRow(context.Background(), `SELECT id FROM branches`).Scan(&bole); err != nil {
		t.Fatal(err)
	}
	menu, oldMenu, shared := uuid.New(), uuid.New(), uuid.New()
	drinks, food, gone, oldCat, sharedCat := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	macchiato, tea, hidden, tibs, ghost, oldItem, sharedItem := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	small, large, huge, shot, noSugar := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(t, database, `INSERT INTO menus (id, branch_id, name, active) VALUES ($1, $4, 'Entoto', true), ($2, $4, 'Old menu', false), ($3, NULL, 'Shared', true)`,
		menu, oldMenu, shared, bole)
	exec(t, database, `INSERT INTO menu_categories (id, menu_id, name, name_am, sort_order, active) VALUES
		($1, $6, 'Food',       NULL,      1, true),
		($2, $6, 'Hot drinks', 'ትኩስ መጠጥ', 0, true),
		($3, $6, 'Gone',       NULL,      2, false),
		($4, $7, 'Old',        NULL,      0, true),
		($5, $8, 'Shared',     NULL,      0, true)`,
		food, drinks, gone, oldCat, sharedCat, menu, oldMenu, shared)
	exec(t, database, `INSERT INTO menu_items (id, menu_id, category_id, name, price_cents, photo, sold_out, sort_order, active) VALUES
		($1, $8, $10, 'Macchiato', 2500,  NULL,      false, 0, true),
		($2, $8, $10, 'Tea',       1500,  'tea.jpg', true,  1, true),
		($3, $8, $10, 'Hidden',    100,   NULL,      false, 2, false),
		($4, $8, $11, 'Tibs',      18000, NULL,      false, 0, true),
		($5, $8, $12, 'Ghost',     100,   NULL,      false, 0, true),
		($6, $9, $13, 'Old item',  100,   NULL,      false, 0, true),
		($7, $14, $15, 'Shared item', 100, NULL,     false, 0, true)`,
		macchiato, tea, hidden, tibs, ghost, oldItem, sharedItem, menu, oldMenu, drinks, food, gone, oldCat, shared, sharedCat)
	exec(t, database, `UPDATE menu_items SET description = 'Spiced', description_am = 'ቅመም', fasting = true, popular = true, option_choice = 'one' WHERE id = $1`, tibs)
	// A drink says nothing of fasting, whatever is stored on it.
	exec(t, database, `UPDATE menu_categories SET kind = 'drink' WHERE id = $1`, drinks)
	exec(t, database, `UPDATE menu_items SET fasting = true WHERE id = $1`, tea)
	exec(t, database, `INSERT INTO item_sizes (id, menu_id, item_id, name, price_cents, sort_order, active) VALUES
		($1, $4, $5, 'Large', 3500, 1, true),
		($2, $4, $5, 'Small', 2500, 0, true),
		($3, $4, $5, 'Huge',  5000, 2, false)`, large, small, huge, menu, macchiato)
	exec(t, database, `INSERT INTO item_options (id, menu_id, item_id, name, extra_price_cents, active) VALUES
		($1, $3, $4, 'Extra shot', 500, true),
		($2, $3, $4, 'No sugar',   0,   false)`, shot, noSugar, menu, macchiato)

	status, body := open(t, database, sevenCode)
	if status != 200 {
		t.Fatalf("status %d: %s", status, body)
	}
	var got guest.Table
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	am, photo, spiced, spicedAm, fasting := "ትኩስ መጠጥ", "/photos/tea.jpg", "Spiced", "ቅመም", true
	want := guest.Menu{
		Categories: []guest.MenuCategory{{ID: drinks, Name: "Hot drinks", NameAm: &am}, {ID: food, Name: "Food"}},
		Items: []guest.MenuItem{
			{
				ID: macchiato, CategoryID: drinks, Name: "Macchiato", PriceCents: 2500,
				Sizes:        []guest.ItemSize{{ID: small, Name: "Small", PriceCents: 2500}, {ID: large, Name: "Large", PriceCents: 3500}},
				Options:      []guest.Option{{ID: shot, Name: "Extra shot", ExtraPriceCents: 500}},
				OptionChoice: "many",
			},
			{ID: tea, CategoryID: drinks, Name: "Tea", PriceCents: 1500, PhotoURL: &photo, SoldOut: true, Sizes: []guest.ItemSize{}, Options: []guest.Option{}, OptionChoice: "many"},
			{
				ID: tibs, CategoryID: food, Name: "Tibs", PriceCents: 18000, Sizes: []guest.ItemSize{}, Options: []guest.Option{},
				Description: &spiced, DescriptionAm: &spicedAm, Fasting: &fasting, Popular: true, OptionChoice: "one",
			},
		},
	}
	if !reflect.DeepEqual(got.Menu, want) {
		t.Errorf("the menu:\n got %+v\nwant %+v", got.Menu, want)
	}
	if n := strings.Count(string(body), `"fasting":null`); n != 2 {
		t.Errorf("%d dishes say fasting null, want the 2 drinks: %s", n, body)
	}

	// A branch whose menu is switched off shows an empty menu; the table
	// still opens.
	exec(t, database, `UPDATE menus SET active = false WHERE id = $1`, menu)
	if status, body := open(t, database, sevenCode); status != 200 || !strings.Contains(string(body), `"menu":{"categories":[],"items":[]}`) {
		t.Errorf("no menu switched on: %d %s", status, body)
	}
}

// A branch's menu to read, with no table ("See what guests see").
func TestABranchsMenuToRead(t *testing.T) {
	database := newCafe(t)
	ask := func(path string) (int, []byte) {
		root := httpx.NewRouter()
		guest.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(nil)), database)
		rr := httptest.NewRecorder()
		root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/guest/branches/"+path+"/menu", nil))
		return rr.Code, rr.Body.Bytes()
	}
	var bole uuid.UUID
	if err := database.QueryRow(context.Background(), `SELECT id FROM branches`).Scan(&bole); err != nil {
		t.Fatal(err)
	}
	menu, food := uuid.New(), uuid.New()
	exec(t, database, `INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Bole menu')`, menu, bole)
	exec(t, database, `INSERT INTO menu_categories (id, menu_id, name) VALUES ($1, $2, 'Food')`, food, menu)
	exec(t, database, `INSERT INTO menu_items (menu_id, category_id, name, price_cents, fasting) VALUES
		($1, $2, 'Shiro', 9000, true), ($1, $2, 'Injera', 1000, NULL)`, menu, food)

	status, body := ask(bole.String())
	var got guest.BranchMenu
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); status != 200 || err != nil {
		t.Fatalf("%d %v: %s", status, err, body)
	}
	if got.Cafe.Name != "Entoto Cafe" || got.Branch.Name != "Bole" || len(got.Menu.Categories) != 1 || len(got.Menu.Items) != 2 {
		t.Errorf("the menu: %s", body)
	}
	// Injera says nothing of fasting; Shiro does.
	if i := got.Menu.Items; i[0].Name != "Injera" || i[0].Fasting != nil || i[1].Fasting == nil || !*i[1].Fasting {
		t.Errorf("fasting: %s", body)
	}
	// The same menu as a table's.
	_, sticker := open(t, database, sevenCode)
	var table guest.Table
	if err := json.Unmarshal(sticker, &table); err != nil || !reflect.DeepEqual(table.Menu, got.Menu) {
		t.Errorf("a table shows another menu (%v): %s", err, sticker)
	}

	exec(t, database, `UPDATE branches SET active = false`)
	for _, path := range []string{bole.String(), uuid.NewString(), "bole"} {
		if status, body := ask(path); status != 404 {
			t.Errorf("%s: %d %s", path, status, body)
		}
	}
}
