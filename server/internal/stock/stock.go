// Package stock is each branch's ingredients, what the items of its menu
// use of them (the recipes, GOO-47), and the movements of their stock
// (GOO-48): the orders' sales, and what a manager enters, with the warnings
// of what runs low (GOO-53).
//
//	GET   /api/v1/branches/{branch_id}/ingredients         manager  the branch's ingredients and their stock
//	POST  /api/v1/branches/{branch_id}/ingredients         manager  add an ingredient
//	PATCH /api/v1/ingredients/{ingredient_id}              manager  change an ingredient, or switch it off
//	GET   /api/v1/ingredients/{ingredient_id}/movements    manager  how its stock came to be, in pages
//	POST  /api/v1/branches/{branch_id}/stock-entries       manager  enter a delivery, a real count, or waste
//	GET   /api/v1/branches/{branch_id}/stock-warnings      staff    what is low, and the dishes it is in
//	GET   /api/v1/menu-items/{item_id}/recipe              manager  what an item uses, with its sizes and options
//	PUT   /api/v1/menu-items/{item_id}/recipe              manager  set what an item uses
//	PUT   /api/v1/item-sizes/{size_id}/recipe              manager  set what a size uses, in place of the item's
//	PUT   /api/v1/item-options/{option_id}/recipe          manager  set what an option adds, or gives back
//
// An ingredient is counted in one unit (g, ml, piece or bottle), which
// never changes, and amounts are whole numbers of it. A bottle sold as it
// is, a beer, is an item whose recipe is one bottle of one ingredient.
//
// How an item, its size and its options combine is point 22 of the backend
// plan, as the contract proposes: a size's lines, when it has any, replace
// the item's; an option's are added, and may be negative ("no onion" gives
// the onion back). For one item sold the amounts are added up per
// ingredient, and one that comes to zero or less is not used. Uses says
// what one item sold uses.
//
// Live service asks for the movements of an order's lines (Sell, PutBack):
// confirming a line takes what it uses off the stock, times its quantity;
// cancelling some or all of it puts back that part of what it took, whatever
// the recipe says by then. Stock never blocks a sale: it may go below zero.
//
// A recipe is set on a branch's own menu, with that branch's ingredients. A
// shared menu's items have none: each branch sets its own on its copy.
//
// What holds whatever the order of the requests is in migration 00028. A
// manager reaches the ingredients and recipes of the manager's own branch
// only; another branch's answer not_found. Every change writes an audit
// entry in its own transaction.
package stock

import (
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

// The error codes of this package, as the API contract lists them.
const (
	CodeNameTaken       apierr.Code = "name_taken"
	CodeIngredientInUse apierr.Code = "ingredient_in_use"
)

// The audit actions of this package, as the contract lists them.
const (
	actionIngredientCreated = "ingredient.created"
	actionIngredientUpdated = "ingredient.updated"
	actionRecipeSet         = "recipe.set"
	thingIngredient         = "ingredient"
	thingItem               = "menu_item"
	thingSize               = "item_size"
	thingOption             = "item_option"
)

// The limits of the contract: IngredientCreate's warn_at, RecipeSet's lines
// and RecipeLineSet's amount.
const (
	maxWarnAt = 100_000_000
	maxLines  = 50
	maxAmount = 1_000_000
)

// units are the units an ingredient may be counted in (StockUnit).
var units = map[string]bool{"g": true, "ml": true, "piece": true, "bottle": true}

// Stock is the feature. One serves the whole server.
type Stock struct {
	db     *db.DB
	q      *stockdb.Queries
	audit  *audit.Log
	events *events.Log
	clock  clock.Clock
}

// New makes the feature. c may be nil for the system clock.
func New(database *db.DB, log *audit.Log, ev *events.Log, c clock.Clock) *Stock {
	if c == nil {
		c = clock.System()
	}
	return &Stock{db: database, q: stockdb.New(database), audit: log, events: ev, clock: c}
}

// Register adds the routes of ingredients and recipes.
func (s *Stock) Register(api *access.Router) {
	api.Get(access.Manager, "/branches/{branch_id}/ingredients", s.listIngredients)
	api.Post(access.Manager, "/branches/{branch_id}/ingredients", s.createIngredient)
	api.Patch(access.Manager, "/ingredients/{ingredient_id}", s.updateIngredient)
	api.Get(access.Manager, "/ingredients/{ingredient_id}/movements", s.listMovements)
	api.Post(access.Manager, "/branches/{branch_id}/stock-entries", s.enterStock)
	api.Get(access.Staff, "/branches/{branch_id}/stock-warnings", s.stockWarnings)
	api.Get(access.Manager, "/menu-items/{item_id}/recipe", s.getRecipe)
	api.Put(access.Manager, "/menu-items/{item_id}/recipe", s.setItemRecipe)
	api.Put(access.Manager, "/item-sizes/{size_id}/recipe", s.setSizeRecipe)
	api.Put(access.Manager, "/item-options/{option_id}/recipe", s.setOptionRecipe)
	s.registerManage(api)
}

// branchFromPath reads the branch of the address, and answers not_found for
// a branch the caller does not work in, or that does not exist.
func (s *Stock) branchFromPath(r *http.Request) (uuid.UUID, error) {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return uuid.Nil, err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, id); err != nil {
		return uuid.Nil, err
	}
	// A manager's own branch exists; the owner may have typed any ID.
	exists, err := s.q.BranchExists(ctx, id)
	if err != nil {
		return uuid.Nil, err
	}
	if !exists {
		return uuid.Nil, apierr.NotFound("There is no such branch.")
	}
	return id, nil
}

// --- Ingredients -----------------------------------------------------------------

// Ingredient matches the Ingredient schema in contract/openapi.yaml.
type Ingredient struct {
	ID       uuid.UUID `json:"id"`
	BranchID uuid.UUID `json:"branch_id"`
	Name     string    `json:"name"`
	NameAm   *string   `json:"name_am"`
	Unit     string    `json:"unit"`
	WarnAt   int64     `json:"warn_at"`
	Stock    int64     `json:"stock"`
	Low      bool      `json:"low"`
	Active   bool      `json:"active"`
}

// IngredientList matches the IngredientList schema in the contract.
type IngredientList struct {
	Ingredients []Ingredient `json:"ingredients"`
}

// ingredientRow is the shape every ingredient query answers with.
type ingredientRow = stockdb.ListIngredientsRow

// ingredientOf is an ingredient with its stock: the sum of its movements,
// which the database keeps (migration 00029).
func ingredientOf(r ingredientRow) Ingredient {
	return Ingredient{
		ID: r.ID, BranchID: r.BranchID, Name: r.Name, NameAm: r.NameAm, Unit: r.Unit,
		WarnAt: r.WarnAt, Stock: r.Stock, Low: r.Stock <= r.WarnAt, Active: r.Active,
	}
}

func (s *Stock) listIngredients(w http.ResponseWriter, r *http.Request) error {
	branch, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	rows, err := s.q.ListIngredients(r.Context(), branch)
	if err != nil {
		return err
	}
	list := IngredientList{Ingredients: make([]Ingredient, 0, len(rows))}
	for _, g := range rows {
		list.Ingredients = append(list.Ingredients, ingredientOf(g))
	}
	return httpx.JSON(w, http.StatusOK, list)
}

type ingredientCreate struct {
	Name   string  `json:"name"`
	NameAm *string `json:"name_am"`
	Unit   string  `json:"unit"`
	WarnAt *int64  `json:"warn_at"`
}

// createIngredient adds an ingredient, switched on, with a stock of 0.
func (s *Stock) createIngredient(w http.ResponseWriter, r *http.Request) error {
	branch, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	var req ingredientCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	nameAm := v.OptionalName("name_am", req.NameAm)
	switch {
	case req.Unit == "":
		v.Add("unit", "required", "This field is required.")
	case !units[req.Unit]:
		v.Add("unit", "invalid", `Must be "g", "ml", "piece" or "bottle".`)
	}
	var warnAt int64
	if req.WarnAt != nil {
		warnAt = *req.WarnAt
		v.Range("warn_at", warnAt, 0, maxWarnAt)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var g ingredientRow
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		cafe, err := cafeIngredientFor(ctx, stockdb.New(tx), name, nameAm, req.Unit)
		if err != nil {
			return err
		}
		created, err := stockdb.New(tx).CreateIngredient(ctx, stockdb.CreateIngredientParams{
			BranchID: branch, Name: name, NameAm: nameAm, Unit: req.Unit, WarnAt: warnAt, CafeIngredientID: cafe,
		})
		if err != nil {
			return ingredientWriteError(err)
		}
		g = ingredientRow(created)
		details := audit.Details{}.
			Change("name", nil, g.Name).
			Change("unit", nil, g.Unit).
			Change("warn_at", nil, g.WarnAt)
		if g.NameAm != nil {
			details.Change("name_am", nil, *g.NameAm)
		}
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionIngredientCreated,
			ThingType: thingIngredient,
			ThingID:   g.ID,
			BranchID:  g.BranchID,
			Details:   details,
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, ingredientOf(g))
}

type ingredientUpdate struct {
	Name   httpx.Optional[string] `json:"name"`
	NameAm httpx.Nullable[string] `json:"name_am"`
	WarnAt httpx.Optional[int64]  `json:"warn_at"`
	Active httpx.Optional[bool]   `json:"active"`
}

// updateIngredient changes an ingredient, or switches it off or on. Its unit
// never changes. One that a recipe uses stays switched on: a recipe line
// always names an ingredient that is.
func (s *Stock) updateIngredient(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "ingredient_id")
	if err != nil {
		return err
	}
	var req ingredientUpdate
	if err := httpx.DecodePatch(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if req.Name.Set {
		req.Name.Value = v.Name("name", req.Name.Value)
	}
	var nameAm *string
	if req.NameAm.Set {
		nameAm = v.OptionalName("name_am", req.NameAm.Ptr())
	}
	if req.WarnAt.Set {
		v.Range("warn_at", req.WarnAt.Value, 0, maxWarnAt)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var g ingredientRow
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		// Locked: a recipe that would start using it waits (ShareIngredients).
		got, err := q.GetIngredientForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such ingredient.")
		}
		if err != nil {
			return err
		}
		old := ingredientRow(got)
		if err := access.RequireBranch(ctx, old.BranchID); err != nil {
			return err
		}

		p := stockdb.UpdateIngredientParams{ID: old.ID, Name: old.Name, NameAm: old.NameAm, WarnAt: old.WarnAt, Active: old.Active}
		if req.Name.Set {
			p.Name = req.Name.Value
		}
		if req.NameAm.Set {
			p.NameAm = nameAm
		}
		if req.WarnAt.Set {
			p.WarnAt = req.WarnAt.Value
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		if old.Active && !p.Active {
			used, err := q.IngredientInUse(ctx, old.ID)
			if err != nil {
				return err
			}
			if used {
				return apierr.Conflict(CodeIngredientInUse, "A recipe still uses this ingredient. Take it out of the recipes first.")
			}
		}

		updated, err := q.UpdateIngredient(ctx, p)
		if err != nil {
			return ingredientWriteError(err)
		}
		g = ingredientRow(updated)
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionIngredientUpdated,
			ThingType: thingIngredient,
			ThingID:   g.ID,
			BranchID:  g.BranchID,
			Details: audit.Details{}.
				Change("name", old.Name, g.Name).
				Change("name_am", old.NameAm, g.NameAm).
				Change("warn_at", old.WarnAt, g.WarnAt).
				Change("active", old.Active, g.Active),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, ingredientOf(g))
}

// ingredientWriteError says "name_taken" for the one refusal a client can
// cause.
func ingredientWriteError(err error) error {
	if db.IsUnique(err, "ingredients_branch_name_key") {
		return apierr.Conflict(CodeNameTaken, "An ingredient of this branch that is switched on has this name.")
	}
	return err
}
