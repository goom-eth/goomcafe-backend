package stock_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock"
)

// The staff pages' stock (/manage/, migration 00039).

func (c *cafe) cafeIngredient(name, unit, kind string) uuid.UUID {
	c.t.Helper()
	var list []stock.ManageIngredient
	c.must(c.asOwner, "POST", "/manage/ingredients", map[string]any{"name": name, "unit": unit, "kind": kind}, 201).decode(&list)
	for _, g := range list {
		if g.Name == name {
			return g.ID
		}
	}
	c.t.Fatalf("%s is not in the cafe's list: %+v", name, list)
	return uuid.Nil
}

func (c *cafe) branchStock(who string, branch uuid.UUID) stock.ManageBranchStock {
	c.t.Helper()
	var out stock.ManageBranchStock
	actor := c.asSara
	if who == "meron" {
		actor = c.asMeron
	}
	c.must(actor, "GET", "/manage/branches/"+branch.String()+"/stock", nil, 200).decode(&out)
	return out
}

func lineOf(s stock.ManageBranchStock, id uuid.UUID) stock.ManageStockLine {
	for _, l := range s.Items {
		if l.IngredientID == id {
			return l
		}
	}
	return stock.ManageStockLine{}
}

func levelText(l *string) string {
	if l == nil {
		return "unknown"
	}
	return *l
}

func TestTheCafesIngredients(t *testing.T) {
	c := newCafe(t)
	beef := c.cafeIngredient("Beef", "kg", "food")
	// One name once, whatever the capitals.
	if a := c.do(c.asSara, "POST", "/manage/ingredients", map[string]any{"name": "beef", "unit": "g", "kind": "food"}); a.status != 409 || a.code() != "name_taken" {
		t.Errorf("a second beef: %d %s", a.status, a.body)
	}
	// Nothing counts it yet: any unit.
	c.must(c.asSara, "PATCH", "/manage/ingredients/"+beef.String(), map[string]any{"name": "Beef", "unit": "piece"}, 200)
	c.must(c.asSara, "PATCH", "/manage/ingredients/"+beef.String(), map[string]any{"name": "Beef", "unit": "kg"}, 200)
	c.must(c.asSara, "POST", "/manage/branches/"+c.bole.String()+"/stock/moves",
		map[string]any{"ingredient_id": beef, "kind": "delivered", "amount": 2000}, 201)
	// Counted at Bole: kg and g swap, nothing else.
	c.must(c.asSara, "PATCH", "/manage/ingredients/"+beef.String(), map[string]any{"name": "Beef", "name_am": "ስጋ", "unit": "g"}, 200)
	if a := c.do(c.asSara, "PATCH", "/manage/ingredients/"+beef.String(), map[string]any{"name": "Beef", "unit": "piece"}); a.status != 409 || a.code() != "ingredient_in_use" {
		t.Errorf("beef in pieces: %d %s", a.status, a.body)
	}
	// Bole's row took the name, as the waiter app lists it.
	var name, nameAm, unit string
	if err := c.db.QueryRow(context.Background(), `SELECT name, name_am, unit FROM ingredients WHERE cafe_ingredient_id = $1`, beef).
		Scan(&name, &nameAm, &unit); err != nil {
		t.Fatal(err)
	}
	if name != "Beef" || nameAm != "ስጋ" || unit != "g" {
		t.Errorf("Bole's beef: %s %s %s", name, nameAm, unit)
	}
	// An ingredient made in the waiter app joins the cafe's list.
	onion := c.ingredient("Onion", "piece")
	var list []stock.ManageIngredient
	c.must(c.asMeron, "GET", "/manage/ingredients", nil, 200).decode(&list)
	var found bool
	for _, g := range list {
		found = found || (g.Name == "Onion" && g.Unit == "piece" && g.Kind == "food")
	}
	if !found {
		t.Errorf("Bole's onion (%s) is not in the cafe's list: %+v", onion, list)
	}
	// A branch's row ID is not the cafe's.
	c.must(c.asSara, "PATCH", "/manage/ingredients/"+onion.String(), map[string]any{}, 404)
}

func TestWhatABranchRecorded(t *testing.T) {
	c := newCafe(t)
	beef := c.cafeIngredient("Beef", "g", "food")
	sugar := c.cafeIngredient("Sugar", "g", "food")
	path := "/manage/branches/" + c.bole.String() + "/stock"

	// Never recorded: unknown, not zero.
	if l := lineOf(c.branchStock("sara", c.bole), beef); l.Quantity != nil || l.Level != nil {
		t.Errorf("beef before anything: %+v", l)
	}
	c.must(c.asSara, "POST", path+"/deliveries", map[string]any{
		"day": "2026-12-08", "supplier": "Merkato", "lines": []any{map[string]any{"ingredient_id": beef, "amount": 1000}},
	}, 201)
	if l := lineOf(c.branchStock("sara", c.bole), beef); l.Quantity == nil || *l.Quantity != 1000 || levelText(l.Level) != "ok" {
		t.Errorf("beef delivered: %+v", l)
	}
	// 900 g used of 1000 in the last 7 days: 100 g lasts less than 2 days.
	c.must(c.asSara, "POST", path+"/moves", map[string]any{"ingredient_id": beef, "kind": "used", "amount": 900}, 201)
	if l := lineOf(c.branchStock("sara", c.bole), beef); levelText(l.Level) != "low" {
		t.Errorf("beef after use: %+v", l)
	}
	c.must(c.asSara, "POST", path+"/counts", map[string]any{"lines": []any{
		map[string]any{"ingredient_id": beef, "amount": 0}, map[string]any{"ingredient_id": sugar, "amount": 500},
	}}, 201)
	s := c.branchStock("sara", c.bole)
	if l := lineOf(s, beef); levelText(l.Level) != "out" {
		t.Errorf("beef counted at 0: %+v", l)
	}
	// Sugar's first count starts its stock: nothing was missing.
	var sugarCount, beefCount *stock.ManageStockMove
	for i, m := range s.Moves {
		if m.Kind == "counted" && m.IngredientID == sugar {
			sugarCount = &s.Moves[i]
		}
		if m.Kind == "counted" && m.IngredientID == beef {
			beefCount = &s.Moves[i]
		}
	}
	if sugarCount == nil || !sugarCount.First || sugarCount.Amount != 500 || beefCount == nil || beefCount.First || beefCount.Amount != -100 {
		t.Errorf("the counts: sugar %+v, beef %+v", sugarCount, beefCount)
	}
	// The delivery kept its day and supplier.
	var delivery *stock.ManageStockMove
	for i, m := range s.Moves {
		if m.Kind == "delivered" {
			delivery = &s.Moves[i]
		}
	}
	if delivery == nil || delivery.Day == nil || *delivery.Day != "2026-12-08" || delivery.Supplier == nil || *delivery.Supplier != "Merkato" || delivery.By != "Sara Haile" {
		t.Errorf("the delivery: %+v", delivery)
	}

	// What the pages refuse.
	for _, bad := range []map[string]any{
		{"ingredient_id": beef, "kind": "waste", "amount": 10},
		{"ingredient_id": beef, "kind": "waste", "amount": 10, "reason": "other"},
		{"ingredient_id": beef, "kind": "used", "amount": 0},
		{"ingredient_id": beef, "kind": "delivered", "amount": 10, "reason": "spoiled"},
		{"ingredient_id": uuid.New(), "kind": "delivered", "amount": 10},
		{"ingredient_id": beef, "kind": "sold", "amount": 10},
	} {
		if a := c.do(c.asSara, "POST", path+"/moves", bad); a.status != 422 {
			t.Errorf("%v: %d %s", bad, a.status, a.body)
		}
	}
	// More than there is: count it first. Nothing was taken off.
	for _, more := range []map[string]any{
		{"ingredient_id": beef, "kind": "used", "amount": 1},
		{"ingredient_id": sugar, "kind": "waste", "amount": 501, "reason": "spoiled"},
	} {
		if a := c.do(c.asSara, "POST", path+"/moves", more); a.status != 409 || a.code() != "not_enough" {
			t.Errorf("%v: %d %s", more, a.status, a.body)
		}
	}
	if l := lineOf(c.branchStock("sara", c.bole), sugar); l.Quantity == nil || *l.Quantity != 500 {
		t.Errorf("sugar after the refusals: %+v", l)
	}
	if a := c.do(c.asSara, "POST", path+"/deliveries", map[string]any{"day": "2026-10-01", "lines": []any{map[string]any{"ingredient_id": beef, "amount": 1}}}); a.status != 422 || a.fields()["day"] != "out_of_range" {
		t.Errorf("a delivery of long ago: %d %s", a.status, a.body)
	}
	// Another manager's branch is not found; the owner sees every branch.
	c.must(c.asMeron, "GET", path, nil, 404)
	c.must(c.asMeron, "POST", path+"/moves", map[string]any{"ingredient_id": beef, "kind": "delivered", "amount": 10}, 404)
	c.must(c.asSara, "GET", "/manage/stock", nil, 403)
	var all []stock.ManageBranchStockLines
	c.must(c.asOwner, "GET", "/manage/stock", nil, 200).decode(&all)
	if len(all) != 2 {
		t.Errorf("every branch: %+v", all)
	}
}

func TestStockSentToAnotherBranch(t *testing.T) {
	c := newCafe(t)
	beef := c.cafeIngredient("Beef", "g", "food")
	bole, piassa := "/manage/branches/"+c.bole.String()+"/stock", "/manage/branches/"+c.piassa.String()+"/stock"
	c.must(c.asSara, "POST", bole+"/moves", map[string]any{"ingredient_id": beef, "kind": "delivered", "amount": 1000}, 201)

	// Not more than Bole has, and Piassa never recorded any.
	if a := c.do(c.asSara, "POST", bole+"/transfers", map[string]any{"ingredient_id": beef, "amount": 1001, "to": c.piassa}); a.status != 409 || a.code() != "not_enough" {
		t.Errorf("sending too much: %d %s", a.status, a.body)
	}
	if a := c.do(c.asMeron, "POST", piassa+"/transfers", map[string]any{"ingredient_id": beef, "amount": 1, "to": c.bole}); a.status != 409 || a.code() != "not_enough" {
		t.Errorf("sending what was never recorded: %d %s", a.status, a.body)
	}

	var sent stock.ManageBranchStock
	c.must(c.asSara, "POST", bole+"/transfers", map[string]any{"ingredient_id": beef, "amount": 300, "to": c.piassa}, 201).decode(&sent)
	if l := lineOf(sent, beef); *l.Quantity != 700 || len(sent.Outgoing) != 1 {
		t.Fatalf("sent: %+v %+v", l, sent.Outgoing)
	}
	transfer := sent.Outgoing[0].ID.String()
	// It is on its way: Piassa sees it coming, and has nothing of it yet.
	waiting := c.branchStock("meron", c.piassa)
	if l := lineOf(waiting, beef); l.Quantity != nil || len(waiting.Incoming) != 1 {
		t.Errorf("Piassa before: %+v %+v", l, waiting.Incoming)
	}
	// Only the receiver says it arrived.
	c.must(c.asSara, "POST", piassa+"/transfers/"+transfer+"/receive", nil, 404)
	c.must(c.asSara, "POST", bole+"/transfers/"+transfer+"/receive", nil, 404)
	var got stock.ManageBranchStock
	c.must(c.asMeron, "POST", piassa+"/transfers/"+transfer+"/receive", nil, 200).decode(&got)
	if l := lineOf(got, beef); l.Quantity == nil || *l.Quantity != 300 || len(got.Incoming) != 0 {
		t.Errorf("Piassa after: %+v", l)
	}
	if a := c.do(c.asSara, "DELETE", bole+"/transfers/"+transfer, nil); a.status != 409 || a.code() != "transfer_done" {
		t.Errorf("taking back what arrived: %d %s", a.status, a.body)
	}
	// Sent and taken back: Bole has it all again.
	c.must(c.asSara, "POST", bole+"/transfers", map[string]any{"ingredient_id": beef, "amount": 100, "to": c.piassa}, 201).decode(&sent)
	var back stock.ManageBranchStock
	c.must(c.asSara, "DELETE", bole+"/transfers/"+sent.Outgoing[0].ID.String(), nil, 200).decode(&back)
	if l := lineOf(back, beef); *l.Quantity != 700 || len(back.Outgoing) != 0 {
		t.Errorf("taken back: %+v", l)
	}
	kinds := map[string]int{}
	for _, m := range back.Moves {
		kinds[m.Kind]++
		if m.Kind == "sent" && (m.OtherBranch == nil || *m.OtherBranch != c.piassa) {
			t.Errorf("a sent move's other branch: %+v", m)
		}
	}
	if kinds["sent"] != 2 || kinds["returned"] != 1 {
		t.Errorf("Bole's moves: %v", kinds)
	}
	if a := c.do(c.asSara, "POST", bole+"/transfers", map[string]any{"ingredient_id": beef, "amount": 1, "to": c.bole}); a.status != 422 {
		t.Errorf("sent to itself: %d %s", a.status, a.body)
	}
}

func TestACafeRecipeReachesTheCopies(t *testing.T) {
	c := newCafe(t)
	beef := c.cafeIngredient("Beef", "g", "food")
	injera := c.cafeIngredient("Injera", "piece", "food")

	// The cafe menu's Tibs, with a Large size; Summit serves a copy of it.
	summit, cafeMenu, food, cafeTibs, cafeLarge := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	copyMenu, copyFood, copyTibs, copyLarge := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Summit')`, summit)
	c.exec(`INSERT INTO menus (id, name, cafe_menu) VALUES ($1, 'Cafe menu', true)`, cafeMenu)
	c.exec(`INSERT INTO menu_categories (id, menu_id, name) VALUES ($1, $2, 'Food')`, food, cafeMenu)
	c.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, price_cents) VALUES ($1, $2, $3, 'Tibs', 45000)`, cafeTibs, cafeMenu, food)
	c.exec(`INSERT INTO item_sizes (id, menu_id, item_id, name, price_cents) VALUES ($1, $2, $3, 'Large', 65000)`, cafeLarge, cafeMenu, cafeTibs)
	c.exec(`INSERT INTO menus (id, branch_id, name, source_menu_id) VALUES ($1, $2, 'Cafe menu', $3)`, copyMenu, summit, cafeMenu)
	c.exec(`INSERT INTO menu_categories (id, menu_id, name, source_id) VALUES ($1, $2, 'Food', $3)`, copyFood, copyMenu, food)
	c.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, price_cents, source_id) VALUES ($1, $2, $3, 'Tibs', 45000, $4)`,
		copyTibs, copyMenu, copyFood, cafeTibs)
	c.exec(`INSERT INTO item_sizes (id, menu_id, item_id, name, price_cents, source_id) VALUES ($1, $2, $3, 'Large', 65000, $4)`,
		copyLarge, copyMenu, copyTibs, cafeLarge)

	line := func(id uuid.UUID, q int) map[string]any { return map[string]any{"ingredient_id": id, "quantity": q} }
	c.must(c.asOwner, "PUT", "/manage/menu/items/"+cafeTibs.String()+"/recipe", map[string]any{
		"lines": []any{line(beef, 250), line(injera, 2)}, "options": map[string]any{},
		"sizes": map[string]any{cafeLarge.String(): []any{line(beef, 400)}},
	}, 200)
	c.must(c.asSara, "PUT", "/manage/menu/items/"+cafeTibs.String()+"/recipe", map[string]any{"lines": []any{}}, 403)

	// Summit's Tibs takes it, with Summit's own rows of the ingredients.
	branchRecipe := "/manage/branches/" + summit.String() + "/menu/items/" + copyTibs.String() + "/recipe"
	var r stock.ManageRecipe
	c.must(c.asOwner, "GET", branchRecipe, nil, 200).decode(&r)
	if r.Own || len(r.Lines) != 2 || len(r.Sizes[copyLarge.String()]) != 1 {
		t.Fatalf("Summit's tibs: %+v", r)
	}
	var uses map[uuid.UUID]int64
	err := c.db.InSnapshot(context.Background(), func(tx db.Tx) error {
		got, err := c.stock.Uses(context.Background(), tx, copyTibs, &copyLarge, nil)
		uses = map[uuid.UUID]int64{}
		for _, u := range got {
			uses[u.IngredientID] = u.Amount
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 1 {
		t.Errorf("a large tibs at Summit takes %v, want only the size's beef", uses)
	}
	// Summit's rows are not counted until something is recorded there.
	var recorded int
	if err := c.db.QueryRow(context.Background(), `SELECT count(*) FROM ingredients WHERE branch_id = $1 AND recorded`, summit).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 0 {
		t.Errorf("%d of Summit's rows are counted", recorded)
	}

	// Summit's own: the cafe's next change does not reach it, until it
	// follows the cafe's again.
	c.must(c.asOwner, "PUT", branchRecipe, map[string]any{"lines": []any{line(beef, 300)}, "sizes": map[string]any{}, "options": map[string]any{}}, 200).decode(&r)
	if !r.Own || len(r.Lines) != 1 {
		t.Errorf("Summit's own: %+v", r)
	}
	c.must(c.asOwner, "PUT", "/manage/menu/items/"+cafeTibs.String()+"/recipe", map[string]any{
		"lines": []any{line(beef, 200)}, "sizes": map[string]any{}, "options": map[string]any{},
	}, 200)
	c.must(c.asOwner, "GET", branchRecipe, nil, 200).decode(&r)
	if !r.Own || r.Lines[0].Quantity != 300 {
		t.Errorf("Summit's own after the cafe's change: %+v", r)
	}
	c.must(c.asOwner, "DELETE", branchRecipe, nil, 200).decode(&r)
	if r.Own || len(r.Lines) != 1 || r.Lines[0].Quantity != 200 {
		t.Errorf("Summit follows again: %+v", r)
	}
	// Bole's own dish has no cafe recipe to follow.
	if a := c.do(c.asSara, "DELETE", "/manage/branches/"+c.bole.String()+"/menu/items/"+c.tibs.String()+"/recipe", nil); a.status != 409 || a.code() != "not_a_cafe_dish" {
		t.Errorf("Bole's tibs: %d %s", a.status, a.body)
	}
	var cafeUses []stock.ManageIngredientUse
	c.must(c.asSara, "GET", "/manage/menu/ingredient-uses", nil, 200).decode(&cafeUses)
	if len(cafeUses) != 1 || cafeUses[0].IngredientID != beef || cafeUses[0].Items[0].ID != cafeTibs {
		t.Errorf("the cafe's uses: %+v", cafeUses)
	}
}

func TestTheNightReportsStock(t *testing.T) {
	c := newCafe(t)
	beef := c.cafeIngredient("Beef", "g", "food")
	sugar := c.cafeIngredient("Sugar", "g", "food")
	path := "/manage/branches/" + c.bole.String() + "/stock"
	c.must(c.asSara, "POST", path+"/moves", map[string]any{"ingredient_id": beef, "kind": "delivered", "amount": 1000}, 201)
	c.must(c.asSara, "POST", path+"/moves", map[string]any{"ingredient_id": sugar, "kind": "delivered", "amount": 100}, 201)
	c.must(c.asSara, "POST", path+"/moves", map[string]any{"ingredient_id": beef, "kind": "waste", "amount": 50, "reason": "other", "note": "Fell"}, 201)
	c.must(c.asSara, "POST", path+"/counts", map[string]any{"lines": []any{map[string]any{"ingredient_id": beef, "amount": 900}}}, 201)
	c.must(c.asSara, "POST", path+"/moves", map[string]any{"ingredient_id": sugar, "kind": "used", "amount": 100}, 201)
	// Bole's tibs takes sugar (as a test), and Sara marks it sold out.
	var sugarRow uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT id FROM ingredients WHERE cafe_ingredient_id = $1`, sugar).Scan(&sugarRow); err != nil {
		t.Fatal(err)
	}
	c.recipe(item(c.tibs), sugarRow, 5)
	c.exec(`INSERT INTO audit_log (at, staff_id, staff_name, staff_role, branch_id, action, thing_type, thing_id, details)
		VALUES ($1, $2, 'Sara Haile', 'manager', $3, 'menu_item.sold_out', 'menu_item', $4, '{"sold_out": {"from": false, "to": true}}')`,
		now.Add(time.Second), c.asSara.StaffID, c.bole, c.tibs)

	var night stock.NightStock
	err := c.db.InSnapshot(context.Background(), func(tx db.Tx) error {
		var err error
		night, err = c.stock.NightStockOf(context.Background(), tx, c.bole, now.Add(-12*time.Hour), now.Add(2*time.Second))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if !night.Counted || len(night.Missing) != 1 || night.Missing[0].Amount != 50 || night.Missing[0].Name != "Beef" {
		t.Errorf("missing: %+v", night.Missing)
	}
	if len(night.Waste) != 1 || night.Waste[0].Reason != "other" || night.Waste[0].Note == nil || *night.Waste[0].Note != "Fell" {
		t.Errorf("waste: %+v", night.Waste)
	}
	if len(night.SoldOut) != 1 || night.SoldOut[0].Item.Name != "Tibs" || night.SoldOut[0].Ingredient.Name != "Sugar" || night.SoldOut[0].Level != "out" {
		t.Errorf("sold out: %+v", night.SoldOut)
	}
	if len(night.Buy) != 1 || night.Buy[0].Name != "Sugar" || night.Buy[0].Level != "out" || night.Buy[0].Left != 0 {
		t.Errorf("to buy: %+v", night.Buy)
	}
}

// The cafe's own measures (19 December 2026): a name for one, and packs.
func TestTheCafesOwnMeasures(t *testing.T) {
	c := newCafe(t)
	var list []stock.ManageIngredient
	find := func(name string) stock.ManageIngredient {
		t.Helper()
		for _, g := range list {
			if g.Name == name {
				return g
			}
		}
		t.Fatalf("no %s in %+v", name, list)
		return stock.ManageIngredient{}
	}
	pack := func(name string, size int) map[string]any { return map[string]any{"name": name, "size": size} }
	c.must(c.asSara, "POST", "/manage/ingredients", map[string]any{"name": "Beer", "unit": "piece", "kind": "drink",
		"packs": []any{map[string]any{"name": " Box ", "name_am": "ሳጥን", "size": 24}}}, 201).decode(&list)
	beer := find("Beer")
	if len(beer.Packs) != 1 || beer.Packs[0].Name != "Box" || *beer.Packs[0].NameAm != "ሳጥን" || beer.Packs[0].Size != 24 || beer.UnitName != nil {
		t.Errorf("beer: %+v", beer)
	}
	c.must(c.asSara, "POST", "/manage/ingredients", map[string]any{"name": "Eggs", "unit": "piece", "kind": "food",
		"unit_name": "tray", "unit_name_am": "ትሪ"}, 201).decode(&list)
	if eggs := find("Eggs"); eggs.UnitName == nil || *eggs.UnitName != "tray" || *eggs.UnitNameAm != "ትሪ" || len(eggs.Packs) != 0 {
		t.Errorf("eggs: %+v", eggs)
	}

	for _, tc := range []struct {
		more  map[string]any
		field string
	}{
		{map[string]any{"unit": "g", "unit_name": "cup"}, "unit_name"},
		{map[string]any{"unit_name_am": "ትሪ"}, "unit_name"},
		{map[string]any{"packs": []any{pack("box", 1)}}, "packs.0.size"},
		{map[string]any{"packs": []any{pack("", 12)}}, "packs.0.name"},
		{map[string]any{"packs": []any{pack("box", 12), pack("BOX", 24)}}, "packs.1.name"},
		{map[string]any{"unit_name": "tray", "packs": []any{pack("Tray", 12)}}, "packs.0.name"},
		{map[string]any{"packs": []any{pack("a", 2), pack("b", 3), pack("c", 4), pack("d", 5), pack("e", 6), pack("f", 7)}}, "packs"},
	} {
		body := map[string]any{"name": "Wrong", "unit": "piece", "kind": "food"}
		for k, v := range tc.more {
			body[k] = v
		}
		a := c.do(c.asSara, "POST", "/manage/ingredients", body)
		if _, ok := a.fields()[tc.field]; a.status != 422 || !ok {
			t.Errorf("%v: %d %s, want 422 on %s", tc.more, a.status, a.body, tc.field)
		}
	}

	// Two boxes and five came: 53 pieces. The box is 12 from now on; what is
	// written down stays.
	path := "/manage/branches/" + c.bole.String() + "/stock"
	c.must(c.asSara, "POST", path+"/moves", map[string]any{"ingredient_id": beer.ID, "kind": "delivered", "amount": 53}, 201)
	one := "/manage/ingredients/" + beer.ID.String()
	c.must(c.asSara, "PATCH", one, map[string]any{"name": "Beer", "unit": "piece", "packs": []any{pack("box", 12)}}, 200).decode(&list)
	if got := find("Beer"); len(got.Packs) != 1 || got.Packs[0].Size != 12 {
		t.Errorf("the new box: %+v", got)
	}
	if l := lineOf(c.branchStock("sara", c.bole), beer.ID); l.Quantity == nil || *l.Quantity != 53 {
		t.Errorf("the stock after: %+v", l)
	}
	// A page from before names no packs: they stay. An empty list takes them off.
	c.must(c.asSara, "PATCH", one, map[string]any{"name": "Cold beer", "unit": "piece"}, 200).decode(&list)
	if got := find("Cold beer"); len(got.Packs) != 1 {
		t.Errorf("an old page took the packs: %+v", got)
	}
	c.must(c.asSara, "PATCH", one, map[string]any{"name": "Beer", "unit": "piece", "packs": []any{}}, 200).decode(&list)
	if got := find("Beer"); len(got.Packs) != 0 {
		t.Errorf("no packs: %+v", got)
	}
}
