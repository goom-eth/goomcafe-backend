package stock_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock"
)

// TestWhatTheMenuPageIsTold: what the staff pages' menu shows of each dish
// at Bole, with the stock of TestWhatTheWaiterIsTold.
func TestWhatTheMenuPageIsTold(t *testing.T) {
	c := newCafe(t)
	beef, onion, injera := c.ingredient("Beef", "g"), c.ingredient("Onion", "piece"), c.ingredient("Injera", "piece")
	bedele := c.ingredient("Bedele", "bottle")
	c.must(c.asSara, "PATCH", "/ingredients/"+injera.String(), map[string]any{"warn_at": 10}, 200)
	c.must(c.asSara, "PATCH", "/ingredients/"+bedele.String(), map[string]any{"warn_at": 10}, 200)
	c.enter("delivered", "", beef, 1000, injera, 7, bedele, 50)
	c.recipe(item(c.tibs), beef, 250, onion, 1, injera, 2)
	c.recipe(size(c.large), beef, 400, injera, 3)
	c.recipe(option(c.noOnion), onion, -1)
	c.recipe(option(c.extraInjera), injera, 1)
	c.recipe(item(c.beer), bedele, 1)

	var facts []stock.Facts
	err := c.db.InSnapshot(context.Background(), func(tx db.Tx) error {
		var err error
		facts, err = c.stock.DishFacts(context.Background(), tx, c.bole, []stock.Dish{
			{Item: c.tibs, Sizes: []uuid.UUID{c.regular, c.large}},
			{Item: c.tibs},
			{Item: c.beer},
			{Item: c.piassaTibs},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Tibs: a regular one takes the onion there is none of; a large one
	// none, and 1000 g of beef make 2. Injera is low and onion out.
	tibs := facts[0]
	if !tibs.HasRecipe || !tibs.Counted || tibs.Level.Level != stock.LevelLow || *tibs.Level.Left != 2 ||
		!reflect.DeepEqual(tibs.Sizes, []stock.SizeLeft{{Size: c.regular, Left: 0}, {Size: c.large, Left: 2}}) {
		t.Errorf("tibs: %+v %v", tibs, deref(tibs.Level.Left))
	}
	var short []string
	for _, g := range tibs.Short {
		short = append(short, g.Name+map[bool]string{true: " out", false: " low"}[g.Out])
	}
	if !reflect.DeepEqual(short, []string{"Injera low", "Onion out"}) {
		t.Errorf("tibs is short of %v", short)
	}
	// Without sizes it is one plain serving, with the onion.
	if plain := facts[1]; plain.Level.Level != stock.LevelOut || *plain.Level.Left != 0 {
		t.Errorf("a plain tibs: %+v", plain)
	}
	if beer := facts[2]; !beer.HasRecipe || beer.Level.Level != stock.LevelOK || *beer.Level.Left != 50 || len(beer.Short) != 0 {
		t.Errorf("beer: %+v", beer)
	}
	// No recipe at Bole: nothing to say.
	if other := facts[3]; other.HasRecipe || other.Counted || len(other.Short) != 0 {
		t.Errorf("Piassa's tibs at Bole: %+v", other)
	}
}
