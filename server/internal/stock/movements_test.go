package stock_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock"
)

var now = time.Date(2026, 12, 10, 12, 41, 7, 0, time.UTC)

// order is an order of Bole's table 1, confirmed by Dawit, made the first
// time a line is asked for.
func (c *cafe) order() uuid.UUID {
	c.t.Helper()
	var id uuid.UUID
	err := c.db.QueryRow(context.Background(), `SELECT id FROM orders LIMIT 1`).Scan(&id)
	if err == nil {
		return id
	}
	area, table, visit := uuid.New(), uuid.New(), uuid.New()
	id = uuid.New()
	c.exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $2, 'Hall')`, area, c.bole)
	c.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES ($1, $2, $3, 1, $4)`, table, c.bole, area, "sticker1"+table.String()[:12])
	c.exec(`INSERT INTO table_visits (id, branch_id, table_id, state, opened_at, opened_by) VALUES ($1, $2, $3, 'open', $4, $5)`,
		visit, c.bole, table, now, c.asDawit.StaffID)
	c.exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, sent_by, state, sent_at, handled_by, handled_at)
		VALUES ($1, $2, $3, $4, 'waiter', gen_random_uuid(), $5, 'confirmed', $6, $5, $6)`, id, c.bole, table, visit, c.asDawit.StaffID, now)
	return id
}

// line adds a line of quantity items to the order, in the state given,
// with its size (nil: none) and options.
func (c *cafe) line(state string, item uuid.UUID, size *uuid.UUID, quantity int, options ...uuid.UUID) uuid.UUID {
	c.t.Helper()
	order := c.order()
	chosen := []map[string]any{}
	for _, o := range options {
		chosen = append(chosen, map[string]any{"option_id": o, "name": "An option", "name_am": nil, "extra_price_cents": 0})
	}
	raw, err := json.Marshal(chosen)
	if err != nil {
		c.t.Fatal(err)
	}
	id := uuid.New()
	c.exec(`INSERT INTO order_items (id, order_id, position, item_id, size_id, name, options, quantity, unit_price_cents, state,
			refused_reason, cancelled_by, cancelled_at, cancel_reason)
		SELECT $1, $2, coalesce(max(position) + 1, 0), $3, $4, 'A dish', $5, $6, 45000, $7::text,
			CASE WHEN $7 = 'refused' THEN 'other' END,
			CASE WHEN $7 = 'cancelled' THEN $8::uuid END,
			CASE WHEN $7 = 'cancelled' THEN $9::timestamptz END,
			CASE WHEN $7 = 'cancelled' THEN 'Spilt' END
		FROM order_items WHERE order_id = $2`,
		id, order, item, size, raw, quantity, state, c.asSara.StaffID, now)
	return id
}

// sell asks the stock to sell the lines, as live service does when it
// confirms them.
func (c *cafe) sell(lines ...uuid.UUID) {
	c.t.Helper()
	err := c.db.InTx(context.Background(), func(tx db.Tx) error {
		return c.stock.Sell(context.Background(), tx, lines, c.asDawit.StaffID, now)
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

// putBack asks the stock to put back what the part cancelled of a line
// took, as live service does when Sara cancels some or all of it.
func (c *cafe) putBack(line uuid.UUID, from, to int32) {
	c.t.Helper()
	err := c.db.InTx(context.Background(), func(tx db.Tx) error {
		return c.stock.PutBack(context.Background(), tx, line, from, to, c.asSara.StaffID, now)
	})
	if err != nil {
		c.t.Fatal(err)
	}
}

// stocks is the stock of each of Bole's ingredients, as the stock list
// says it.
func (c *cafe) stocks() map[uuid.UUID]int64 {
	c.t.Helper()
	var list stock.IngredientList
	c.must(c.asSara, "GET", "/branches/"+c.bole.String()+"/ingredients", nil, 200).decode(&list)
	out := map[uuid.UUID]int64{}
	for _, g := range list.Ingredients {
		out[g.ID] = g.Stock
	}
	return out
}

// TestTwoTibsThenOneCancelled is the task's "done when": confirming 2 tibs
// takes 500 g beef and 4 injera; cancelling one puts half back. What comes
// back is what was taken, even when the recipe has changed since.
func TestTwoTibsThenOneCancelled(t *testing.T) {
	c := newCafe(t)
	beef, onion, injera := c.ingredient("Beef", "g"), c.ingredient("Onion", "piece"), c.ingredient("Injera", "piece")
	c.recipe(item(c.tibs), beef, 250, onion, 1, injera, 2)

	tibs := c.line("confirmed", c.tibs, nil, 2)
	c.sell(tibs)
	if got, want := c.stocks(), map[uuid.UUID]int64{beef: -500, onion: -2, injera: -4}; !reflect.DeepEqual(got, want) {
		t.Errorf("2 tibs confirmed: the stock is %v, want %v", got, want)
	}

	c.putBack(tibs, 2, 1)
	if got, want := c.stocks(), map[uuid.UUID]int64{beef: -250, onion: -1, injera: -2}; !reflect.DeepEqual(got, want) {
		t.Errorf("1 of them cancelled: the stock is %v, want %v", got, want)
	}

	// The recipe changes; the last tibs gives back what it took.
	c.recipe(item(c.tibs), beef, 300, injera, 3)
	c.putBack(tibs, 1, 0)
	if got, want := c.stocks(), map[uuid.UUID]int64{beef: 0, onion: 0, injera: 0}; !reflect.DeepEqual(got, want) {
		t.Errorf("the other cancelled: the stock is %v, want %v", got, want)
	}
	// Nothing is left to put back.
	c.putBack(tibs, 1, 0)
	if got := c.movements(beef); len(got) != 3 {
		t.Errorf("putting back twice wrote %d movements", len(got))
	}

	// What each movement says.
	got := c.movements(injera)
	want := []stock.StockMovement{
		{ID: got[0].ID, IngredientID: injera, Kind: "cancelled", Amount: 2, OrderItemID: &tibs, StaffID: c.asSara.StaffID, At: now},
		{ID: got[1].ID, IngredientID: injera, Kind: "cancelled", Amount: 2, OrderItemID: &tibs, StaffID: c.asSara.StaffID, At: now},
		{ID: got[2].ID, IngredientID: injera, Kind: "sold", Amount: -4, OrderItemID: &tibs, StaffID: c.asDawit.StaffID, At: now},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("injera's movements, newest first:\n  %+v\nwant\n  %+v", got, want)
	}
}

// movements is all of an ingredient's movements, newest first.
func (c *cafe) movements(g uuid.UUID) []stock.StockMovement {
	c.t.Helper()
	var page stock.StockMovementList
	c.must(c.asSara, "GET", "/ingredients/"+g.String()+"/movements?limit=200", nil, 200).decode(&page)
	if page.Next != nil {
		c.t.Fatalf("more than a page")
	}
	return page.Movements
}

// TestWhatALineSells: its size and options, times its quantity; only a
// confirmed line; nothing for an item with no recipe.
func TestWhatALineSells(t *testing.T) {
	c := newCafe(t)
	beef, onion, injera := c.ingredient("Beef", "g"), c.ingredient("Onion", "piece"), c.ingredient("Injera", "piece")
	bedele := c.ingredient("Bedele", "bottle")
	c.recipe(item(c.tibs), beef, 250, onion, 1, injera, 2)
	c.recipe(size(c.large), beef, 400, onion, 1, injera, 3)
	c.recipe(option(c.noOnion), onion, -1)
	c.recipe(option(c.extraInjera), injera, 1)
	c.recipe(item(c.beer), bedele, 1)

	c.sell(
		c.line("confirmed", c.tibs, &c.large, 3, c.noOnion, c.extraInjera), // 1200 beef, 12 injera
		c.line("confirmed", c.tibs, &c.regular, 1, c.extraInjera),          // 250 beef, 1 onion, 3 injera
		c.line("confirmed", c.beer, nil, 4),                                // 4 bottles
		c.line("confirmed", c.piassaTibs, nil, 1),                          // no recipe
		c.line("waiting", c.tibs, nil, 5),
		c.line("refused", c.tibs, nil, 5),
		c.line("cancelled", c.tibs, nil, 5),
	)
	c.sell()
	want := map[uuid.UUID]int64{beef: -1450, onion: -1, injera: -15, bedele: -4}
	if got := c.stocks(); !reflect.DeepEqual(got, want) {
		t.Errorf("the stock is %v, want %v", got, want)
	}
	// Stock never blocks a sale: it is below zero, and low.
	var list stock.IngredientList
	c.must(c.asSara, "GET", "/branches/"+c.bole.String()+"/ingredients", nil, 200).decode(&list)
	for _, g := range list.Ingredients {
		if !g.Low {
			t.Errorf("%s at %d is not low", g.Name, g.Stock)
		}
	}
	// The stock is the sum of the movements.
	var bad int
	err := c.db.QueryRow(context.Background(), `
		SELECT count(*) FROM ingredients g
		WHERE g.stock <> (SELECT coalesce(sum(amount), 0) FROM stock_movements m WHERE m.ingredient_id = g.id)`).Scan(&bad)
	if err != nil || bad != 0 {
		t.Errorf("%d ingredients' stock is not the sum of their movements (%v)", bad, err)
	}
}

// TestReadingTheMovements: in pages, newest first, by the branch's manager
// and the owner.
func TestReadingTheMovements(t *testing.T) {
	c := newCafe(t)
	beef := c.ingredient("Beef", "g")
	c.recipe(item(c.tibs), beef, 250)
	var lines []uuid.UUID
	for n := 1; n <= 5; n++ {
		l := c.line("confirmed", c.tibs, nil, n)
		c.sell(l)
		lines = append(lines, l)
	}
	path := "/ingredients/" + beef.String() + "/movements"

	var seen []int64
	next := ""
	for pages := 0; ; pages++ {
		var page stock.StockMovementList
		q := "?limit=2"
		if next != "" {
			q += "&before=" + next
		}
		c.must(c.asOwner, "GET", path+q, nil, 200).decode(&page)
		for _, m := range page.Movements {
			seen = append(seen, m.Amount)
		}
		if page.Next == nil {
			if pages != 2 {
				t.Errorf("%d pages, want 3", pages+1)
			}
			break
		}
		next = *page.Next
	}
	if want := []int64{-1250, -1000, -750, -500, -250}; !reflect.DeepEqual(seen, want) {
		t.Errorf("the pages hold %v, want %v", seen, want)
	}

	for name, tc := range map[string]struct {
		who    *actor.Actor
		path   string
		status int
	}{
		"the default page":   {c.asSara, path, 200},
		"a waiter":           {c.asDawit, path, 403},
		"Piassa's manager":   {c.asMeron, path, 404},
		"no such ingredient": {c.asOwner, "/ingredients/" + uuid.NewString() + "/movements", 404},
		"limit 0":            {c.asSara, path + "?limit=0", 422},
		"limit 201":          {c.asSara, path + "?limit=201", 422},
		"a made-up cursor":   {c.asSara, path + "?before=42", 422},
	} {
		if a := c.do(tc.who, "GET", tc.path, nil); a.status != tc.status {
			t.Errorf("%s: %d %s, want %d", name, a.status, a.body, tc.status)
		}
	}
}

// TestAMovementIsKept: never changed or deleted, and the database keeps
// the rules of the kinds.
func TestAMovementIsKept(t *testing.T) {
	c := newCafe(t)
	beef := c.ingredient("Beef", "g")
	c.recipe(item(c.tibs), beef, 250)
	tibs := c.line("confirmed", c.tibs, nil, 1)
	c.sell(tibs)
	ctx := context.Background()
	for _, sql := range []string{`UPDATE stock_movements SET amount = 0`, `DELETE FROM stock_movements`} {
		_, err := c.db.Exec(ctx, sql)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23001" {
			t.Errorf("%s: %v", sql, err)
		}
	}
	add := func(kind string, amount int, line *uuid.UUID, counted *int) error {
		_, err := c.db.Exec(ctx, `INSERT INTO stock_movements (branch_id, ingredient_id, kind, amount, order_item_id, counted, staff_id, at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now())`, c.bole, beef, kind, amount, line, counted, c.asSara.StaffID)
		return err
	}
	six := 6
	for name, err := range map[string]error{
		"sold, given back":       add("sold", 250, &tibs, nil),
		"cancelled, taken":       add("cancelled", -250, &tibs, nil),
		"sold, of no line":       add("sold", -250, nil, nil),
		"delivered, of a line":   add("delivered", 250, &tibs, nil),
		"counted, with no count": add("counted", -6, nil, nil),
		"waste, with a count":    add("waste", -6, nil, &six),
		"a kind unknown":         add("eaten", -6, nil, nil),
		"in Piassa": func() error {
			_, err := c.db.Exec(ctx, `INSERT INTO stock_movements (branch_id, ingredient_id, kind, amount, staff_id, at) VALUES ($1, $2, 'waste', -1, $3, now())`, c.piassa, beef, c.asSara.StaffID)
			return err
		}(),
	} {
		if err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	if err := add("delivered", 1000, nil, nil); err == nil {
		t.Error("a delivery of no entry: taken")
	}
	if got := c.stocks()[beef]; got != -250 {
		t.Errorf("the stock is %d, want -250", got)
	}
}

// TestSalesAtOnce: two confirmations that use the same ingredients, their
// lines in opposite orders, both go through, every time.
func TestSalesAtOnce(t *testing.T) {
	c := newCafe(t)
	beef, injera := c.ingredient("Beef", "g"), c.ingredient("Injera", "piece")
	bedele := c.ingredient("Bedele", "bottle")
	c.recipe(item(c.tibs), beef, 250, injera, 2)
	c.recipe(item(c.beer), bedele, 1)
	c.recipe(option(c.extraInjera), injera, 1)
	for range 20 {
		a := []uuid.UUID{c.line("confirmed", c.beer, nil, 1), c.line("confirmed", c.tibs, nil, 1, c.extraInjera)}
		b := []uuid.UUID{c.line("confirmed", c.tibs, nil, 1), c.line("confirmed", c.beer, nil, 1)}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, lines := range [][]uuid.UUID{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				errs[i] = c.db.InTx(context.Background(), func(tx db.Tx) error {
					return c.stock.Sell(context.Background(), tx, lines, c.asDawit.StaffID, now)
				})
			}()
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := c.stocks(), map[uuid.UUID]int64{beef: -40 * 250, injera: -20*3 - 20*2, bedele: -40}; !reflect.DeepEqual(got, want) {
		t.Errorf("the stock is %v, want %v", got, want)
	}
}
