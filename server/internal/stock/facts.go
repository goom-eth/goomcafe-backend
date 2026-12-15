package stock

import (
	"context"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock/stockdb"
)

// What the stock says of each dish on the staff pages' menu: whether it has a
// recipe, how many the stock still makes, and which of its ingredients are
// low or out. Like Levels, it only warns.

// Dish is one dish, with its sizes switched on.
type Dish struct {
	Item  uuid.UUID
	Sizes []uuid.UUID
}

// SizeLeft is how many of one size the stock still makes.
type SizeLeft struct {
	Size uuid.UUID
	Left int64
}

// Short is an ingredient a dish takes that is low or out, as the staff pages
// say it (pageLevel). ID is the cafe ingredient's.
type Short struct {
	ID     uuid.UUID
	Name   string
	NameAm *string
	Out    bool
}

// Facts is what the stock says of a dish. Counted is false when its recipe
// takes nothing the stock counts; Level and Sizes are then empty.
type Facts struct {
	HasRecipe bool
	Counted   bool
	Level     Level
	Sizes     []SizeLeft
	Short     []Short
}

// DishFacts says what the branch's stock says of each dish, in order, in the
// caller's transaction. A dish with sizes is each size as Levels says it: it
// makes as many as its best size, is out when every size is, and is low when
// one size is low or out. A dish without is one plain serving.
func (s *Stock) DishFacts(ctx context.Context, tx db.Tx, branch uuid.UUID, dishes []Dish) ([]Facts, error) {
	out := make([]Facts, len(dishes))
	if len(dishes) == 0 {
		return out, nil
	}
	q := stockdb.New(tx)
	items := make([]uuid.UUID, 0, len(dishes))
	for _, d := range dishes {
		items = append(items, d.Item)
	}
	lines, err := q.RecipeLinesOf(ctx, stockdb.RecipeLinesOfParams{BranchID: branch, ItemIds: items})
	if err != nil {
		return nil, err
	}
	counted, err := q.CountedIngredients(ctx, branch)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now()
	rows, err := q.ShortRows(ctx, stockdb.ShortRowsParams{BranchID: branch, UseFrom: now.AddDate(0, 0, -useDays), UseTo: now})
	if err != nil {
		return nil, err
	}
	var low []stockdb.ShortRowsRow
	for _, g := range rows {
		if l := pageLevel(g.Stock, true, g.Use7, g.WarnAt); *l != "ok" {
			low = append(low, g)
		}
	}
	byItem := map[uuid.UUID][]stockdb.RecipeLinesOfRow{}
	for _, l := range lines {
		byItem[l.ItemID] = append(byItem[l.ItemID], l)
	}
	ingredients := make(map[uuid.UUID]stockdb.CountedIngredientsRow, len(counted))
	for _, g := range counted {
		ingredients[g.ID] = g
	}
	for i, d := range dishes {
		out[i] = factsOf(d, byItem[d.Item], ingredients, low)
	}
	return out, nil
}

func factsOf(d Dish, lines []stockdb.RecipeLinesOfRow, ingredients map[uuid.UUID]stockdb.CountedIngredientsRow, low []stockdb.ShortRowsRow) Facts {
	f := Facts{HasRecipe: len(lines) > 0, Sizes: []SizeLeft{}, Short: []Short{}}
	used := map[uuid.UUID]bool{}
	for _, l := range lines {
		if l.Amount > 0 {
			used[l.IngredientID] = true
		}
	}
	for _, g := range low {
		if used[g.ID] {
			f.Short = append(f.Short, Short{ID: g.CafeIngredientID, Name: g.Name, NameAm: g.NameAm, Out: g.Stock <= 0})
		}
	}
	if len(d.Sizes) == 0 {
		f.Level = levelOf(takes(lines, Serving{Item: d.Item}), ingredients)
		f.Counted = f.Level.Left != nil
		return f
	}
	var best *int64
	allOut, anyLow := true, false
	for _, size := range d.Sizes {
		lv := levelOf(takes(lines, Serving{Item: d.Item, Size: &size}), ingredients)
		if lv.Left == nil {
			allOut = false
			continue
		}
		f.Counted = true
		f.Sizes = append(f.Sizes, SizeLeft{Size: size, Left: *lv.Left})
		if best == nil || *lv.Left > *best {
			best = lv.Left
		}
		if lv.Level != LevelOut {
			allOut = false
		}
		if lv.Level != LevelOK {
			anyLow = true
		}
	}
	switch {
	case !f.Counted:
		f.Level = Level{Level: LevelOK}
	case allOut:
		f.Level = Level{Level: LevelOut, Left: best}
	case anyLow:
		f.Level = Level{Level: LevelLow, Left: best}
	default:
		f.Level = Level{Level: LevelOK, Left: best}
	}
	return f
}
