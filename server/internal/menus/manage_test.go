package menus_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/menus"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
)

// The staff pages' menu (/manage/, docs/WEB-MENU-STOCK.md): one cafe menu,
// and each branch's copy that follows it except where the branch changed it.

func (c *cafe) manage(who *actor.Actor, method, path string, body any, status int) menus.ManageMenu {
	c.t.Helper()
	var m menus.ManageMenu
	c.must(who, method, "/manage"+path, body, status).decode(&m)
	return m
}

// dish is a dish window's body.
func dish(category uuid.UUID, name string, cents int64) map[string]any {
	return map[string]any{
		"category_id": category, "name": name, "price_cents": cents, "fasting": false,
		"tags": []string{}, "popular": false, "sizes": []any{}, "options": []any{}, "option_choice": "many",
	}
}

// with is the body with some fields changed.
func with(body map[string]any, changes map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range body {
		out[k] = v
	}
	for k, v := range changes {
		out[k] = v
	}
	return out
}

func find(m menus.ManageMenu, name string) (menus.ManageItem, bool) {
	for _, i := range m.Items {
		if i.Name == name {
			return i, true
		}
	}
	return menus.ManageItem{}, false
}

func (c *cafe) mustFind(m menus.ManageMenu, name string) menus.ManageItem {
	c.t.Helper()
	i, ok := find(m, name)
	if !ok {
		c.t.Fatalf("no %q on the menu: %+v", name, m.Items)
	}
	return i
}

func categoryNames(m menus.ManageMenu) []string {
	var out []string
	for _, x := range m.Categories {
		out = append(out, x.Name)
	}
	return out
}

func (c *cafe) count(sql string, args ...any) int {
	c.t.Helper()
	var n int
	if err := c.db.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

func (c *cafe) logLength() int {
	return c.count(`SELECT count(*) FROM audit_log`)
}

// cafeMenu makes the cafe menu with a Food and a Drinks category, Tibs in
// Food and Shai in Drinks, as the owner would.
func (c *cafe) cafeMenu() (food, drinks uuid.UUID) {
	c.t.Helper()
	c.manage(c.owner, "POST", "/menu/categories", map[string]any{"name": "Food"}, 201)
	m := c.manage(c.owner, "POST", "/menu/categories", map[string]any{"name": "Drinks", "name_am": "መጠጥ"}, 201)
	food, drinks = m.Categories[0].ID, m.Categories[1].ID
	c.must(c.owner, "POST", "/manage/menu/items", dish(food, "Tibs", 18000), 201)
	c.must(c.owner, "POST", "/manage/menu/items", dish(drinks, "Shai", 1500), 201)
	return food, drinks
}

func TestTheCafeMenu(t *testing.T) {
	c := newCafe(t)

	// Before anything is made, the cafe menu has nothing, and reading it
	// makes nothing.
	empty := c.manage(c.sara, "GET", "/menu", nil, 200)
	if len(empty.Categories) != 0 || len(empty.Items) != 0 {
		t.Errorf("the cafe menu before it is made: %+v", empty)
	}
	if n := c.logLength(); n != 0 {
		t.Errorf("reading left %d audit entries", n)
	}
	c.must(c.dawit, "GET", "/manage/menu", nil, 403)
	c.must(c.sara, "POST", "/manage/menu/categories", map[string]any{"name": "Mine"}, 403)

	food, drinks := c.cafeMenu()
	if got := c.actions(nil); !same(got, []string{
		"menu.created", "menu_category.created", "menu_category.created", "menu_item.created", "menu_item.created",
	}) {
		t.Errorf("the cafe's log: %v", got)
	}

	// A dish as the window saves it.
	var added menus.ManageMenuAdded
	body := with(dish(food, "Firfir", 9000), map[string]any{
		"name_am": "ፍርፍር", "description": " With injera ", "fasting": true, "tags": []string{"vegan", "spicy"},
		"popular": true, "option_choice": "one",
		"sizes":   []any{map[string]any{"name": "Half", "price_cents": 6000}, map[string]any{"name": "Full", "price_cents": 9000}},
		"options": []any{map[string]any{"name": "Extra injera", "extra_price_cents": 500}},
	})
	c.must(c.owner, "POST", "/manage/menu/items", body, 201).decode(&added)
	firfir := c.mustFind(added.ManageMenu, "Firfir")
	if firfir.ID != added.AddedID || firfir.Source != "shared" || *firfir.Description != "With injera" ||
		!slices.Equal(firfir.Tags, []string{"spicy", "vegan"}) || firfir.Fasting == nil || !*firfir.Fasting || !firfir.Popular ||
		firfir.OptionChoice != "one" || len(firfir.Sizes) != 2 || firfir.Sizes[1].Name != "Full" ||
		len(firfir.Options) != 1 || firfir.Options[0].ExtraPriceCents != 500 {
		t.Errorf("the new dish: %+v", firfir)
	}

	// Injera is neither fasting nor not: it need not be said (19 December 2026).
	injera := dish(food, "Injera", 1000)
	delete(injera, "fasting")
	var extra menus.ManageMenuAdded
	c.must(c.owner, "POST", "/manage/menu/items", injera, 201).decode(&extra)
	if got := c.mustFind(extra.ManageMenu, "Injera"); got.Fasting != nil {
		t.Errorf("injera says fasting %v", *got.Fasting)
	}
	said := c.manage(c.owner, "PUT", "/menu/items/"+extra.AddedID.String(), with(injera, map[string]any{"fasting": true}), 200)
	if got := c.mustFind(said, "Injera"); got.Fasting == nil || !*got.Fasting {
		t.Errorf("injera said to be fasting: %v", got.Fasting)
	}
	unsaid := c.manage(c.owner, "PUT", "/menu/items/"+extra.AddedID.String(), with(injera, map[string]any{"fasting": nil}), 200)
	if got := c.mustFind(unsaid, "Injera"); got.Fasting != nil {
		t.Errorf("taken back, injera says fasting %v", *got.Fasting)
	}
	c.must(c.owner, "DELETE", "/manage/menu/items/"+extra.AddedID.String(), nil, 200)

	// Wrong bodies.
	for _, tc := range []struct {
		body  map[string]any
		field string
	}{
		{with(dish(food, "X", 100), map[string]any{"tags": []string{"tasty"}}), "tags"},
		{with(dish(food, "X", 100), map[string]any{"tags": []string{"vegan", "vegan"}}), "tags"},
		{with(dish(food, "X", 100), map[string]any{"option_choice": "some"}), "option_choice"},
		{with(dish(food, "X", 100), map[string]any{"sizes": nil}), "sizes"},
		{with(dish(food, "X", 100), map[string]any{"price_cents": -1}), "price_cents"},
		{dish(uuid.New(), "X", 100), "category_id"},
	} {
		a := c.do(c.owner, "POST", "/manage/menu/items", tc.body)
		if f, _ := a.field(); a.status != 422 || f != tc.field {
			t.Errorf("%v: %d %s, want 422 on %s", tc.body, a.status, a.body, tc.field)
		}
	}

	// Saving it again: a size named by its ID keeps it, one left out is
	// switched off, one with no ID is added.
	half := firfir.Sizes[0].ID
	saved := c.manage(c.owner, "PUT", "/menu/items/"+firfir.ID.String(), with(body, map[string]any{
		"price_cents": 9500,
		"sizes":       []any{map[string]any{"id": half, "name": "Half", "price_cents": 6500}, map[string]any{"name": "Double", "price_cents": 17000}},
	}), 200)
	got := c.mustFind(saved, "Firfir")
	if got.PriceCents != 9500 || len(got.Sizes) != 2 || got.Sizes[0].ID != half || got.Sizes[0].PriceCents != 6500 || got.Sizes[1].Name != "Double" {
		t.Errorf("the saved dish: %+v", got)
	}

	// Categories: renamed, put in order, and one with dishes is only
	// removed by saying where they go.
	m := c.manage(c.owner, "PATCH", "/menu/categories/"+food.String(), map[string]any{"name": "Mains", "name_am": "ዋና"}, 200)
	if !slices.Equal(categoryNames(m), []string{"Mains", "Drinks"}) {
		t.Errorf("after renaming: %v", categoryNames(m))
	}
	m = c.manage(c.owner, "PUT", "/menu/category-order", map[string]any{"ids": []uuid.UUID{drinks, food}}, 200)
	if !slices.Equal(categoryNames(m), []string{"Drinks", "Mains"}) {
		t.Errorf("after ordering: %v", categoryNames(m))
	}
	if a := c.do(c.owner, "PUT", "/manage/menu/category-order", map[string]any{"ids": []uuid.UUID{drinks}}); a.status != 422 {
		t.Errorf("ordering one of two: %d %s", a.status, a.body)
	}
	if a := c.do(c.owner, "DELETE", "/manage/menu/categories/"+food.String(), nil); a.status != 409 || a.code() != menus.CodeCategoryNotEmpty {
		t.Errorf("removing a category with dishes: %d %s", a.status, a.body)
	}
	if a := c.do(c.owner, "DELETE", "/manage/menu/categories/"+food.String()+"?move_to="+food.String(), nil); a.status != 422 {
		t.Errorf("moving the dishes into the same category: %d %s", a.status, a.body)
	}
	m = c.manage(c.owner, "DELETE", "/menu/categories/"+food.String()+"?move_to="+drinks.String(), nil, 200)
	if !slices.Equal(categoryNames(m), []string{"Drinks"}) || c.mustFind(m, "Tibs").CategoryID != drinks {
		t.Errorf("after removing Mains: %+v", m)
	}

	// A dish taken off the cafe menu is gone from it.
	m = c.manage(c.owner, "DELETE", "/menu/items/"+firfir.ID.String(), nil, 200)
	if _, ok := find(m, "Firfir"); ok {
		t.Error("Firfir is still on the cafe menu")
	}
	c.must(c.owner, "PUT", "/manage/menu/items/"+firfir.ID.String(), body, 404)

	// Reading again leaves nothing.
	before := c.logLength()
	c.manage(c.owner, "GET", "/menu", nil, 200)
	if after := c.logLength(); after != before {
		t.Errorf("reading the cafe menu left %d audit entries", after-before)
	}
}

func TestABranchFollowsTheCafeMenu(t *testing.T) {
	c := newCafe(t)
	_, drinks := c.cafeMenu()
	bolePath := "/branches/" + c.bole.String() + "/menu"
	piassaPath := "/branches/" + c.piassa.String() + "/menu"

	// Every branch has a copy, which the waiter app reads.
	if _, items := names(c.read(c.dawit, bolePath)); !same(items, []string{"Shai", "Tibs"}) && !same(items, []string{"Tibs", "Shai"}) {
		t.Errorf("the waiter app's menu: %v", items)
	}
	m := c.manage(c.sara, "GET", bolePath, nil, 200)
	tibs := c.mustFind(m, "Tibs")
	if tibs.Source != "shared" || len(tibs.Changed) != 0 || tibs.Hidden || tibs.Shared == nil || tibs.Shared.PriceCents != 18000 {
		t.Errorf("Bole's Tibs: %+v", tibs)
	}
	cafeTibs := c.mustFind(c.manage(c.owner, "GET", "/menu", nil, 200), "Tibs")
	if tibs.ID == cafeTibs.ID || tibs.CategoryID != cafeTibs.CategoryID {
		t.Errorf("Bole's Tibs %s in %s; the cafe's %s in %s", tibs.ID, tibs.CategoryID, cafeTibs.ID, cafeTibs.CategoryID)
	}

	// Sara changes the price: only the price is Bole's.
	tibsPath := bolePath + "/items/" + tibs.ID.String()
	m = c.manage(c.sara, "PUT", tibsPath, with(dish(tibs.CategoryID, "Tibs", 19000), nil), 200)
	if got := c.mustFind(m, "Tibs"); got.PriceCents != 19000 || !slices.Equal(got.Changed, []string{"price_cents"}) {
		t.Errorf("Bole's Tibs after its price: %+v", got)
	}

	// The owner renames Tibs and raises its price: Bole takes the name and
	// keeps its price; Piassa takes both.
	c.manage(c.owner, "PUT", "/menu/items/"+cafeTibs.ID.String(), dish(cafeTibs.CategoryID, "Beef tibs", 20000), 200)
	if got := c.mustFind(c.manage(c.sara, "GET", bolePath, nil, 200), "Beef tibs"); got.PriceCents != 19000 || got.Shared.PriceCents != 20000 {
		t.Errorf("Bole's Tibs after the cafe's change: %+v", got)
	}
	if got := c.mustFind(c.manage(c.meron, "GET", piassaPath, nil, 200), "Beef tibs"); got.PriceCents != 20000 || len(got.Changed) != 0 {
		t.Errorf("Piassa's Tibs after the cafe's change: %+v", got)
	}

	// Back to the cafe's.
	m = c.manage(c.sara, "POST", tibsPath+"/restore", map[string]any{"what": "shared"}, 200)
	if got := c.mustFind(m, "Beef tibs"); got.PriceCents != 20000 || len(got.Changed) != 0 {
		t.Errorf("Bole's Tibs back to the cafe's: %+v", got)
	}

	// Not offered here: the waiter app no longer has it, the page shows it
	// hidden, and it comes back.
	m = c.manage(c.sara, "DELETE", tibsPath, nil, 200)
	if got := c.mustFind(m, "Beef tibs"); !got.Hidden {
		t.Errorf("Bole's Tibs taken off: %+v", got)
	}
	for _, i := range c.read(c.dawit, bolePath).Items {
		if i.Name == "Beef tibs" && i.Active {
			t.Error("the waiter app still offers Tibs") // it lists dishes switched off, as off
		}
	}
	m = c.manage(c.sara, "POST", tibsPath+"/restore", map[string]any{"what": "offer"}, 200)
	if got := c.mustFind(m, "Beef tibs"); got.Hidden {
		t.Errorf("Bole's Tibs offered again: %+v", got)
	}

	// Sold out, as the waiter app marks it.
	c.manage(c.sara, "PUT", tibsPath+"/sold-out", map[string]any{"sold_out": true}, 200)
	for _, i := range c.read(c.dawit, bolePath).Items {
		if i.Name == "Beef tibs" && !i.SoldOut {
			t.Error("the waiter app does not see Tibs sold out")
		}
	}

	// A dish of Bole's own, in a cafe category.
	var added menus.ManageMenuAdded
	c.must(c.sara, "POST", "/manage"+bolePath+"/items", dish(drinks, "Bole juice", 4000), 201).decode(&added)
	juice := c.mustFind(added.ManageMenu, "Bole juice")
	if juice.ID != added.AddedID || juice.Source != "branch" || juice.Shared != nil || juice.CategoryID != drinks {
		t.Errorf("Bole's own dish: %+v", juice)
	}
	if _, ok := find(c.manage(c.meron, "GET", piassaPath, nil, 200), "Bole juice"); ok {
		t.Error("Piassa shows Bole's own dish")
	}
	if a := c.do(c.sara, "POST", "/manage"+bolePath+"/items/"+juice.ID.String()+"/restore", map[string]any{"what": "shared"}); a.status != 409 {
		t.Errorf("restoring Bole's own dish: %d %s", a.status, a.body)
	}

	// Another branch reaches none of it; a waiter changes nothing.
	c.must(c.meron, "GET", "/manage"+bolePath, nil, 404)
	c.must(c.meron, "PUT", "/manage"+tibsPath+"/sold-out", map[string]any{"sold_out": false}, 404)
	c.must(c.meron, "PUT", "/manage"+piassaPath+"/items/"+tibs.ID.String()+"/sold-out", map[string]any{"sold_out": false}, 404)
	c.must(c.dawit, "PUT", "/manage"+tibsPath+"/sold-out", map[string]any{"sold_out": false}, 403)

	// Every change told Bole's waiters and guests to read the menu again.
	if n := c.count(`SELECT count(*) FROM events WHERE kind = 'menu.changed' AND branch_id = $1`, c.bole); n < 7 {
		t.Errorf("Bole had %d menu.changed events", n)
	}
	if got := c.actions(&c.bole); got[0] != "menu.given" {
		t.Errorf("Bole's log: %v", got)
	}
}

func TestABranchBeforeItsCopy(t *testing.T) {
	c := newCafe(t)
	c.cafeMenu()
	// A branch opened after the cafe menu's last change has no copy yet.
	summit := uuid.New()
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Summit')`, summit)
	path := "/branches/" + summit.String() + "/menu"

	before := c.logLength()
	m := c.manage(c.owner, "GET", path, nil, 200)
	shai := c.mustFind(m, "Shai")
	cafeShai := c.mustFind(c.manage(c.owner, "GET", "/menu", nil, 200), "Shai")
	if shai.ID != cafeShai.ID || shai.Shared == nil || shai.Source != "shared" {
		t.Errorf("Summit's Shai before its copy: %+v", shai)
	}
	if after := c.logLength(); after != before {
		t.Errorf("reading Summit's menu left %d audit entries", after-before)
	}

	// Its first change makes the copy, and takes the cafe dish's ID.
	m = c.manage(c.owner, "PUT", path+"/items/"+shai.ID.String()+"/sold-out", map[string]any{"sold_out": true}, 200)
	got := c.mustFind(m, "Shai")
	if got.ID == cafeShai.ID || !got.SoldOut {
		t.Errorf("Summit's Shai after its first change: %+v", got)
	}
	if !slices.Equal(c.actions(&summit), []string{"menu.given", "menu_item.updated"}) {
		t.Errorf("Summit's log: %v", c.actions(&summit))
	}
	// No such dish, and no such branch.
	c.must(c.owner, "PUT", "/manage"+path+"/items/"+uuid.NewString()+"/sold-out", map[string]any{"sold_out": true}, 404)
	c.must(c.owner, "GET", "/manage/branches/"+uuid.NewString()+"/menu", nil, 404)
}

func TestManagePhotos(t *testing.T) {
	c := newCafe(t)
	c.cafeMenu()
	cafeTibs := c.mustFind(c.manage(c.owner, "GET", "/menu", nil, 200), "Tibs")
	bolePath := "/branches/" + c.bole.String() + "/menu"

	m := c.manage(c.owner, "PUT", "/menu/items/"+cafeTibs.ID.String()+"/photo", photo(t), 200)
	cafePhoto := c.mustFind(m, "Tibs").PhotoURL
	if cafePhoto == nil {
		t.Fatal("the cafe's Tibs has no photo")
	}
	boleTibs := c.mustFind(c.manage(c.sara, "GET", bolePath, nil, 200), "Tibs")
	if boleTibs.PhotoURL == nil || *boleTibs.PhotoURL != *cafePhoto {
		t.Errorf("Bole's Tibs shows %v, want the cafe's photo", boleTibs.PhotoURL)
	}

	// Bole shows no photo: that is Bole's change, which the cafe's next
	// photo does not undo.
	m = c.manage(c.sara, "DELETE", bolePath+"/items/"+boleTibs.ID.String()+"/photo", nil, 200)
	if got := c.mustFind(m, "Tibs"); got.PhotoURL != nil || !slices.Equal(got.Changed, []string{"photo_url"}) {
		t.Errorf("Bole's Tibs with no photo: %+v", got)
	}
	c.manage(c.owner, "PUT", "/menu/items/"+cafeTibs.ID.String()+"/photo", photo(t), 200)
	if got := c.mustFind(c.manage(c.sara, "GET", bolePath, nil, 200), "Tibs"); got.PhotoURL != nil {
		t.Errorf("Bole's Tibs took the cafe's new photo: %v", *got.PhotoURL)
	}
	// Saving the dish keeps the photo Bole's.
	c.manage(c.sara, "PUT", bolePath+"/items/"+boleTibs.ID.String(), dish(boleTibs.CategoryID, "Tibs", 18000), 200)
	if got := c.mustFind(c.manage(c.sara, "GET", bolePath, nil, 200), "Tibs"); !slices.Equal(got.Changed, []string{"photo_url"}) {
		t.Errorf("Bole's Tibs after saving: %+v", got)
	}

	// Its own photo, and a body that is no picture.
	m = c.manage(c.sara, "PUT", bolePath+"/items/"+boleTibs.ID.String()+"/photo", photo(t), 200)
	if got := c.mustFind(m, "Tibs"); got.PhotoURL == nil || *got.PhotoURL == *cafePhoto {
		t.Errorf("Bole's own photo: %v", got.PhotoURL)
	}
	files := len(c.files())
	if a := c.do(c.sara, "PUT", "/manage"+bolePath+"/items/"+boleTibs.ID.String()+"/photo", []byte("not a picture")); a.status != 422 || a.code() != menus.CodePhotoNotAllowed {
		t.Errorf("a body that is no picture: %d %s", a.status, a.body)
	}
	// Another branch's manager stores nothing.
	c.must(c.meron, "PUT", "/manage"+bolePath+"/items/"+boleTibs.ID.String()+"/photo", photo(t), 404)
	if n := len(c.files()); n != files {
		t.Errorf("refused photos left %d files", n-files)
	}
}

// fakeStock says each dish has a recipe and makes 3, with Berbere low.
type fakeStock struct{}

func (fakeStock) MenuFacts(_ context.Context, _ db.Tx, _ uuid.UUID, dishes []menus.Dish) ([]menus.DishFacts, error) {
	out := make([]menus.DishFacts, len(dishes))
	left := int64(3)
	for i := range dishes {
		out[i] = menus.DishFacts{
			HasRecipe: true,
			Stock:     &menus.ManageItemStock{Level: "low", Left: &left, Sizes: []menus.SizeLeft{}},
			Short:     []menus.ManageShortIngredient{{IngredientID: uuid.New(), Name: "Berbere", Level: "low"}},
		}
	}
	return out, nil
}

func (fakeStock) CafeRecipes(_ context.Context, _ db.Tx, items []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, id := range items {
		out[id] = true
	}
	return out, nil
}

func (fakeStock) FollowRecipes(context.Context, db.Tx, *uuid.UUID) error { return nil }

func TestManageShowsTheStock(t *testing.T) {
	c := newCafe(t)
	c.stock = fakeStock{}
	c.cafeMenu()
	got := c.mustFind(c.manage(c.sara, "GET", "/branches/"+c.bole.String()+"/menu", nil, 200), "Tibs")
	if !got.HasRecipe || got.Stock == nil || *got.Stock.Left != 3 || len(got.Short) != 1 || got.Short[0].Name != "Berbere" {
		t.Errorf("Bole's Tibs and the stock: %+v", got)
	}
}

// A category holds food or drinks: food unless the owner says drinks, kept by
// a rename that does not say, and the same on every branch's copy.
func TestACategoryHoldsFoodOrDrinks(t *testing.T) {
	c := newCafe(t)
	food, drinks := c.cafeMenu()
	kinds := func(m menus.ManageMenu) string {
		var out []string
		for _, k := range m.Categories {
			out = append(out, k.Name+" "+k.Kind)
		}
		return strings.Join(out, ", ")
	}
	boleMenu := "/branches/" + c.bole.String() + "/menu"
	c.manage(c.owner, "PUT", boleMenu+"/items/"+c.mustFind(c.manage(c.owner, "GET", boleMenu, nil, 200), "Tibs").ID.String(), dish(food, "Tibs", 33000), 200)

	m := c.manage(c.owner, "PATCH", "/menu/categories/"+drinks.String(), map[string]any{"name": "Drinks", "kind": "drink"}, 200)
	if got := kinds(m); got != "Food food, Drinks drink" {
		t.Errorf("said drinks: %s", got)
	}
	m = c.manage(c.owner, "PATCH", "/menu/categories/"+drinks.String(), map[string]any{"name": "Beers"}, 200)
	if got := kinds(m); got != "Food food, Beers drink" {
		t.Errorf("renamed: %s", got)
	}
	m = c.manage(c.owner, "POST", "/menu/categories", map[string]any{"name": "Juices", "kind": "drink"}, 201)
	if got := kinds(m); got != "Food food, Beers drink, Juices drink" {
		t.Errorf("added: %s", got)
	}
	const copies = `SELECT count(*) FROM menu_categories k JOIN menu_categories s ON s.id = k.source_id`
	if all, differ := c.count(copies), c.count(copies+` WHERE k.kind <> s.kind OR k.name <> s.name`); all < 3 || differ != 0 {
		t.Errorf("of the branches' %d copies, %d are not as the cafe's", all, differ)
	}
	if a := c.do(c.owner, "POST", "/manage/menu/categories", map[string]any{"name": "Cakes", "kind": "cake"}); a.status != 422 {
		t.Errorf("a kind that is none: %d, want 422", a.status)
	}
}
