package stock

import (
	"context"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

// This file is the recipes: what an item, its sizes and its options use.

// RecipeLine matches the RecipeLine schema in contract/openapi.yaml.
type RecipeLine struct {
	IngredientID uuid.UUID `json:"ingredient_id"`
	Name         string    `json:"name"`
	Unit         string    `json:"unit"`
	Amount       int64     `json:"amount"`
}

// RecipeSize matches the RecipeSize schema in the contract.
type RecipeSize struct {
	SizeID uuid.UUID    `json:"size_id"`
	Name   string       `json:"name"`
	Lines  []RecipeLine `json:"lines"`
}

// RecipeOption matches the RecipeOption schema in the contract.
type RecipeOption struct {
	OptionID uuid.UUID    `json:"option_id"`
	Name     string       `json:"name"`
	Lines    []RecipeLine `json:"lines"`
}

// Recipe matches the Recipe schema in the contract: every size and option
// of the item, switched off or not, in the menu's order.
type Recipe struct {
	ItemID  uuid.UUID      `json:"item_id"`
	Lines   []RecipeLine   `json:"lines"`
	Sizes   []RecipeSize   `json:"sizes"`
	Options []RecipeOption `json:"options"`
}

// recipeOf reads an item's whole recipe.
func recipeOf(ctx context.Context, q *stockdb.Queries, item uuid.UUID) (Recipe, error) {
	sizes, err := q.ItemSizes(ctx, item)
	if err != nil {
		return Recipe{}, err
	}
	options, err := q.ItemOptions(ctx, item)
	if err != nil {
		return Recipe{}, err
	}
	lines, err := q.ItemLines(ctx, item)
	if err != nil {
		return Recipe{}, err
	}
	bySize := map[uuid.UUID][]RecipeLine{}
	byOption := map[uuid.UUID][]RecipeLine{}
	out := Recipe{ItemID: item, Lines: []RecipeLine{}, Sizes: make([]RecipeSize, 0, len(sizes)), Options: make([]RecipeOption, 0, len(options))}
	for _, l := range lines {
		line := RecipeLine{IngredientID: l.IngredientID, Name: l.Name, Unit: l.Unit, Amount: l.Amount}
		switch {
		case l.SizeID != nil:
			bySize[*l.SizeID] = append(bySize[*l.SizeID], line)
		case l.OptionID != nil:
			byOption[*l.OptionID] = append(byOption[*l.OptionID], line)
		default:
			out.Lines = append(out.Lines, line)
		}
	}
	for _, sz := range sizes {
		out.Sizes = append(out.Sizes, RecipeSize{SizeID: sz.ID, Name: sz.Name, Lines: orEmpty(bySize[sz.ID])})
	}
	for _, o := range options {
		out.Options = append(out.Options, RecipeOption{OptionID: o.ID, Name: o.Name, Lines: orEmpty(byOption[o.ID])})
	}
	return out, nil
}

func orEmpty(lines []RecipeLine) []RecipeLine {
	if lines == nil {
		return []RecipeLine{}
	}
	return lines
}

// reach answers not_found for an item of another branch's menu. A shared
// menu (no branch) is every manager's.
func reach(ctx context.Context, branch *uuid.UUID) error {
	if branch == nil {
		return nil
	}
	return access.RequireBranch(ctx, *branch)
}

// getRecipe reads an item's recipe. A shared menu's item has none, and
// answers with empty lists.
func (s *Stock) getRecipe(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	item, err := s.q.GetItem(ctx, id)
	if db.IsNoRows(err) {
		return apierr.NotFound("There is no such item.")
	}
	if err != nil {
		return err
	}
	if err := reach(ctx, item.BranchID); err != nil {
		return err
	}
	recipe, err := recipeOf(ctx, s.q, item.ID)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, recipe)
}

// list is one list of an item's recipe, locked: the item's own, a size's or
// an option's.
type list struct {
	thing  string // the audit entry's thing type
	id     uuid.UUID
	item   uuid.UUID
	menu   uuid.UUID
	branch *uuid.UUID
	size   *uuid.UUID
	option *uuid.UUID
}

func (s *Stock) setItemRecipe(w http.ResponseWriter, r *http.Request) error {
	return s.setRecipe(w, r, "item_id", false, func(ctx context.Context, q *stockdb.Queries, id uuid.UUID) (list, error) {
		got, err := q.LockItem(ctx, id)
		if db.IsNoRows(err) {
			return list{}, apierr.NotFound("There is no such item.")
		}
		return list{thing: thingItem, id: got.ID, item: got.ID, menu: got.MenuID, branch: got.BranchID}, err
	})
}

func (s *Stock) setSizeRecipe(w http.ResponseWriter, r *http.Request) error {
	return s.setRecipe(w, r, "size_id", false, func(ctx context.Context, q *stockdb.Queries, id uuid.UUID) (list, error) {
		got, err := q.LockSize(ctx, id)
		if db.IsNoRows(err) {
			return list{}, apierr.NotFound("There is no such size.")
		}
		return list{thing: thingSize, id: got.ID, item: got.ItemID, menu: got.MenuID, branch: got.BranchID, size: &got.ID}, err
	})
}

func (s *Stock) setOptionRecipe(w http.ResponseWriter, r *http.Request) error {
	return s.setRecipe(w, r, "option_id", true, func(ctx context.Context, q *stockdb.Queries, id uuid.UUID) (list, error) {
		got, err := q.LockOption(ctx, id)
		if db.IsNoRows(err) {
			return list{}, apierr.NotFound("There is no such option.")
		}
		return list{thing: thingOption, id: got.ID, item: got.ItemID, menu: got.MenuID, branch: got.BranchID, option: &got.ID}, err
	})
}

type recipeSet struct {
	Lines *[]lineSet `json:"lines"`
}

type lineSet struct {
	IngredientID string `json:"ingredient_id"`
	Amount       *int64 `json:"amount"`
}

// setRecipe replaces one list of an item's recipe and answers with the
// item's whole recipe. giveBack is true for an option, whose amounts may be
// negative. lock finds the list's owner and locks it, so that two changes
// of one list wait for each other.
//
// What was sold before keeps what it took: the movements (GOO-48) hold the
// amounts, not the lines.
func (s *Stock) setRecipe(w http.ResponseWriter, r *http.Request, param string, giveBack bool,
	lock func(context.Context, *stockdb.Queries, uuid.UUID) (list, error)) error {
	id, err := access.PathID(r, param)
	if err != nil {
		return err
	}
	var req recipeSet
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	ingredients, amounts, err := linesOf(req, giveBack)
	if err != nil {
		return err
	}

	ctx := r.Context()
	var recipe Recipe
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		l, err := lock(ctx, q, id)
		if err != nil {
			return err
		}
		if err := reach(ctx, l.branch); err != nil {
			return err
		}
		if l.branch == nil {
			return apierr.Conflict("", "A shared menu's items have no recipe: set it on a branch's own copy.")
		}
		if err := usable(ctx, q, *l.branch, ingredients); err != nil {
			return err
		}

		before, err := recipeOf(ctx, q, l.item)
		if err != nil {
			return err
		}
		if err := q.ClearLines(ctx, stockdb.ClearLinesParams{ItemID: l.item, SizeID: l.size, OptionID: l.option}); err != nil {
			return err
		}
		if len(ingredients) > 0 {
			err := q.AddLines(ctx, stockdb.AddLinesParams{
				BranchID: *l.branch, MenuID: l.menu, ItemID: l.item, SizeID: l.size, OptionID: l.option,
				IngredientIds: ingredients, Amounts: amounts,
			})
			if err != nil {
				return err
			}
		}
		if recipe, err = recipeOf(ctx, q, l.item); err != nil {
			return err
		}
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionRecipeSet,
			ThingType: l.thing,
			ThingID:   l.id,
			BranchID:  *l.branch,
			Details:   audit.Details{}.Change("lines", before.linesOf(l), recipe.linesOf(l)),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, recipe)
}

// linesOf checks a RecipeSet and returns its ingredients and amounts, in
// its order.
func linesOf(req recipeSet, giveBack bool) ([]uuid.UUID, []int64, error) {
	var v valid.Fields
	if req.Lines == nil {
		v.Add("lines", "required", "This field is required.")
		return nil, nil, v.Err()
	}
	lines := *req.Lines
	if len(lines) > maxLines {
		v.Add("lines", "too_long", "At most "+strconv.Itoa(maxLines)+" lines.")
		return nil, nil, v.Err()
	}
	ingredients := make([]uuid.UUID, 0, len(lines))
	amounts := make([]int64, 0, len(lines))
	seen := map[uuid.UUID]bool{}
	for i, l := range lines {
		at := "lines." + strconv.Itoa(i) + "."
		g := v.ID(at+"ingredient_id", l.IngredientID, "an ingredient")
		if g != uuid.Nil {
			if seen[g] {
				v.Add(at+"ingredient_id", "duplicate", "This ingredient is already in the list.")
			}
			seen[g] = true
		}
		switch {
		case l.Amount == nil:
			v.Add(at+"amount", "required", "This field is required.")
		case giveBack && *l.Amount == 0:
			v.Add(at+"amount", "out_of_range", "Never 0: from -1000000 to 1000000, negative to give the ingredient back.")
		case giveBack:
			v.Range(at+"amount", *l.Amount, -maxAmount, maxAmount)
		default:
			v.Range(at+"amount", *l.Amount, 1, maxAmount)
		}
		ingredients = append(ingredients, g)
		if l.Amount != nil {
			amounts = append(amounts, *l.Amount)
		}
	}
	if err := v.Err(); err != nil {
		return nil, nil, err
	}
	return ingredients, amounts, nil
}

// usable answers validation_failed unless every ingredient is one of the
// branch's and switched on. They stay locked until the transaction ends, so
// that none is switched off meanwhile.
func usable(ctx context.Context, q *stockdb.Queries, branch uuid.UUID, ingredients []uuid.UUID) error {
	if len(ingredients) == 0 {
		return nil
	}
	rows, err := q.ShareIngredients(ctx, stockdb.ShareIngredientsParams{Ids: ingredients, BranchID: branch})
	if err != nil {
		return err
	}
	on := map[uuid.UUID]bool{}
	for _, g := range rows {
		on[g.ID] = g.Active
	}
	var v valid.Fields
	for i, g := range ingredients {
		if !on[g] {
			v.Add("lines."+strconv.Itoa(i)+".ingredient_id", "not_found",
				"There is no such ingredient in this branch, or it is switched off.")
		}
	}
	return v.Err()
}

// linesOf is the list of the recipe that l names.
func (rc Recipe) linesOf(l list) []RecipeLine {
	switch {
	case l.size != nil:
		for _, sz := range rc.Sizes {
			if sz.SizeID == *l.size {
				return sz.Lines
			}
		}
	case l.option != nil:
		for _, o := range rc.Options {
			if o.OptionID == *l.option {
				return o.Lines
			}
		}
	default:
		return rc.Lines
	}
	return []RecipeLine{}
}

// --- What an item sold uses ------------------------------------------------------

// Use is how much of an ingredient something uses, in the ingredient's unit.
type Use struct {
	IngredientID uuid.UUID
	Amount       int64
}

// Uses says what one item sold uses, with its size (nil for none) and its
// options, in the caller's transaction, by the recipe as it is now: a
// size's lines, when it has any, in place of the item's; each option's
// added. Each ingredient comes once, and one that comes to zero or less is
// left out. An item with no recipe uses nothing.
func (s *Stock) Uses(ctx context.Context, tx db.Tx, item uuid.UUID, size *uuid.UUID, options []uuid.UUID) ([]Use, error) {
	rows, err := stockdb.New(tx).OneItemUses(ctx, stockdb.OneItemUsesParams{ItemID: item, SizeID: size, OptionIds: options})
	if err != nil {
		return nil, err
	}
	out := make([]Use, 0, len(rows))
	for _, u := range rows {
		out = append(out, Use{IngredientID: u.IngredientID, Amount: u.Amount})
	}
	return out, nil
}
