package stock

// The staff pages' recipes (docs/WEB-MENU-STOCK.md, stage 2).
//
//	GET    /api/v1/manage/menu/items/{item_id}/recipe                          manager  a cafe dish's recipe
//	PUT    /api/v1/manage/menu/items/{item_id}/recipe                          owner    set it, for every branch that follows it
//	GET    /api/v1/manage/branches/{branch_id}/menu/items/{item_id}/recipe     manager  a branch dish's recipe
//	PUT    /api/v1/manage/branches/{branch_id}/menu/items/{item_id}/recipe     manager  the branch's own recipe of it
//	DELETE /api/v1/manage/branches/{branch_id}/menu/items/{item_id}/recipe     manager  follow the cafe's recipe again
//	GET    /api/v1/manage/menu/ingredient-uses                                 manager  which cafe dishes use each ingredient
//	GET    /api/v1/manage/branches/{branch_id}/menu/ingredient-uses            manager  which of the branch's dishes do
//
// A recipe is lines for the dish, for each size (in place of the dish's,
// when it has any) and for each option (on top, and only there below zero),
// with the cafe's ingredients. A branch's copy of a cafe dish follows the
// cafe's recipe, written into the copy's recipe_lines with the branch's rows
// of the ingredients, until the branch sets its own (menu_items.own_recipe).
// Orders take stock by the copy's lines, as before.

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

// The error codes of the staff pages' recipes.
const (
	CodeMenuNotCopied apierr.Code = "menu_not_copied"
	CodeNotACafeDish  apierr.Code = "not_a_cafe_dish"
)

// ManageRecipeLine matches the ManageRecipeLine schema.
type ManageRecipeLine struct {
	IngredientID uuid.UUID `json:"ingredient_id"`
	Quantity     int64     `json:"quantity"`
}

// ManageRecipe matches the ManageRecipe schema.
type ManageRecipe struct {
	Lines   []ManageRecipeLine            `json:"lines"`
	Sizes   map[string][]ManageRecipeLine `json:"sizes"`
	Options map[string][]ManageRecipeLine `json:"options"`
	// The branch's own, not the cafe's. Always false on the cafe menu.
	Own bool `json:"own"`
}

// recipeLine is one line, at one level: the part is the size or option of
// that level's dish.
type recipeLine struct {
	size, option *uuid.UUID
	ingredient   uuid.UUID // the cafe's
	amount       int64
}

func (l recipeLine) key() string {
	k := l.ingredient.String()
	if l.size != nil {
		k += "|s" + l.size.String()
	}
	if l.option != nil {
		k += "|o" + l.option.String()
	}
	return k
}

func recipeOfLines(lines []recipeLine, own bool) ManageRecipe {
	out := ManageRecipe{Lines: []ManageRecipeLine{}, Sizes: map[string][]ManageRecipeLine{},
		Options: map[string][]ManageRecipeLine{}, Own: own}
	for _, l := range lines {
		ml := ManageRecipeLine{IngredientID: l.ingredient, Quantity: l.amount}
		switch {
		case l.size != nil:
			out.Sizes[l.size.String()] = append(out.Sizes[l.size.String()], ml)
		case l.option != nil:
			out.Options[l.option.String()] = append(out.Options[l.option.String()], ml)
		default:
			out.Lines = append(out.Lines, ml)
		}
	}
	return out
}

type recipeLineIn struct {
	IngredientID string `json:"ingredient_id"`
	Quantity     *int64 `json:"quantity"`
}

type recipeIn struct {
	Lines   []recipeLineIn            `json:"lines"`
	Sizes   map[string][]recipeLineIn `json:"sizes"`
	Options map[string][]recipeLineIn `json:"options"`
}

// readRecipe checks a ManageRecipeSet. part says which part of the dish a
// key of sizes or options names, at the level being set: its ID there.
func readRecipe(w http.ResponseWriter, r *http.Request, ingredients map[uuid.UUID]stockdb.CafeIngredientsRow,
	part func(key string, size bool) (uuid.UUID, bool)) ([]recipeLine, error) {
	var req recipeIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return nil, err
	}
	var v valid.Fields
	var out []recipeLine
	list := func(field string, lines []recipeLineIn, size, option *uuid.UUID) {
		if len(lines) > maxLines {
			v.Add(field, "too_many", "At most "+strconv.Itoa(maxLines)+" lines.")
			return
		}
		seen := map[uuid.UUID]bool{}
		for i, l := range lines {
			at := field + "." + strconv.Itoa(i)
			id, err := uuid.Parse(l.IngredientID)
			if _, ok := ingredients[id]; err != nil || !ok {
				v.Add(at+".ingredient_id", "not_found", "There is no such ingredient.")
				continue
			}
			if seen[id] {
				v.Add(at+".ingredient_id", "duplicate", "An ingredient appears once in each list.")
				continue
			}
			seen[id] = true
			switch {
			case l.Quantity == nil:
				v.Add(at+".quantity", "required", "This field is required.")
			case *l.Quantity == 0 || *l.Quantity > maxAmount || *l.Quantity < -maxAmount:
				v.Add(at+".quantity", "out_of_range", "Must be from 1 to "+strconv.Itoa(maxAmount)+".")
			case *l.Quantity < 0 && option == nil:
				v.Add(at+".quantity", "out_of_range", "Only an option's line gives some back.")
			default:
				out = append(out, recipeLine{size: size, option: option, ingredient: id, amount: *l.Quantity})
			}
		}
	}
	list("lines", req.Lines, nil, nil)
	for _, kind := range []struct {
		field string
		size  bool
		lists map[string][]recipeLineIn
	}{{"sizes", true, req.Sizes}, {"options", false, req.Options}} {
		keys := make([]string, 0, len(kind.lists))
		for k := range kind.lists {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			id, ok := part(k, kind.size)
			if !ok {
				v.Add(kind.field+"."+k, "not_found", "The dish has no such size or option.")
				continue
			}
			if kind.size {
				list(kind.field+"."+k, kind.lists[k], &id, nil)
			} else {
				list(kind.field+"."+k, kind.lists[k], nil, &id)
			}
		}
	}
	return out, v.Err()
}

// parts is a dish's sizes and options switched on: by their own ID, and by
// the cafe's part each copies.
type parts struct {
	own, cafe map[string]uuid.UUID // key: "s"+id or "o"+id
}

func partsOf(ctx context.Context, q *stockdb.Queries, item uuid.UUID) (parts, error) {
	rows, err := q.ItemParts(ctx, item)
	if err != nil {
		return parts{}, err
	}
	p := parts{own: map[string]uuid.UUID{}, cafe: map[string]uuid.UUID{}}
	for _, r := range rows {
		kind := "o"
		if r.IsSize {
			kind = "s"
		}
		p.own[kind+r.ID.String()] = r.ID
		if r.SourceID != nil {
			p.cafe[kind+r.SourceID.String()] = r.ID
		}
	}
	return p, nil
}

func kindOf(size bool) string {
	if size {
		return "s"
	}
	return "o"
}

// find is the part a key names: its own ID or, on a copy, the cafe part's.
func (p parts) find(key string, size bool) (uuid.UUID, bool) {
	if id, ok := p.own[kindOf(size)+key]; ok {
		return id, true
	}
	id, ok := p.cafe[kindOf(size)+key]
	return id, ok
}

// --- The cafe's recipes -------------------------------------------------------------------

func cafeDish(ctx context.Context, q *stockdb.Queries, r *http.Request) (uuid.UUID, error) {
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := q.CafeDish(ctx, id); db.IsNoRows(err) {
		return uuid.Nil, apierr.NotFound("There is no such dish on the cafe menu.")
	} else if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func cafeRecipe(ctx context.Context, q *stockdb.Queries, item uuid.UUID) (ManageRecipe, error) {
	rows, err := q.CafeRecipe(ctx, []uuid.UUID{item})
	if err != nil {
		return ManageRecipe{}, err
	}
	lines := make([]recipeLine, len(rows))
	for i, l := range rows {
		lines[i] = recipeLine{size: l.SizeID, option: l.OptionID, ingredient: l.IngredientID, amount: l.Amount}
	}
	return recipeOfLines(lines, false), nil
}

func (s *Stock) getCafeRecipe(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var out ManageRecipe
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		item, err := cafeDish(ctx, q, r)
		if err != nil {
			return err
		}
		out, err = cafeRecipe(ctx, q, item)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Stock) setCafeRecipe(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var out ManageRecipe
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		item, err := cafeDish(ctx, q, r)
		if err != nil {
			return err
		}
		ingredients, err := activeCafeIngredients(ctx, q)
		if err != nil {
			return err
		}
		p, err := partsOf(ctx, q, item)
		if err != nil {
			return err
		}
		lines, err := readRecipe(w, r, ingredients, func(k string, size bool) (uuid.UUID, bool) {
			id, ok := p.own[kindOf(size)+k]
			return id, ok
		})
		if err != nil {
			return err
		}
		if err := q.ClearCafeRecipe(ctx, item); err != nil {
			return err
		}
		for _, l := range lines {
			if err := q.AddCafeRecipeLine(ctx, stockdb.AddCafeRecipeLineParams{
				ItemID: item, SizeID: l.size, OptionID: l.option, IngredientID: l.ingredient, Amount: l.amount,
			}); err != nil {
				return err
			}
		}
		if err := s.audit.Record(ctx, tx, audit.Entry{
			Action: actionRecipeSet, ThingType: thingItem, ThingID: item,
			Details: audit.Details{}.Change("lines", nil, len(lines)),
		}); err != nil {
			return err
		}
		if err := s.FollowCafeRecipes(ctx, tx, nil); err != nil {
			return err
		}
		out, err = cafeRecipe(ctx, q, item)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// --- A branch's recipes -------------------------------------------------------------------

// branchDish is a dish of the branch's menu, by its ID or by the cafe dish
// its copy copies, and whether it follows the cafe's recipe. none is true
// when the branch has no copy of the cafe menu yet and the ID is a cafe
// dish's: the branch shows the cafe's.
type branchDish struct {
	stockdb.BranchDishRow
	follows bool
	none    bool
}

func findBranchDish(ctx context.Context, q *stockdb.Queries, r *http.Request) (uuid.UUID, branchDish, error) {
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return uuid.Nil, branchDish{}, err
	}
	if err := access.RequireBranch(ctx, branch); err != nil {
		return uuid.Nil, branchDish{}, err
	}
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return uuid.Nil, branchDish{}, err
	}
	copyMenu, err := q.BranchMenu(ctx, &branch)
	hasCopy := err == nil
	if err != nil && !db.IsNoRows(err) {
		return uuid.Nil, branchDish{}, err
	}
	d, err := q.BranchDish(ctx, stockdb.BranchDishParams{BranchID: &branch, ID: id})
	if db.IsNoRows(err) {
		has, err := q.BranchAnyMenu(ctx, &branch)
		if err != nil {
			return uuid.Nil, branchDish{}, err
		}
		if !hasCopy && !has {
			if _, err := q.CafeDish(ctx, id); err == nil {
				return branch, branchDish{BranchDishRow: stockdb.BranchDishRow{ID: id}, none: true}, nil
			} else if !db.IsNoRows(err) {
				return uuid.Nil, branchDish{}, err
			}
		}
		return uuid.Nil, branchDish{}, apierr.NotFound("There is no such dish on this branch's menu.")
	}
	if err != nil {
		return uuid.Nil, branchDish{}, err
	}
	follows := hasCopy && d.MenuID == copyMenu && d.SourceID != nil && !d.OwnRecipe
	return branch, branchDish{BranchDishRow: d, follows: follows}, nil
}

func branchRecipe(ctx context.Context, q *stockdb.Queries, d branchDish) (ManageRecipe, error) {
	if d.none {
		return cafeRecipe(ctx, q, d.ID)
	}
	rows, err := q.BranchRecipe(ctx, d.ID)
	if err != nil {
		return ManageRecipe{}, err
	}
	lines := make([]recipeLine, len(rows))
	for i, l := range rows {
		lines[i] = recipeLine{size: l.SizeID, option: l.OptionID, ingredient: l.CafeIngredientID, amount: l.Amount}
	}
	return recipeOfLines(lines, !d.follows), nil
}

func (s *Stock) getBranchRecipe(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var out ManageRecipe
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		_, d, err := findBranchDish(ctx, q, r)
		if err != nil {
			return err
		}
		out, err = branchRecipe(ctx, q, d)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Stock) setBranchRecipe(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var out ManageRecipe
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		branch, d, err := findBranchDish(ctx, q, r)
		if err != nil {
			return err
		}
		if d.none {
			return apierr.Conflict(CodeMenuNotCopied,
				"This branch serves the cafe menu as it is: save the dish first, which gives the branch its own copy.")
		}
		ingredients, err := activeCafeIngredients(ctx, q)
		if err != nil {
			return err
		}
		p, err := partsOf(ctx, q, d.ID)
		if err != nil {
			return err
		}
		lines, err := readRecipe(w, r, ingredients, p.find)
		if err != nil {
			return err
		}
		if err := writeBranchLines(ctx, q, branch, d.MenuID, d.ID, lines); err != nil {
			return err
		}
		if err := q.SetOwnRecipe(ctx, stockdb.SetOwnRecipeParams{ID: d.ID, Own: true}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, tx, audit.Entry{
			Action: actionRecipeSet, ThingType: thingItem, ThingID: d.ID, BranchID: branch,
			Details: audit.Details{}.Change("lines", nil, len(lines)).Change("own", d.follows, false),
		}); err != nil {
			return err
		}
		d.follows = false
		out, err = branchRecipe(ctx, q, d)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Stock) followCafeRecipe(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var out ManageRecipe
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		branch, d, err := findBranchDish(ctx, q, r)
		if err != nil {
			return err
		}
		if d.none || d.follows {
			out, err = branchRecipe(ctx, q, d)
			return err
		}
		copyMenu, err := q.BranchMenu(ctx, &branch)
		if err != nil && !db.IsNoRows(err) {
			return err
		}
		if d.SourceID == nil || d.MenuID != copyMenu {
			return apierr.Conflict(CodeNotACafeDish, "This dish is the branch's own: it has no cafe recipe to follow.")
		}
		if err := q.SetOwnRecipe(ctx, stockdb.SetOwnRecipeParams{ID: d.ID, Own: false}); err != nil {
			return err
		}
		if err := s.FollowCafeRecipes(ctx, tx, &branch); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, tx, audit.Entry{
			Action: actionRecipeSet, ThingType: thingItem, ThingID: d.ID, BranchID: branch,
			Details: audit.Details{}.Change("own", true, false),
		}); err != nil {
			return err
		}
		d.follows = true
		out, err = branchRecipe(ctx, q, d)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// writeBranchLines makes a branch item's recipe_lines the lines given, with
// the cafe's ingredients: the branch's rows of them are made when missing
// and locked, and only what differs is written.
func writeBranchLines(ctx context.Context, q *stockdb.Queries, branch, menu, item uuid.UUID, lines []recipeLine) error {
	rows := map[uuid.UUID]uuid.UUID{} // cafe ingredient -> the branch's row
	var ids []uuid.UUID
	for _, l := range lines {
		if _, ok := rows[l.ingredient]; ok {
			continue
		}
		id, err := branchRow(ctx, q, branch, l.ingredient)
		if err != nil {
			return err
		}
		rows[l.ingredient] = id
		ids = append(ids, id)
	}
	if len(ids) > 0 {
		if _, err := lock(ctx, q, ids); err != nil {
			return err
		}
	}
	have, err := q.BranchRecipe(ctx, item)
	if err != nil {
		return err
	}
	want := map[string]recipeLine{}
	for _, l := range lines {
		want[l.key()] = l
	}
	for _, h := range have {
		k := recipeLine{size: h.SizeID, option: h.OptionID, ingredient: h.CafeIngredientID}.key()
		w, ok := want[k]
		switch {
		case !ok:
			if err := q.DeleteRecipeLine(ctx, h.ID); err != nil {
				return err
			}
		case w.amount != h.Amount:
			if err := q.UpdateRecipeLine(ctx, stockdb.UpdateRecipeLineParams{ID: h.ID, Amount: w.amount}); err != nil {
				return err
			}
		}
		delete(want, k)
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		l := want[k]
		if err := q.AddRecipeLine(ctx, stockdb.AddRecipeLineParams{
			BranchID: branch, MenuID: menu, ItemID: item, SizeID: l.size, OptionID: l.option,
			IngredientID: rows[l.ingredient], Amount: l.amount,
		}); err != nil {
			return err
		}
	}
	return nil
}

// FollowCafeRecipes writes the cafe's recipes into the dishes of the
// branches' copies that follow them: every branch's, or one's. Package menus
// calls it, through package app, after each change of the cafe menu or of a
// branch's copy, since a copy's sizes and options may have changed; the
// cafe recipes call it after theirs.
func (s *Stock) FollowCafeRecipes(ctx context.Context, tx db.Tx, branch *uuid.UUID) error {
	q := stockdb.New(tx)
	copies, err := q.FollowingCopies(ctx, branch)
	if err != nil || len(copies) == 0 {
		return err
	}
	sources := make([]uuid.UUID, 0, len(copies))
	for _, c := range copies {
		sources = append(sources, *c.SourceID)
	}
	cafeLines, err := q.CafeRecipe(ctx, sources)
	if err != nil {
		return err
	}
	bySource := map[uuid.UUID][]stockdb.CafeRecipeRow{}
	for _, l := range cafeLines {
		bySource[l.ItemID] = append(bySource[l.ItemID], l)
	}
	for _, c := range copies {
		p, err := partsOf(ctx, q, c.ID)
		if err != nil {
			return err
		}
		var lines []recipeLine
		for _, l := range bySource[*c.SourceID] {
			line := recipeLine{ingredient: l.IngredientID, amount: l.Amount}
			if l.SizeID != nil {
				id, ok := p.cafe["s"+l.SizeID.String()]
				if !ok {
					continue // the branch does not serve that size
				}
				line.size = &id
			}
			if l.OptionID != nil {
				id, ok := p.cafe["o"+l.OptionID.String()]
				if !ok {
					continue
				}
				line.option = &id
			}
			lines = append(lines, line)
		}
		if err := writeBranchLines(ctx, q, *c.BranchID, c.MenuID, c.ID, lines); err != nil {
			return err
		}
	}
	return nil
}

// --- Which dishes use each ingredient -----------------------------------------------------

// ManageIngredientUse matches the ManageIngredientUse schema.
type ManageIngredientUse struct {
	IngredientID uuid.UUID        `json:"ingredient_id"`
	Items        []ManageUsedDish `json:"items"`
}

// ManageUsedDish matches the ManageUsedDish schema.
type ManageUsedDish struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	NameAm string    `json:"name_am"`
}

func usesOf[R stockdb.CafeUsesRow | stockdb.BranchUsesRow](rows []R) []ManageIngredientUse {
	out := []ManageIngredientUse{}
	for _, row := range rows {
		r := stockdb.CafeUsesRow(row)
		if n := len(out); n == 0 || out[n-1].IngredientID != r.IngredientID {
			out = append(out, ManageIngredientUse{IngredientID: r.IngredientID, Items: []ManageUsedDish{}})
		}
		u := &out[len(out)-1]
		if !slices.ContainsFunc(u.Items, func(d ManageUsedDish) bool { return d.ID == r.ID }) {
			u.Items = append(u.Items, ManageUsedDish{ID: r.ID, Name: r.Name, NameAm: r.NameAm})
		}
	}
	for i := range out {
		slices.SortStableFunc(out[i].Items, func(a, b ManageUsedDish) int {
			return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		})
	}
	return out
}

func (s *Stock) cafeUses(w http.ResponseWriter, r *http.Request) error {
	var out []ManageIngredientUse
	err := s.db.InTx(r.Context(), func(tx db.Tx) error {
		rows, err := stockdb.New(tx).CafeUses(r.Context())
		out = usesOf(rows)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Stock) branchUses(w http.ResponseWriter, r *http.Request) error {
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	var out []ManageIngredientUse
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		has, err := q.BranchAnyMenu(ctx, &branch)
		if err != nil {
			return err
		}
		if !has {
			// The branch serves the cafe menu as it is.
			rows, err := q.CafeUses(ctx)
			out = usesOf(rows)
			return err
		}
		rows, err := q.BranchUses(ctx, branch)
		out = usesOf(rows)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// CafeDishesWithRecipe says which of the cafe dishes have a recipe, for the
// cafe menu's has_recipe.
func (s *Stock) CafeDishesWithRecipe(ctx context.Context, tx db.Tx, items []uuid.UUID) (map[uuid.UUID]bool, error) {
	rows, err := stockdb.New(tx).CafeHasRecipe(ctx, items)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]bool, len(rows))
	for _, id := range rows {
		out[id] = true
	}
	return out, nil
}
