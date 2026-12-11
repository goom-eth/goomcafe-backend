package stock_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock"
)

// enter enters stock at Bole as Sara. lines alternate an ingredient and
// its amount; note "" is none.
func (c *cafe) enter(kind, note string, lines ...any) stock.StockEntry {
	c.t.Helper()
	body := entryBody(kind, note, lines...)
	var e stock.StockEntry
	c.must(c.asSara, "POST", "/branches/"+c.bole.String()+"/stock-entries", body, 201).decode(&e)
	return e
}

func entryBody(kind, note string, lines ...any) map[string]any {
	body := recipeBody(lines...)
	body["kind"] = kind
	if note != "" {
		body["note"] = note
	}
	return body
}

// TestACountShowsWhatIsMissing is the task's "done when": a count of 130
// injera against 136 shows "6 missing".
func TestACountShowsWhatIsMissing(t *testing.T) {
	c := newCafe(t)
	injera := c.ingredient("Injera", "piece")
	c.must(c.asSara, "PATCH", "/ingredients/"+injera.String(), map[string]any{"warn_at": 20}, 200)
	c.recipe(item(c.tibs), injera, 2)
	c.enter("delivered", "", injera, 140)
	c.sell(c.line("confirmed", c.tibs, nil, 2))
	if got := c.stocks()[injera]; got != 136 {
		t.Fatalf("before the count, the stock is %d, want 136", got)
	}

	e := c.enter("counted", "", injera, 130)
	m := e.Movements
	if len(m) != 1 || m[0].Kind != "counted" || m[0].Amount != -6 || m[0].Counted == nil || *m[0].Counted != 130 ||
		m[0].EntryID == nil || *m[0].EntryID != e.ID || m[0].OrderItemID != nil || m[0].StaffID != c.asSara.StaffID {
		t.Errorf("the count's movement: %+v", m)
	}
	if e.Kind != "counted" || e.Note != nil || e.StaffID != c.asSara.StaffID || !e.At.Equal(now) ||
		len(e.Ingredients) != 1 || e.Ingredients[0].Stock != 130 || e.Ingredients[0].Low {
		t.Errorf("the entry: %+v", e)
	}
	// The movements say it, newest first.
	if got := c.movements(injera); len(got) != 3 || got[0].Amount != -6 || got[1].Kind != "sold" || got[2].Kind != "delivered" {
		t.Errorf("injera's movements: %+v", got)
	}

	// A count that matches writes 0; a count of nothing empties it.
	if e := c.enter("counted", "", injera, 130); e.Movements[0].Amount != 0 || e.Ingredients[0].Stock != 130 {
		t.Errorf("a count that matches: %+v", e)
	}
	if e := c.enter("counted", "Ran out at lunch", injera, 0); e.Movements[0].Amount != -130 || e.Ingredients[0].Stock != 0 ||
		*e.Note != "Ran out at lunch" || *e.Movements[0].Note != "Ran out at lunch" || !e.Ingredients[0].Low {
		t.Errorf("a count of 0: %+v", e)
	}
}

// TestDeliveriesAndWaste: "+20 kg beef"; waste takes off, and says why;
// several ingredients in one entry, in its order; one audit entry.
func TestDeliveriesAndWaste(t *testing.T) {
	c := newCafe(t)
	beef, onion := c.ingredient("Beef", "g"), c.ingredient("Onion", "piece")

	e := c.enter("delivered", "", beef, 20_000, onion, 50)
	if len(e.Movements) != 2 || e.Movements[0].IngredientID != beef || e.Movements[0].Amount != 20_000 ||
		e.Movements[1].IngredientID != onion || e.Movements[1].Amount != 50 || e.Movements[0].Counted != nil ||
		len(e.Ingredients) != 2 || e.Ingredients[0].Stock != 20_000 || e.Ingredients[1].Stock != 50 {
		t.Errorf("the delivery: %+v", e)
	}
	w := c.enter("waste", "  Dropped on the floor ", beef, 500)
	if *w.Note != "Dropped on the floor" || w.Movements[0].Amount != -500 || w.Ingredients[0].Stock != 19_500 {
		t.Errorf("the waste: %+v", w)
	}
	if got, want := c.stocks(), map[uuid.UUID]int64{beef: 19_500, onion: 50}; !reflect.DeepEqual(got, want) {
		t.Errorf("the stock is %v, want %v", got, want)
	}

	var action, details string
	var thing uuid.UUID
	err := c.db.QueryRow(context.Background(), `
		SELECT action, thing_id, details::text FROM audit_log WHERE action = 'stock.entered' ORDER BY seq DESC LIMIT 1`).Scan(&action, &thing, &details)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"kind": {"to": "waste", "from": null}, "note": {"to": "Dropped on the floor", "from": null}, "lines": {"to": [{"name": "Beef", "amount": 500, "movement": -500, "ingredient_id": "` + beef.String() + `"}], "from": null}}`
	if thing != w.ID || details != want {
		t.Errorf("the log says %s %s\n  %s\nwant\n  %s", action, thing, details, want)
	}

	// An entry, like its movements, is kept as it is.
	for _, sql := range []string{`UPDATE stock_entries SET note = 'x'`, `DELETE FROM stock_entries`} {
		_, err := c.db.Exec(context.Background(), sql)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23001" {
			t.Errorf("%s: %v", sql, err)
		}
	}
}

// TestWhatAnEntryRefuses: the body, the ingredients, and who may enter.
func TestWhatAnEntryRefuses(t *testing.T) {
	c := newCafe(t)
	beef, onion := c.ingredient("Beef", "g"), c.ingredient("Onion", "piece")
	off := c.ingredient("Old beef", "g")
	c.must(c.asSara, "PATCH", "/ingredients/"+off.String(), map[string]any{"active": false}, 200)
	var piassaBeef stock.Ingredient
	c.must(c.asMeron, "POST", "/branches/"+c.piassa.String()+"/ingredients", map[string]any{"name": "Beef", "unit": "g"}, 201).decode(&piassaBeef)
	entries := "/branches/" + c.bole.String() + "/stock-entries"

	many := []any{}
	for range 201 {
		many = append(many, uuid.NewString(), 1)
	}
	for name, tc := range map[string]struct {
		body   any
		fields map[string]string
	}{
		"no kind":             {map[string]any{"lines": []any{map[string]any{"ingredient_id": beef, "amount": 1}}}, map[string]string{"kind": "required"}},
		"a kind unknown":      {entryBody("sold", "", beef, 1), map[string]string{"kind": "invalid"}},
		"no lines":            {map[string]any{"kind": "delivered"}, map[string]string{"lines": "required"}},
		"empty lines":         {entryBody("delivered", ""), map[string]string{"lines": "required"}},
		"201 lines":           {entryBody("delivered", "", many...), map[string]string{"lines": "too_long"}},
		"waste, why not said": {entryBody("waste", "", beef, 1), map[string]string{"note": "required"}},
		"a note of spaces":    {entryBody("delivered", "   ", beef, 1), map[string]string{"note": "required"}},
		"a note too long":     {entryBody("waste", strings.Repeat("x", 201), beef, 1), map[string]string{"note": "too_long"}},
		"nothing delivered":   {entryBody("delivered", "", beef, 0), map[string]string{"lines.0.amount": "out_of_range"}},
		"nothing wasted":      {entryBody("waste", "Burnt", beef, 0), map[string]string{"lines.0.amount": "out_of_range"}},
		"a count below 0":     {entryBody("counted", "", beef, -1), map[string]string{"lines.0.amount": "out_of_range"}},
		"too much":            {entryBody("delivered", "", beef, 100_000_001), map[string]string{"lines.0.amount": "out_of_range"}},
		"no amount":           {map[string]any{"kind": "delivered", "lines": []any{map[string]any{"ingredient_id": beef}}}, map[string]string{"lines.0.amount": "required"}},
		"twice":               {entryBody("delivered", "", beef, 1, onion, 1, beef, 2), map[string]string{"lines.2.ingredient_id": "duplicate"}},
		"not an ID":           {entryBody("delivered", "", "beef", 1), map[string]string{"lines.0.ingredient_id": "invalid"}},
		"Piassa's beef":       {entryBody("delivered", "", onion, 1, piassaBeef.ID, 1), map[string]string{"lines.1.ingredient_id": "not_found"}},
		"switched off":        {entryBody("counted", "", off, 1), map[string]string{"lines.0.ingredient_id": "not_found"}},
		"no such ingredient":  {entryBody("delivered", "", uuid.New(), 1), map[string]string{"lines.0.ingredient_id": "not_found"}},
	} {
		a := c.do(c.asSara, "POST", entries, tc.body)
		if a.status != 422 || !reflect.DeepEqual(a.fields(), tc.fields) {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	for name, tc := range map[string]struct {
		who    *actor.Actor
		path   string
		status int
	}{
		"a waiter":         {c.asDawit, entries, 403},
		"Piassa's manager": {c.asMeron, entries, 404},
		"no such branch":   {c.asOwner, "/branches/" + uuid.NewString() + "/stock-entries", 404},
		"the owner":        {c.asOwner, entries, 201},
	} {
		if a := c.do(tc.who, "POST", tc.path, entryBody("delivered", "", beef, 1)); a.status != tc.status {
			t.Errorf("%s: %d %s, want %d", name, a.status, a.body, tc.status)
		}
	}
	// Nothing refused was saved.
	var n int
	if err := c.db.QueryRow(context.Background(), `SELECT count(*) FROM stock_entries`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d entries saved (%v), want the owner's", n, err)
	}
}

// lowEvents is the number of stock.low events of each branch.
func (c *cafe) lowEvents() map[uuid.UUID]int {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(), `
		SELECT branch_id, all_waiters, cardinality(waiters), all_guests, cardinality(guests) FROM events WHERE kind = 'stock.low'`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	out := map[uuid.UUID]int{}
	for rows.Next() {
		var branch uuid.UUID
		var allWaiters, allGuests bool
		var waiters, guests int
		if err := rows.Scan(&branch, &allWaiters, &waiters, &allGuests, &guests); err != nil {
			c.t.Fatal(err)
		}
		if allWaiters || waiters != 0 || allGuests || guests != 0 {
			c.t.Errorf("stock.low goes beyond the managers and the owner")
		}
		out[branch]++
	}
	if err := rows.Err(); err != nil {
		c.t.Fatal(err)
	}
	return out
}

// TestTheManagersAreTold: when a movement brings an ingredient to its
// warning level or below, once; not while it stays low.
func TestTheManagersAreTold(t *testing.T) {
	c := newCafe(t)
	injera, beef := c.ingredient("Injera", "piece"), c.ingredient("Beef", "g")
	c.must(c.asSara, "PATCH", "/ingredients/"+injera.String(), map[string]any{"warn_at": 20}, 200)
	c.must(c.asSara, "PATCH", "/ingredients/"+beef.String(), map[string]any{"warn_at": 1000}, 200)
	c.recipe(item(c.tibs), injera, 2, beef, 250)

	told := func(step string, want int) {
		t.Helper()
		if got := c.lowEvents()[c.bole]; got != want {
			t.Errorf("%s: %d stock.low, want %d", step, got, want)
		}
	}
	c.enter("delivered", "", injera, 30, beef, 2000)
	told("a delivery", 0)
	c.sell(c.line("confirmed", c.tibs, nil, 4)) // injera 22, beef 1000: beef is low
	told("beef down to its level", 1)
	c.sell(c.line("confirmed", c.tibs, nil, 1)) // injera 20: low; beef 750
	told("injera down to its level", 2)
	c.enter("counted", "", injera, 10)
	told("a count while low", 2)
	c.enter("delivered", "", injera, 100, beef, 5000) // injera 110, beef 5750
	told("a delivery", 2)
	tibs := c.line("confirmed", c.tibs, nil, 30) // injera 50, beef -1750: one event for both
	c.sell(tibs)
	told("one sale, both low", 3)
	c.putBack(tibs, 30, 0)
	told("put back", 3)
	c.enter("waste", "Mould", injera, 100) // 110 to 10
	told("waste", 4)

	// A switched-off ingredient warns nobody.
	c.recipe(item(c.tibs))
	c.enter("delivered", "", beef, 10_000)
	c.must(c.asSara, "PATCH", "/ingredients/"+beef.String(), map[string]any{"active": false}, 200)
	c.must(c.asSara, "PATCH", "/ingredients/"+beef.String(), map[string]any{"active": true}, 200)
	told("switched on again", 4)
}

// TestTheWarnings: the low ingredients that are switched on, by name, each
// with the items of the menu whose recipe takes some of it.
func TestTheWarnings(t *testing.T) {
	c := newCafe(t)
	injera, onion, beef := c.ingredient("Injera", "piece"), c.ingredient("Onion", "piece"), c.ingredient("Beef", "g")
	bedele, off := c.ingredient("Bedele", "bottle"), c.ingredient("Old injera", "piece")
	for _, g := range []uuid.UUID{injera, onion, bedele} {
		c.must(c.asSara, "PATCH", "/ingredients/"+g.String(), map[string]any{"warn_at": 10}, 200)
	}
	c.enter("delivered", "", beef, 5000, bedele, 50)
	c.must(c.asSara, "PATCH", "/ingredients/"+off.String(), map[string]any{"active": false}, 200)
	// Tibs uses injera in a size's lines and through an option; onion only
	// comes back with "No onion". The beer is switched off.
	c.recipe(size(c.large), injera, 3, beef, 400)
	c.recipe(option(c.noOnion), onion, -1)
	c.recipe(option(c.extraInjera), injera, 1)
	c.recipe(item(c.beer), injera, 1)
	c.exec(`UPDATE menu_items SET active = false WHERE id = $1`, c.beer)

	path := "/branches/" + c.bole.String() + "/stock-warnings"
	var list stock.StockWarningList
	c.must(c.asDawit, "GET", path, nil, 200).decode(&list)
	var got []string
	for _, w := range list.Warnings {
		line := w.Ingredient.Name + ":"
		for _, it := range w.Items {
			line += " " + it.Name
		}
		got = append(got, line)
	}
	// Beef and Bedele are above their level; Old injera is switched off.
	if want := []string{"Injera: Tibs", "Onion:"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the warnings are %q, want %q", got, want)
	}
	if w := list.Warnings[0]; !w.Ingredient.Low || w.Ingredient.Stock != 0 || w.Items[0].ItemID != c.tibs || w.Items[0].NameAm != nil {
		t.Errorf("injera's warning: %+v", w)
	}

	for name, tc := range map[string]struct {
		who    *actor.Actor
		path   string
		status int
	}{
		"Sara":             {c.asSara, path, 200},
		"the owner":        {c.asOwner, path, 200},
		"Piassa's manager": {c.asMeron, path, 404},
		"no such branch":   {c.asOwner, "/branches/" + uuid.NewString() + "/stock-warnings", 404},
		"nobody":           {nil, path, 401},
	} {
		if a := c.do(tc.who, "GET", tc.path, nil); a.status != tc.status {
			t.Errorf("%s: %d %s, want %d", name, a.status, a.body, tc.status)
		}
	}
	// Piassa has nothing low.
	c.must(c.asMeron, "GET", "/branches/"+c.piassa.String()+"/stock-warnings", nil, 200).decode(&list)
	if len(list.Warnings) != 0 {
		t.Errorf("Piassa's warnings: %+v", list.Warnings)
	}
}

// TestEntriesAndSalesAtOnce: a count and a sale of the same ingredients at
// once, each of which may tell the managers, both go through, every time.
func TestEntriesAndSalesAtOnce(t *testing.T) {
	c := newCafe(t)
	beef, injera := c.ingredient("Beef", "g"), c.ingredient("Injera", "piece")
	for _, g := range []uuid.UUID{beef, injera} {
		c.must(c.asSara, "PATCH", "/ingredients/"+g.String(), map[string]any{"warn_at": 1000}, 200)
	}
	c.recipe(item(c.tibs), beef, 250, injera, 2)
	for range 20 {
		line := c.line("confirmed", c.tibs, nil, 4)
		var wg sync.WaitGroup
		var counted answer
		var sold error
		wg.Add(2)
		go func() {
			defer wg.Done()
			counted = c.do(c.asSara, "POST", "/branches/"+c.bole.String()+"/stock-entries", entryBody("counted", "", injera, 1001, beef, 1001))
		}()
		go func() {
			defer wg.Done()
			sold = c.db.InTx(context.Background(), func(tx db.Tx) error {
				return c.stock.Sell(context.Background(), tx, []uuid.UUID{line}, c.asDawit.StaffID, now)
			})
		}()
		wg.Wait()
		if counted.status != 201 || sold != nil {
			t.Fatalf("the count: %d %s; the sale: %v", counted.status, counted.body, sold)
		}
	}
}
