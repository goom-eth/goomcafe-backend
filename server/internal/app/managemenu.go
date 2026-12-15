package app

import (
	"context"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/menus"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock"
)

// menuStock gives the staff pages' menu what the branch's stock says of
// each dish (menus.Stock): the stock owns the rule.
type menuStock struct{ s *stock.Stock }

func (m menuStock) MenuFacts(ctx context.Context, tx db.Tx, branch uuid.UUID, dishes []menus.Dish) ([]menus.DishFacts, error) {
	in := make([]stock.Dish, len(dishes))
	for i, d := range dishes {
		in[i] = stock.Dish{Item: d.Item, Sizes: d.Sizes}
	}
	facts, err := m.s.DishFacts(ctx, tx, branch, in)
	if err != nil {
		return nil, err
	}
	out := make([]menus.DishFacts, len(facts))
	for i, f := range facts {
		short := make([]menus.ManageShortIngredient, len(f.Short))
		for j, g := range f.Short {
			level := stock.LevelLow
			if g.Out {
				level = stock.LevelOut
			}
			short[j] = menus.ManageShortIngredient{IngredientID: g.ID, Name: g.Name, NameAm: g.NameAm, Level: level}
		}
		out[i] = menus.DishFacts{HasRecipe: f.HasRecipe, Short: short}
		if f.Counted {
			sizes := make([]menus.SizeLeft, len(f.Sizes))
			for j, s := range f.Sizes {
				sizes[j] = menus.SizeLeft{ID: s.Size, Left: s.Left}
			}
			out[i].Stock = &menus.ManageItemStock{Level: f.Level.Level, Left: f.Level.Left, Sizes: sizes}
		}
	}
	return out, nil
}

func (m menuStock) CafeRecipes(ctx context.Context, tx db.Tx, items []uuid.UUID) (map[uuid.UUID]bool, error) {
	return m.s.CafeDishesWithRecipe(ctx, tx, items)
}

func (m menuStock) FollowRecipes(ctx context.Context, tx db.Tx, branch *uuid.UUID) error {
	return m.s.FollowCafeRecipes(ctx, tx, branch)
}

// newBranch gives a branch just added its copy of the cafe menu, and the
// cafe's recipes on it, so that its waiters and guests have a menu at once.
func (a *App) newBranch(ctx context.Context, tx db.Tx, branch uuid.UUID) error {
	if err := menus.GiveCopy(ctx, tx, a.audit, branch); err != nil {
		return err
	}
	return a.stock.FollowCafeRecipes(ctx, tx, &branch)
}
