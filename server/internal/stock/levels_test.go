package stock_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock"
)

// levels is what the stock says of each serving at Bole.
func (c *cafe) levels(servings ...stock.Serving) []stock.Level {
	c.t.Helper()
	var out []stock.Level
	err := c.db.InSnapshot(context.Background(), func(tx db.Tx) error {
		var err error
		out, err = c.stock.Levels(context.Background(), tx, c.bole, servings)
		return err
	})
	if err != nil {
		c.t.Fatal(err)
	}
	return out
}

func left(n int64) *int64 { return &n }

// TestWhatTheWaiterIsTold is GOO-93: how many more of a dish the stock
// allows, and whether the waiter is warned.
func TestWhatTheWaiterIsTold(t *testing.T) {
	c := newCafe(t)
	beef, onion, injera := c.ingredient("Beef", "g"), c.ingredient("Onion", "piece"), c.ingredient("Injera", "piece")
	bedele := c.ingredient("Bedele", "bottle")
	c.must(c.asSara, "PATCH", "/ingredients/"+injera.String(), map[string]any{"warn_at": 10}, 200)
	c.must(c.asSara, "PATCH", "/ingredients/"+bedele.String(), map[string]any{"warn_at": 10}, 200)
	c.enter("delivered", "", beef, 1000, injera, 7, bedele, 50)
	// Tibs: 250 g beef, an onion and 2 injera; a large one 400 g and 3
	// injera; "No onion" gives the onion back, "Extra injera" adds one. A
	// beer takes a bottle.
	c.recipe(item(c.tibs), beef, 250, onion, 1, injera, 2)
	c.recipe(size(c.large), beef, 400, injera, 3)
	c.recipe(option(c.noOnion), onion, -1)
	c.recipe(option(c.extraInjera), injera, 1)
	c.recipe(item(c.beer), bedele, 1)

	type tc struct {
		name string
		sv   stock.Serving
		want stock.Level
	}
	cases := []tc{
		// There is no onion: a tibs with one is out.
		{"tibs", stock.Serving{Item: c.tibs}, stock.Level{Level: stock.LevelOut, Left: left(0)}},
		{"regular tibs", stock.Serving{Item: c.tibs, Size: &c.regular}, stock.Level{Level: stock.LevelOut, Left: left(0)}},
		// Without it: 7 injera make 3, at 2 each, and injera is low.
		{"tibs, no onion", stock.Serving{Item: c.tibs, Options: []uuid.UUID{c.noOnion}},
			stock.Level{Level: stock.LevelLow, Left: left(3)}},
		// A large one takes no onion: 1000 g of beef make 2, at 400 g.
		{"large tibs", stock.Serving{Item: c.tibs, Size: &c.large}, stock.Level{Level: stock.LevelLow, Left: left(2)}},
		{"large tibs, extra injera", stock.Serving{Item: c.tibs, Size: &c.large, Options: []uuid.UUID{c.extraInjera}},
			stock.Level{Level: stock.LevelLow, Left: left(1)}},
		// Bedele is above its level.
		{"beer", stock.Serving{Item: c.beer}, stock.Level{Level: stock.LevelOK, Left: left(50)}},
		// Nothing counted: no count, no warning.
		{"Piassa's tibs", stock.Serving{Item: c.piassaTibs}, stock.Level{Level: stock.LevelOK}},
	}
	servings := make([]stock.Serving, len(cases))
	for i, tc := range cases {
		servings[i] = tc.sv
	}
	for i, got := range c.levels(servings...) {
		if !reflect.DeepEqual(got, cases[i].want) {
			t.Errorf("%s: %s %v, want %s %v", cases[i].name, got.Level, deref(got.Left), cases[i].want.Level, deref(cases[i].want.Left))
		}
	}
	if got := c.levels(); len(got) != 0 {
		t.Errorf("no serving: %+v", got)
	}

	// Selling more than there is leaves the beef below nothing: no tibs
	// at all, never a count below 0.
	c.sell(c.line("confirmed", c.tibs, &c.large, 4))
	if got := c.levels(stock.Serving{Item: c.tibs, Size: &c.large}); got[0].Level != stock.LevelOut || *got[0].Left != 0 {
		t.Errorf("a large tibs with the beef gone: %s %v", got[0].Level, deref(got[0].Left))
	}
	// A stock at its warning level is low.
	c.must(c.asSara, "PATCH", "/ingredients/"+bedele.String(), map[string]any{"warn_at": 50}, 200)
	if got := c.levels(stock.Serving{Item: c.beer}); got[0].Level != stock.LevelLow || *got[0].Left != 50 {
		t.Errorf("a beer with Bedele at its level: %s %v", got[0].Level, deref(got[0].Left))
	}
}

func deref(n *int64) any {
	if n == nil {
		return nil
	}
	return *n
}

// TestLevelsTakeWhatASaleWould: what Levels counts a serving as taking is
// what Uses says a sale takes, for every size and every set of options.
func TestLevelsTakeWhatASaleWould(t *testing.T) {
	c := newCafe(t)
	beef, onion, injera := c.ingredient("Beef", "g"), c.ingredient("Onion", "piece"), c.ingredient("Injera", "piece")
	c.recipe(item(c.tibs), beef, 250, onion, 1, injera, 2)
	c.recipe(size(c.large), beef, 400, injera, 3)
	c.recipe(option(c.noOnion), onion, -1, injera, -2)
	c.recipe(option(c.extraInjera), injera, 1)
	c.recipe(item(c.beer), beef, 5)

	for _, it := range []uuid.UUID{c.tibs, c.beer, c.piassaTibs} {
		for _, sz := range []*uuid.UUID{nil, &c.regular, &c.large} {
			for _, opts := range [][]uuid.UUID{nil, {c.noOnion}, {c.extraInjera}, {c.noOnion, c.extraInjera}} {
				sv := stock.Serving{Item: it, Size: sz, Options: opts}
				var got map[uuid.UUID]int64
				err := c.db.InSnapshot(context.Background(), func(tx db.Tx) error {
					var err error
					got, err = c.stock.Takes(context.Background(), tx, c.bole, sv)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
				want := c.uses(it, sz, opts...)
				if len(got) != 0 || len(want) != 0 {
					if !reflect.DeepEqual(got, want) {
						t.Errorf("%s: Levels counts %v, a sale takes %v", fmt.Sprint(sv), got, want)
					}
				}
			}
		}
	}
}
