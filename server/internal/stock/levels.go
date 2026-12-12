package stock

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock/stockdb"
)

// What the stock says of a serving (GOO-93): the waiter app shows it beside
// each item of the menu and each line of a table, and lists what is low or
// out, so that the waiter does not promise a dish the kitchen cannot make.
// It only warns.

// The levels of the contract's WaiterStockLevel.
const (
	LevelOK  = "ok"
	LevelLow = "low"
	LevelOut = "out"
)

// Serving is one item, as the stock is asked about it: at a size (nil for
// none), with options.
type Serving struct {
	Item    uuid.UUID
	Size    *uuid.UUID
	Options []uuid.UUID
}

// Level is what the stock says of a serving. Left is how many more
// servings the stock allows, the fewest any of its ingredients allows,
// never below 0; nil when its recipe takes nothing the stock counts. The
// level is LevelOut when Left is 0, LevelLow when one of its ingredients is
// at its warning level or below, and LevelOK otherwise.
type Level struct {
	Level string
	Left  *int64
}

// Levels says what the branch's stock says of each serving, in order, in
// the caller's transaction. A serving takes what a sale would (point 22,
// as Uses says it): a size's lines, when it has any, in place of the
// item's; each option's added; an ingredient that comes to zero or less is
// not taken. An ingredient switched off is not counted.
func (s *Stock) Levels(ctx context.Context, tx db.Tx, branch uuid.UUID, servings []Serving) ([]Level, error) {
	out := make([]Level, len(servings))
	if len(servings) == 0 {
		return out, nil
	}
	q := stockdb.New(tx)
	items := make([]uuid.UUID, 0, len(servings))
	for _, sv := range servings {
		items = append(items, sv.Item)
	}
	lines, err := q.RecipeLinesOf(ctx, stockdb.RecipeLinesOfParams{BranchID: branch, ItemIds: items})
	if err != nil {
		return nil, err
	}
	counted, err := q.CountedIngredients(ctx, branch)
	if err != nil {
		return nil, err
	}
	byItem := map[uuid.UUID][]stockdb.RecipeLinesOfRow{}
	for _, l := range lines {
		byItem[l.ItemID] = append(byItem[l.ItemID], l)
	}
	ingredients := make(map[uuid.UUID]stockdb.CountedIngredientsRow, len(counted))
	for _, g := range counted {
		ingredients[g.ID] = g
	}
	for i, sv := range servings {
		out[i] = levelOf(takes(byItem[sv.Item], sv), ingredients)
	}
	return out, nil
}

// takes is what one serving takes of each ingredient, from its item's
// recipe lines: point 22, as OneItemUses says it in SQL.
func takes(lines []stockdb.RecipeLinesOfRow, sv Serving) map[uuid.UUID]int64 {
	sized := false
	if sv.Size != nil {
		for _, l := range lines {
			if l.SizeID != nil && *l.SizeID == *sv.Size {
				sized = true
				break
			}
		}
	}
	sum := map[uuid.UUID]int64{}
	for _, l := range lines {
		switch {
		case l.SizeID != nil:
			if sv.Size != nil && *l.SizeID == *sv.Size {
				sum[l.IngredientID] += l.Amount
			}
		case l.OptionID != nil:
			if slices.Contains(sv.Options, *l.OptionID) {
				sum[l.IngredientID] += l.Amount
			}
		case !sized:
			sum[l.IngredientID] += l.Amount
		}
	}
	for id, amount := range sum {
		if amount <= 0 {
			delete(sum, id)
		}
	}
	return sum
}

func levelOf(takes map[uuid.UUID]int64, ingredients map[uuid.UUID]stockdb.CountedIngredientsRow) Level {
	var left *int64
	low := false
	for id, amount := range takes {
		g, ok := ingredients[id]
		if !ok {
			continue
		}
		n := int64(0)
		if g.Stock > 0 {
			n = g.Stock / amount
		}
		if left == nil || n < *left {
			left = &n
		}
		if g.Stock <= g.WarnAt {
			low = true
		}
	}
	switch {
	case left != nil && *left == 0:
		return Level{Level: LevelOut, Left: left}
	case low:
		return Level{Level: LevelLow, Left: left}
	}
	return Level{Level: LevelOK, Left: left}
}
