package stock_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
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
	"goomcafe.et/server/internal/stock"
)

// cafe is two branches, each with its own menu, and a shared menu:
//
//	the owner
//	Bole     Sara (manager), Dawit (waiter); its menu: tibs (sizes Regular
//	         and Large; options No onion and Extra injera) and beer
//	Piassa   Meron (manager); its menu: tibs
//	shared   tibs
type cafe struct {
	t     *testing.T
	db    *db.DB
	stock *stock.Stock
	clock *clock.Fake

	bole, piassa                      uuid.UUID
	tibs, regular, large              uuid.UUID
	noOnion, extraInjera, beer        uuid.UUID
	piassaTibs, sharedTibs            uuid.UUID
	asOwner, asSara, asDawit, asMeron *actor.Actor
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	database := dbtest.New(t)
	c := &cafe{
		t: t, db: database, clock: clock.NewFake(now),
		bole: uuid.New(), piassa: uuid.New(),
		tibs: uuid.New(), regular: uuid.New(), large: uuid.New(),
		noOnion: uuid.New(), extraInjera: uuid.New(), beer: uuid.New(),
		piassaTibs: uuid.New(), sharedTibs: uuid.New(),
	}
	c.stock = stock.New(database, audit.New(c.clock), events.New(c.clock), c.clock)
	owner, sara, dawit, meron := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	c.exec(`INSERT INTO cafe (name, calendar, vat_rate_bp) VALUES ('Entoto Cafe', 'ethiopian', 1500)`)
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa)
	c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
		($1, NULL, 'owner',   'Almaz Tesfaye', '+251911234567', 'x'),
		($2, $5,   'manager', 'Sara Haile',    'M01',           'x'),
		($3, $5,   'waiter',  'Dawit Bekele',  '1042',          'x'),
		($4, $6,   'manager', 'Meron Ayele',   'M02',           'x')`,
		owner, sara, dawit, meron, c.bole, c.piassa)
	c.asOwner = &actor.Actor{StaffID: owner, Role: actor.RoleOwner}
	c.asSara = &actor.Actor{StaffID: sara, Role: actor.RoleManager, BranchID: c.bole}
	c.asDawit = &actor.Actor{StaffID: dawit, Role: actor.RoleWaiter, BranchID: c.bole}
	c.asMeron = &actor.Actor{StaffID: meron, Role: actor.RoleManager, BranchID: c.piassa}

	menu := func(branch *uuid.UUID, tibs uuid.UUID) uuid.UUID {
		m, food := uuid.New(), uuid.New()
		c.exec(`INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Menu')`, m, branch)
		c.exec(`INSERT INTO menu_categories (id, menu_id, name) VALUES ($1, $2, 'Food')`, food, m)
		c.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, price_cents) VALUES ($1, $2, $3, 'Tibs', 45000)`, tibs, m, food)
		return m
	}
	bole := menu(&c.bole, c.tibs)
	menu(&c.piassa, c.piassaTibs)
	menu(nil, c.sharedTibs)
	c.exec(`INSERT INTO item_sizes (id, menu_id, item_id, name, price_cents, sort_order) VALUES
		($1, $3, $4, 'Regular', 45000, 1), ($2, $3, $4, 'Large', 65000, 2)`, c.regular, c.large, bole, c.tibs)
	c.exec(`INSERT INTO item_options (id, menu_id, item_id, name, extra_price_cents, sort_order) VALUES
		($1, $3, $4, 'No onion', 0, 1), ($2, $3, $4, 'Extra injera', 1000, 2)`, c.noOnion, c.extraInjera, bole, c.tibs)
	c.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, price_cents)
		SELECT $1, menu_id, id, 'Beer', 9000 FROM menu_categories WHERE menu_id = $2`, c.beer, bole)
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

// fields returns the field codes of a validation_failed answer.
func (a answer) fields() map[string]string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

// decode reads the body into v, which must take exactly the body's fields:
// the contract's fields, no more.
func (a answer) decode(v any) {
	a.t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

// do calls the routes of stock as who (nil: nobody).
func (c *cafe) do(who *actor.Actor, method, path string, body any) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	api := access.NewRouter(root.Group("/api/v1"), accesstest.As(who))
	c.stock.Register(api)

	var buf bytes.Buffer
	if body != nil {
		if s, ok := body.(string); ok {
			buf.WriteString(s)
		} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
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

// must calls a route that must answer status.
func (c *cafe) must(who *actor.Actor, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.do(who, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: %d %s, want %d", method, path, a.status, a.body, status)
	}
	return a
}

// ingredient adds an ingredient to Bole, as Sara.
func (c *cafe) ingredient(name, unit string) uuid.UUID {
	c.t.Helper()
	var g stock.Ingredient
	c.must(c.asSara, "POST", "/branches/"+c.bole.String()+"/ingredients", map[string]any{"name": name, "unit": unit}, 201).decode(&g)
	return g.ID
}

// recipe sets a list of a recipe as Sara. path is "/menu-items/<id>",
// "/item-sizes/<id>" or "/item-options/<id>"; lines alternate an
// ingredient and its amount.
func (c *cafe) recipe(path string, lines ...any) stock.Recipe {
	c.t.Helper()
	var r stock.Recipe
	c.must(c.asSara, "PUT", path+"/recipe", recipeBody(lines...), 200).decode(&r)
	return r
}

func recipeBody(lines ...any) map[string]any {
	list := []map[string]any{}
	for i := 0; i < len(lines); i += 2 {
		list = append(list, map[string]any{"ingredient_id": lines[i], "amount": lines[i+1]})
	}
	return map[string]any{"lines": list}
}

// uses is what one item sold uses, by ingredient.
func (c *cafe) uses(item uuid.UUID, size *uuid.UUID, options ...uuid.UUID) map[uuid.UUID]int64 {
	c.t.Helper()
	out := map[uuid.UUID]int64{}
	err := c.db.InTx(context.Background(), func(tx db.Tx) error {
		list, err := c.stock.Uses(context.Background(), tx, item, size, options)
		for _, u := range list {
			out[u.IngredientID] = u.Amount
		}
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return out
}

func item(id uuid.UUID) string   { return "/menu-items/" + id.String() }
func size(id uuid.UUID) string   { return "/item-sizes/" + id.String() }
func option(id uuid.UUID) string { return "/item-options/" + id.String() }

// TestTibsIsEnteredAndUsed is the task's "done when": tibs = 250 g beef +
// 1 onion + 2 injera can be entered and used. With it, the ways a size and
// the options change it (point 22), and a beer, a one-ingredient recipe.
func TestTibsIsEnteredAndUsed(t *testing.T) {
	c := newCafe(t)
	beef, onion, injera := c.ingredient("Beef", "g"), c.ingredient("Onion", "piece"), c.ingredient("Injera", "piece")
	beer := c.ingredient("Bedele", "bottle")

	got := c.recipe(item(c.tibs), beef, 250, onion, 1, injera, 2)
	want := stock.Recipe{
		ItemID: c.tibs,
		Lines: []stock.RecipeLine{
			{IngredientID: beef, Name: "Beef", Unit: "g", Amount: 250},
			{IngredientID: injera, Name: "Injera", Unit: "piece", Amount: 2},
			{IngredientID: onion, Name: "Onion", Unit: "piece", Amount: 1},
		},
		Sizes: []stock.RecipeSize{
			{SizeID: c.regular, Name: "Regular", Lines: []stock.RecipeLine{}},
			{SizeID: c.large, Name: "Large", Lines: []stock.RecipeLine{}},
		},
		Options: []stock.RecipeOption{
			{OptionID: c.noOnion, Name: "No onion", Lines: []stock.RecipeLine{}},
			{OptionID: c.extraInjera, Name: "Extra injera", Lines: []stock.RecipeLine{}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the recipe set is\n  %+v\nwant\n  %+v", got, want)
	}
	var read stock.Recipe
	c.must(c.asSara, "GET", item(c.tibs)+"/recipe", nil, 200).decode(&read)
	if !reflect.DeepEqual(read, want) {
		t.Errorf("GET says\n  %+v\nwant\n  %+v", read, want)
	}

	// Used: one tibs sold takes what its recipe says.
	tibs := map[uuid.UUID]int64{beef: 250, onion: 1, injera: 2}
	if got := c.uses(c.tibs, nil); !reflect.DeepEqual(got, tibs) {
		t.Errorf("one tibs uses %v, want %v", got, tibs)
	}

	// A large tibs has lines of its own, which replace the item's; a
	// regular one has none, so it uses the item's. An option is added: no
	// onion gives it back, extra injera adds one.
	c.recipe(size(c.large), beef, 400, injera, 3)
	c.recipe(option(c.noOnion), onion, -1)
	c.recipe(option(c.extraInjera), injera, 1)
	c.recipe(item(c.beer), beer, 1)
	for name, tc := range map[string]struct {
		size    *uuid.UUID
		options []uuid.UUID
		want    map[uuid.UUID]int64
	}{
		"regular":                {&c.regular, nil, tibs},
		"large":                  {&c.large, nil, map[uuid.UUID]int64{beef: 400, injera: 3}},
		"no onion":               {nil, []uuid.UUID{c.noOnion}, map[uuid.UUID]int64{beef: 250, injera: 2}},
		"extra injera":           {nil, []uuid.UUID{c.extraInjera}, map[uuid.UUID]int64{beef: 250, onion: 1, injera: 3}},
		"large, no onion, extra": {&c.large, []uuid.UUID{c.noOnion, c.extraInjera}, map[uuid.UUID]int64{beef: 400, injera: 4}},
		"regular with both":      {&c.regular, []uuid.UUID{c.noOnion, c.extraInjera}, map[uuid.UUID]int64{beef: 250, injera: 3}},
	} {
		if got := c.uses(c.tibs, tc.size, tc.options...); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: uses %v, want %v", name, got, tc.want)
		}
	}
	if got := c.uses(c.beer, nil); !reflect.DeepEqual(got, map[uuid.UUID]int64{beer: 1}) {
		t.Errorf("a beer uses %v", got)
	}
	// An item with no recipe uses nothing.
	if got := c.uses(c.piassaTibs, nil); len(got) != 0 {
		t.Errorf("Piassa's tibs, with no recipe, uses %v", got)
	}

	// The whole recipe shows each list; an empty list clears one.
	c.must(c.asSara, "GET", item(c.tibs)+"/recipe", nil, 200).decode(&read)
	if len(read.Lines) != 3 || len(read.Sizes[0].Lines) != 0 || len(read.Sizes[1].Lines) != 2 ||
		read.Options[0].Lines[0].Amount != -1 || read.Options[1].Lines[0].Amount != 1 {
		t.Errorf("the whole recipe: %+v", read)
	}
	if r := c.recipe(size(c.large)); len(r.Sizes[1].Lines) != 0 || len(r.Lines) != 3 {
		t.Errorf("clearing the large size's lines: %+v", r)
	}
	if got := c.uses(c.tibs, &c.large); !reflect.DeepEqual(got, tibs) {
		t.Errorf("a large tibs with no lines of its own uses %v, want the item's %v", got, tibs)
	}
	// Setting a list again replaces it whole.
	if r := c.recipe(item(c.tibs), beef, 300); len(r.Lines) != 1 || r.Lines[0].Amount != 300 {
		t.Errorf("setting the item's lines again: %+v", r.Lines)
	}
}

// TestTheIngredientsOfABranch covers the stock list and its changes.
func TestTheIngredientsOfABranch(t *testing.T) {
	c := newCafe(t)
	ingredients := "/branches/" + c.bole.String() + "/ingredients"

	var beef stock.Ingredient
	c.must(c.asSara, "POST", ingredients, map[string]any{"name": " Beef ", "name_am": "ሥጋ", "unit": "g", "warn_at": 2000}, 201).decode(&beef)
	want := stock.Ingredient{ID: beef.ID, BranchID: c.bole, Name: "Beef", NameAm: beef.NameAm, Unit: "g", WarnAt: 2000, Stock: 0, Low: true, Active: true}
	if beef != want || beef.NameAm == nil || *beef.NameAm != "ሥጋ" {
		t.Errorf("the new ingredient is %+v", beef)
	}
	injera := c.ingredient("injera", "piece")

	// The list, by name whatever the case, says the stock and whether it is
	// low. Until a delivery (GOO-48), the stock is 0.
	var list stock.IngredientList
	c.must(c.asSara, "GET", ingredients, nil, 200).decode(&list)
	if len(list.Ingredients) != 2 || list.Ingredients[0].Name != "Beef" || list.Ingredients[1].ID != injera ||
		list.Ingredients[1].WarnAt != 0 || !list.Ingredients[1].Low {
		t.Errorf("the list is %+v", list.Ingredients)
	}

	// One name per branch among those switched on, whatever the case;
	// another branch may have it.
	if a := c.do(c.asSara, "POST", ingredients, map[string]any{"name": "BEEF", "unit": "ml"}); a.status != 409 || a.code() != stock.CodeNameTaken {
		t.Errorf("a second beef: %d %s", a.status, a.body)
	}
	c.must(c.asMeron, "POST", "/branches/"+c.piassa.String()+"/ingredients", map[string]any{"name": "Beef", "unit": "g"}, 201)

	// A change: the warning level, and the Amharic name cleared. The unit
	// never changes: the body does not take it.
	var changed stock.Ingredient
	c.must(c.asSara, "PATCH", "/ingredients/"+beef.ID.String(), map[string]any{"warn_at": 3000, "name_am": nil}, 200).decode(&changed)
	if changed.WarnAt != 3000 || changed.NameAm != nil || changed.Name != "Beef" || changed.Unit != "g" {
		t.Errorf("the changed ingredient is %+v", changed)
	}
	if a := c.do(c.asSara, "PATCH", "/ingredients/"+beef.ID.String(), map[string]any{"unit": "ml"}); a.status != 400 {
		t.Errorf("changing the unit: %d %s", a.status, a.body)
	}

	// Switched off, its name is free: one with the right unit can be made.
	// Switched on again, the name is taken.
	c.must(c.asSara, "PATCH", "/ingredients/"+beef.ID.String(), map[string]any{"active": false}, 200)
	c.must(c.asSara, "POST", ingredients, map[string]any{"name": "Beef", "unit": "piece"}, 201)
	if a := c.do(c.asSara, "PATCH", "/ingredients/"+beef.ID.String(), map[string]any{"active": true}); a.status != 409 || a.code() != stock.CodeNameTaken {
		t.Errorf("switching the first beef on again: %d %s", a.status, a.body)
	}
	c.must(c.asSara, "GET", ingredients, nil, 200).decode(&list)
	if len(list.Ingredients) != 3 {
		t.Errorf("the list, switched off ones included, has %d", len(list.Ingredients))
	}

	// One that a recipe uses stays switched on; out of the recipe, it goes.
	c.recipe(item(c.tibs), injera, 2)
	if a := c.do(c.asSara, "PATCH", "/ingredients/"+injera.String(), map[string]any{"active": false}); a.status != 409 || a.code() != stock.CodeIngredientInUse {
		t.Errorf("switching off injera in use: %d %s", a.status, a.body)
	}
	c.recipe(item(c.tibs))
	c.must(c.asSara, "PATCH", "/ingredients/"+injera.String(), map[string]any{"active": false}, 200)

	// What a body may not be.
	for name, tc := range map[string]struct {
		body   any
		fields map[string]string
	}{
		"no name, no unit": {map[string]any{"name": " "}, map[string]string{"name": "required", "unit": "required"}},
		"a unit unknown":   {map[string]any{"name": "Milk", "unit": "litre"}, map[string]string{"unit": "invalid"}},
		"warn_at too high": {map[string]any{"name": "Milk", "unit": "ml", "warn_at": 100_000_001}, map[string]string{"warn_at": "out_of_range"}},
		"warn_at negative": {map[string]any{"name": "Milk", "unit": "ml", "warn_at": -1}, map[string]string{"warn_at": "out_of_range"}},
		"a name too long":  {map[string]any{"name": strings.Repeat("m", 81), "unit": "ml"}, map[string]string{"name": "too_long"}},
	} {
		a := c.do(c.asSara, "POST", ingredients, tc.body)
		if a.status != 422 || !reflect.DeepEqual(a.fields(), tc.fields) {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	if a := c.do(c.asSara, "PATCH", "/ingredients/"+beef.ID.String(), map[string]any{}); a.status != 422 {
		t.Errorf("an empty change: %d %s", a.status, a.body)
	}
	if a := c.do(c.asSara, "PATCH", "/ingredients/"+beef.ID.String(), map[string]any{"name": ""}); a.status != 422 || a.fields()["name"] != "required" {
		t.Errorf("an empty name: %d %s", a.status, a.body)
	}
}

// TestWhoReachesTheStock: a branch's manager and the owner; a waiter is
// refused, and a manager of another branch finds nothing.
func TestWhoReachesTheStock(t *testing.T) {
	c := newCafe(t)
	beef := c.ingredient("Beef", "g")
	boleIngredients := "/branches/" + c.bole.String() + "/ingredients"

	c.must(c.asOwner, "GET", boleIngredients, nil, 200)
	c.must(c.asOwner, "PATCH", "/ingredients/"+beef.String(), map[string]any{"warn_at": 10}, 200)
	c.must(c.asOwner, "PUT", item(c.tibs)+"/recipe", recipeBody(beef, 250), 200)
	c.must(c.asOwner, "GET", item(c.tibs)+"/recipe", nil, 200)

	for name, tc := range map[string]struct {
		who          *actor.Actor
		method, path string
		body         any
		status       int
	}{
		"a waiter reads":            {c.asDawit, "GET", boleIngredients, nil, 403},
		"a waiter reads a recipe":   {c.asDawit, "GET", item(c.tibs) + "/recipe", nil, 403},
		"Meron reads Bole's":        {c.asMeron, "GET", boleIngredients, nil, 404},
		"Meron adds to Bole":        {c.asMeron, "POST", boleIngredients, map[string]any{"name": "Milk", "unit": "ml"}, 404},
		"Meron changes Bole's":      {c.asMeron, "PATCH", "/ingredients/" + beef.String(), map[string]any{"warn_at": 1}, 404},
		"Meron reads Bole's recipe": {c.asMeron, "GET", item(c.tibs) + "/recipe", nil, 404},
		"Meron sets Bole's recipe":  {c.asMeron, "PUT", item(c.tibs) + "/recipe", recipeBody(), 404},
		"Meron sets Bole's size":    {c.asMeron, "PUT", size(c.large) + "/recipe", recipeBody(), 404},
		"Meron sets Bole's option":  {c.asMeron, "PUT", option(c.noOnion) + "/recipe", recipeBody(), 404},
		"no such branch":            {c.asOwner, "GET", "/branches/" + uuid.NewString() + "/ingredients", nil, 404},
		"not an ID":                 {c.asOwner, "GET", "/branches/bole/ingredients", nil, 404},
		"no such ingredient":        {c.asOwner, "PATCH", "/ingredients/" + uuid.NewString(), map[string]any{"warn_at": 1}, 404},
		"no such item":              {c.asOwner, "GET", item(uuid.New()) + "/recipe", nil, 404},
		"no such size":              {c.asOwner, "PUT", size(uuid.New()) + "/recipe", recipeBody(), 404},
		"no such option":            {c.asOwner, "PUT", option(uuid.New()) + "/recipe", recipeBody(), 404},
		"nobody":                    {nil, "GET", boleIngredients, nil, 401},
	} {
		if a := c.do(tc.who, tc.method, tc.path, tc.body); a.status != tc.status {
			t.Errorf("%s: %d %s, want %d", name, a.status, a.body, tc.status)
		}
	}
}

// TestWhatARecipeRefuses: a shared menu's item, another branch's or a
// switched off ingredient, and the amounts the contract does not take.
func TestWhatARecipeRefuses(t *testing.T) {
	c := newCafe(t)
	beef, onion := c.ingredient("Beef", "g"), c.ingredient("Onion", "g")
	off := c.ingredient("Old beef", "piece")
	c.must(c.asSara, "PATCH", "/ingredients/"+off.String(), map[string]any{"active": false}, 200)
	var piassaBeef stock.Ingredient
	c.must(c.asMeron, "POST", "/branches/"+c.piassa.String()+"/ingredients", map[string]any{"name": "Beef", "unit": "g"}, 201).decode(&piassaBeef)

	// A shared menu's item has no recipe: it reads as empty, and is not set.
	var shared stock.Recipe
	c.must(c.asSara, "GET", item(c.sharedTibs)+"/recipe", nil, 200).decode(&shared)
	if len(shared.Lines) != 0 || len(shared.Sizes) != 0 || len(shared.Options) != 0 {
		t.Errorf("a shared item's recipe: %+v", shared)
	}
	if a := c.do(c.asOwner, "PUT", item(c.sharedTibs)+"/recipe", recipeBody(beef, 250)); a.status != 409 || a.code() != apierr.CodeConflict {
		t.Errorf("a shared item's recipe set: %d %s", a.status, a.body)
	}

	many := []any{}
	for range 51 {
		many = append(many, uuid.NewString(), 1)
	}
	for name, tc := range map[string]struct {
		path   string
		body   any
		fields map[string]string
	}{
		"no lines":           {item(c.tibs), map[string]any{}, map[string]string{"lines": "required"}},
		"51 lines":           {item(c.tibs), recipeBody(many...), map[string]string{"lines": "too_long"}},
		"Piassa's beef":      {item(c.tibs), recipeBody(piassaBeef.ID, 250), map[string]string{"lines.0.ingredient_id": "not_found"}},
		"a switched off one": {item(c.tibs), recipeBody(beef, 250, off, 1), map[string]string{"lines.1.ingredient_id": "not_found"}},
		"no such ingredient": {item(c.tibs), recipeBody(uuid.New(), 1), map[string]string{"lines.0.ingredient_id": "not_found"}},
		"not an ID":          {item(c.tibs), recipeBody("beef", 1), map[string]string{"lines.0.ingredient_id": "invalid"}},
		"no ingredient":      {item(c.tibs), map[string]any{"lines": []map[string]any{{"amount": 1}}}, map[string]string{"lines.0.ingredient_id": "required"}},
		"no amount":          {item(c.tibs), map[string]any{"lines": []map[string]any{{"ingredient_id": beef}}}, map[string]string{"lines.0.amount": "required"}},
		"twice":              {item(c.tibs), recipeBody(beef, 250, onion, 1, beef, 10), map[string]string{"lines.2.ingredient_id": "duplicate"}},
		"0 on the item":      {item(c.tibs), recipeBody(beef, 0), map[string]string{"lines.0.amount": "out_of_range"}},
		"back on the item":   {item(c.tibs), recipeBody(onion, -120), map[string]string{"lines.0.amount": "out_of_range"}},
		"back on a size":     {size(c.large), recipeBody(onion, -120), map[string]string{"lines.0.amount": "out_of_range"}},
		"0 on an option":     {option(c.noOnion), recipeBody(onion, 0), map[string]string{"lines.0.amount": "out_of_range"}},
		"too much":           {item(c.tibs), recipeBody(beef, 1_000_001), map[string]string{"lines.0.amount": "out_of_range"}},
		"too much back":      {option(c.noOnion), recipeBody(onion, -1_000_001), map[string]string{"lines.0.amount": "out_of_range"}},
	} {
		a := c.do(c.asSara, "PUT", tc.path+"/recipe", tc.body)
		if a.status != 422 || !reflect.DeepEqual(a.fields(), tc.fields) {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	if a := c.do(c.asSara, "PUT", item(c.tibs)+"/recipe", `{"lines": [], "note": "x"}`); a.status != 400 {
		t.Errorf("an unknown field: %d %s", a.status, a.body)
	}

	// Nothing refused changed the recipe.
	var r stock.Recipe
	c.must(c.asSara, "GET", item(c.tibs)+"/recipe", nil, 200).decode(&r)
	if len(r.Lines) != 0 || len(r.Sizes[1].Lines) != 0 || len(r.Options[0].Lines) != 0 {
		t.Errorf("a refused recipe changed it: %+v", r)
	}
	// The amounts that are taken: from 1 on an item, negative on an option.
	c.recipe(item(c.tibs), beef, 1_000_000)
	c.recipe(option(c.noOnion), onion, -1_000_000)
}

// TestTheLogSaysWhatChanged: each change is in the audit log, by its
// caller, and a recipe's entry holds its lines before and after.
func TestTheLogSaysWhatChanged(t *testing.T) {
	c := newCafe(t)
	beef := c.ingredient("Beef", "g")
	c.must(c.asSara, "PATCH", "/ingredients/"+beef.String(), map[string]any{"warn_at": 500}, 200)
	c.recipe(item(c.tibs), beef, 250)
	c.recipe(size(c.large), beef, 400)
	c.recipe(option(c.noOnion))
	c.recipe(item(c.tibs), beef, 300)

	type entry struct {
		Action, ThingType string
		ThingID, Branch   uuid.UUID
		Details           string
	}
	rows, err := c.db.Query(context.Background(), `
		SELECT action, thing_type, thing_id, branch_id, details::text FROM audit_log
		WHERE staff_id = $1 ORDER BY seq`, c.asSara.StaffID)
	if err != nil {
		t.Fatal(err)
	}
	var got []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.Action, &e.ThingType, &e.ThingID, &e.Branch, &e.Details); err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	line := func(amount int) string {
		return `[{"name": "Beef", "unit": "g", "amount": ` + itoa(amount) + `, "ingredient_id": "` + beef.String() + `"}]`
	}
	want := []entry{
		{"ingredient.created", "ingredient", beef, c.bole, `{"name": {"to": "Beef", "from": null}, "unit": {"to": "g", "from": null}, "warn_at": {"to": 0, "from": null}}`},
		{"ingredient.updated", "ingredient", beef, c.bole, `{"warn_at": {"to": 500, "from": 0}}`},
		{"recipe.set", "menu_item", c.tibs, c.bole, `{"lines": {"to": ` + line(250) + `, "from": []}}`},
		{"recipe.set", "item_size", c.large, c.bole, `{"lines": {"to": ` + line(400) + `, "from": []}}`},
		{"recipe.set", "item_option", c.noOnion, c.bole, `{}`},
		{"recipe.set", "menu_item", c.tibs, c.bole, `{"lines": {"to": ` + line(300) + `, "from": ` + line(250) + `}}`},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the log says\n  %v\nwant\n  %v", got, want)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// TestEachWaitsForTheOther holds, in a transaction of its own, the lock one
// of the two requests takes, so that each order is seen, every time: the
// other request waits until the transaction ends, then sees what it did.
func TestEachWaitsForTheOther(t *testing.T) {
	c := newCafe(t)
	ctx := context.Background()
	// waits starts call, checks it is still waiting a moment later, and
	// returns how to read its answer once it ends.
	waits := func(call func() answer) func() answer {
		done := make(chan answer, 1)
		go func() { done <- call() }()
		select {
		case a := <-done:
			t.Fatalf("it did not wait: %d %s", a.status, a.body)
		case <-time.After(300 * time.Millisecond):
		}
		return func() answer { return <-done }
	}

	// Being switched off first: a recipe that would use it waits, then is
	// refused.
	g := c.ingredient("Onion", "g")
	var answered func() answer
	err := c.db.InTx(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM ingredients WHERE id = $1 FOR UPDATE`, g); err != nil {
			return err
		}
		answered = waits(func() answer { return c.do(c.asSara, "PUT", option(c.extraInjera)+"/recipe", recipeBody(g, 50)) })
		_, err := tx.Exec(ctx, `UPDATE ingredients SET active = false WHERE id = $1`, g)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if a := answered(); a.status != 422 || a.fields()["lines.0.ingredient_id"] != "not_found" {
		t.Errorf("a recipe after the switching off: %d %s", a.status, a.body)
	}

	// A recipe starting to use it first: switching it off waits, then is
	// refused.
	g = c.ingredient("Garlic", "g")
	err = c.db.InTx(ctx, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM ingredients WHERE id = $1 FOR SHARE`, g); err != nil {
			return err
		}
		answered = waits(func() answer {
			return c.do(c.asSara, "PATCH", "/ingredients/"+g.String(), map[string]any{"active": false})
		})
		_, err := tx.Exec(ctx, `
			INSERT INTO recipe_lines (branch_id, menu_id, item_id, option_id, ingredient_id, amount)
			SELECT $1, menu_id, item_id, id, $3, 5 FROM item_options WHERE id = $2`, c.bole, c.extraInjera, g)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if a := answered(); a.status != 409 || a.code() != stock.CodeIngredientInUse {
		t.Errorf("switching off after a recipe: %d %s", a.status, a.body)
	}
}

// TestSwitchingOffWhileARecipeStartsUsingIt: whichever comes first, no
// recipe line ever names an ingredient that is switched off.
func TestSwitchingOffWhileARecipeStartsUsingIt(t *testing.T) {
	c := newCafe(t)
	for range 20 {
		g := c.ingredient("Onion "+uuid.NewString()[:8], "g")
		var wg sync.WaitGroup
		var set, off answer
		wg.Add(2)
		go func() {
			defer wg.Done()
			set = c.do(c.asSara, "PUT", option(c.extraInjera)+"/recipe", recipeBody(g, 50))
		}()
		go func() {
			defer wg.Done()
			off = c.do(c.asSara, "PATCH", "/ingredients/"+g.String(), map[string]any{"active": false})
		}()
		wg.Wait()
		switch {
		case set.status == 200 && off.status == 409 && off.code() == stock.CodeIngredientInUse:
		case set.status == 422 && off.status == 200 && set.fields()["lines.0.ingredient_id"] == "not_found":
		default:
			t.Fatalf("one of the two must win: the recipe %d %s, switching off %d %s", set.status, set.body, off.status, off.body)
		}
		var bad int
		if err := c.db.QueryRow(context.Background(), `
			SELECT count(*) FROM recipe_lines l JOIN ingredients g ON g.id = l.ingredient_id WHERE NOT g.active`).Scan(&bad); err != nil {
			t.Fatal(err)
		}
		if bad != 0 {
			t.Fatalf("%d recipe lines name an ingredient switched off", bad)
		}
		c.recipe(option(c.extraInjera))
	}
}

// TestTheDatabaseKeepsTheRules: what holds even if a query went around the
// handlers.
func TestTheDatabaseKeepsTheRules(t *testing.T) {
	c := newCafe(t)
	beef := c.ingredient("Beef", "g")
	var piassaBeef stock.Ingredient
	c.must(c.asMeron, "POST", "/branches/"+c.piassa.String()+"/ingredients", map[string]any{"name": "Beef", "unit": "g"}, 201).decode(&piassaBeef)
	insert := func(branch, itemID uuid.UUID, sizeID, optionID *uuid.UUID, g uuid.UUID, amount int) error {
		_, err := c.db.Exec(context.Background(), `
			INSERT INTO recipe_lines (branch_id, menu_id, item_id, size_id, option_id, ingredient_id, amount)
			SELECT $1, menu_id, id, $3, $4, $5, $6 FROM menu_items WHERE id = $2`, branch, itemID, sizeID, optionID, g, amount)
		return err
	}
	for name, err := range map[string]error{
		"Piassa's beef on Bole's tibs": insert(c.bole, c.tibs, nil, nil, piassaBeef.ID, 1),
		"Bole's tibs as Piassa's":      insert(c.piassa, c.tibs, nil, nil, piassaBeef.ID, 1),
		"another item's size":          insert(c.bole, c.beer, &c.large, nil, beef, 1),
		"a size and an option":         insert(c.bole, c.tibs, &c.large, &c.noOnion, beef, 1),
		"back on the item":             insert(c.bole, c.tibs, nil, nil, beef, -1),
		"zero":                         insert(c.bole, c.tibs, nil, nil, beef, 0),
	} {
		if err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if err := insert(c.bole, c.tibs, nil, nil, beef, 1); err != nil {
		t.Fatal(err)
	}
	if err := insert(c.bole, c.tibs, nil, nil, beef, 2); !db.IsUnique(err, "recipe_lines_once") {
		t.Errorf("beef twice on the item: %v", err)
	}
	if err := insert(c.bole, c.tibs, &c.large, nil, beef, 2); err != nil {
		t.Errorf("beef on the item and on its size: %v", err)
	}
}
