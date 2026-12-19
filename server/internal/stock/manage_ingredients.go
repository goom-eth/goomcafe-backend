package stock

// The staff pages' ingredients (docs/WEB-MENU-STOCK.md, stage 2): one list
// for the cafe, each branch keeping its own row of an ingredient with its
// stock (migration 00039).
//
//	GET   /api/v1/manage/ingredients                  manager  the cafe's ingredients
//	POST  /api/v1/manage/ingredients                  manager  add one
//	PATCH /api/v1/manage/ingredients/{ingredient_id}  manager  rename it, or change its unit, for every branch
//
// The unit is what people read and type: g or kg, ml or l, piece, bottle.
// Amounts are always whole numbers of the base unit (g for kg, ml for l), so
// that g and kg, or ml and l, may be swapped at any time; another unit only
// while no branch counted the ingredient and no recipe uses it. The cafe's own
// measures of it are in measures.go.

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

const (
	actionCafeIngredientCreated = "cafe_ingredient.created"
	actionCafeIngredientUpdated = "cafe_ingredient.updated"
	thingCafeIngredient         = "cafe_ingredient"
)

// The kinds of ingredient: the two lists of the Stock page.
var ingredientKinds = map[string]bool{"food": true, "drink": true}

// pageUnits are the units of the cafe's ingredients.
var pageUnits = map[string]bool{"g": true, "kg": true, "ml": true, "l": true, "piece": true, "bottle": true}

// baseUnit is the unit amounts are counted in: g for kg, ml for l.
func baseUnit(unit string) string {
	switch unit {
	case "kg":
		return "g"
	case "l":
		return "ml"
	}
	return unit
}

// ManageIngredient matches the ManageIngredient schema.
type ManageIngredient struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	NameAm *string   `json:"name_am"`
	Unit   string    `json:"unit"`
	Kind   string    `json:"kind"`
	// UnitName is what one of it is called, when not "piece"; null for none.
	UnitName   *string `json:"unit_name"`
	UnitNameAm *string `json:"unit_name_am"`
	Packs      []Pack  `json:"packs"`
}

func (s *Stock) registerManage(api *access.Router) {
	api.Get(access.Manager, "/manage/ingredients", s.manageIngredients)
	api.Post(access.Manager, "/manage/ingredients", s.addCafeIngredient)
	api.Patch(access.Manager, "/manage/ingredients/{ingredient_id}", s.changeCafeIngredient)
	api.Get(access.Manager, "/manage/menu/ingredient-uses", s.cafeUses)
	api.Get(access.Manager, "/manage/branches/{branch_id}/menu/ingredient-uses", s.branchUses)
	api.Get(access.Manager, "/manage/menu/items/{item_id}/recipe", s.getCafeRecipe)
	api.Put(access.Owner, "/manage/menu/items/{item_id}/recipe", s.setCafeRecipe)
	api.Get(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}/recipe", s.getBranchRecipe)
	api.Put(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}/recipe", s.setBranchRecipe)
	api.Delete(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}/recipe", s.followCafeRecipe)
	api.Get(access.Owner, "/manage/stock", s.allStock)
	api.Get(access.Manager, "/manage/branches/{branch_id}/stock", s.branchStock)
	api.Post(access.Manager, "/manage/branches/{branch_id}/stock/moves", s.addMove)
	api.Post(access.Manager, "/manage/branches/{branch_id}/stock/deliveries", s.addDelivery)
	api.Post(access.Manager, "/manage/branches/{branch_id}/stock/counts", s.addCount)
	api.Post(access.Manager, "/manage/branches/{branch_id}/stock/transfers", s.sendStock)
	api.Post(access.Manager, "/manage/branches/{branch_id}/stock/transfers/{transfer_id}/receive", s.receiveStock)
	api.Delete(access.Manager, "/manage/branches/{branch_id}/stock/transfers/{transfer_id}", s.takeBackStock)
}

func cafeIngredients(ctx context.Context, q *stockdb.Queries) ([]ManageIngredient, error) {
	rows, err := q.CafeIngredients(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ManageIngredient, len(rows))
	for i, r := range rows {
		if out[i], err = manageIngredientOf(r); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Stock) manageIngredients(w http.ResponseWriter, r *http.Request) error {
	var out []ManageIngredient
	err := s.db.InTx(r.Context(), func(tx db.Tx) error {
		var err error
		out, err = cafeIngredients(r.Context(), stockdb.New(tx))
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

type cafeIngredientWrite struct {
	Name   string  `json:"name"`
	NameAm *string `json:"name_am"`
	Unit   string  `json:"unit"`
	Kind   string  `json:"kind"`
	// The measures, all three together. A change that names no packs keeps
	// them all: a page from before 0.36.0 does not know them.
	UnitName   *string `json:"unit_name"`
	UnitNameAm *string `json:"unit_name_am"`
	Packs      []Pack  `json:"packs"`
}

// readIngredient checks a ManageIngredientCreate (kind) or a
// ManageIngredientUpdate (no kind).
func readIngredient(w http.ResponseWriter, r *http.Request, withKind bool) (cafeIngredientWrite, error) {
	var req cafeIngredientWrite
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return req, err
	}
	var v valid.Fields
	req.Name = v.Name("name", req.Name)
	req.NameAm = v.OptionalName("name_am", req.NameAm)
	switch {
	case req.Unit == "":
		v.Add("unit", "required", "This field is required.")
	case !pageUnits[req.Unit]:
		v.Add("unit", "invalid", `Must be "g", "kg", "ml", "l", "piece" or "bottle".`)
	}
	readMeasures(&v, &req)
	if withKind {
		switch {
		case req.Kind == "":
			v.Add("kind", "required", "This field is required.")
		case !ingredientKinds[req.Kind]:
			v.Add("kind", "invalid", `Must be "food" or "drink".`)
		}
	}
	return req, v.Err()
}

func nameTaken() error {
	return apierr.Conflict(CodeNameTaken, "The cafe already has an ingredient of that name.")
}

func (s *Stock) addCafeIngredient(w http.ResponseWriter, r *http.Request) error {
	req, err := readIngredient(w, r, true)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out []ManageIngredient
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		if _, err := q.CafeIngredientNamed(ctx, req.Name); err == nil {
			return nameTaken()
		} else if !db.IsNoRows(err) {
			return err
		}
		packs, err := packsJSON(req.Packs)
		if err != nil {
			return err
		}
		id, err := q.CreateCafeIngredient(ctx, stockdb.CreateCafeIngredientParams{
			Name: req.Name, NameAm: req.NameAm, Unit: req.Unit, Kind: req.Kind,
			UnitName: req.UnitName, UnitNameAm: req.UnitNameAm, Packs: packs,
		})
		if db.IsUnique(err, "cafe_ingredients_name_key") {
			return nameTaken()
		}
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, tx, audit.Entry{
			Action: actionCafeIngredientCreated, ThingType: thingCafeIngredient, ThingID: id,
			Details: audit.Details{}.Change("name", nil, req.Name).Change("name_am", nil, req.NameAm).
				Change("unit", nil, req.Unit).Change("kind", nil, req.Kind).
				Change("unit_name", nil, text(req.UnitName)).Change("packs", "", packWords(req.Packs)),
		}); err != nil {
			return err
		}
		out, err = cafeIngredients(ctx, q)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

func (s *Stock) changeCafeIngredient(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "ingredient_id")
	if err != nil {
		return err
	}
	// The ingredient is looked for before the fields are checked: an ID
	// that is not the cafe's answers not_found whatever the body.
	req, invalid := readIngredient(w, r, false)
	if invalid != nil && apierr.From(invalid).Code != apierr.CodeValidationFailed {
		return invalid
	}
	ctx := r.Context()
	var out []ManageIngredient
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		before, err := q.CafeIngredientForUpdate(ctx, id)
		if db.IsNoRows(err) || (err == nil && !before.Active) {
			return apierr.NotFound("There is no such ingredient.")
		}
		if err != nil {
			return err
		}
		if invalid != nil {
			return invalid
		}
		had, err := packsOf(before.Packs)
		if err != nil {
			return err
		}
		if req.Packs == nil {
			req.UnitName, req.UnitNameAm, req.Packs = before.UnitName, before.UnitNameAm, had
			// Measures of another base unit mean nothing.
			if baseUnit(req.Unit) != baseUnit(before.Unit) {
				req.UnitName, req.UnitNameAm, req.Packs = nil, nil, nil
			}
		}
		packs, err := packsJSON(req.Packs)
		if err != nil {
			return err
		}
		if baseUnit(req.Unit) != baseUnit(before.Unit) {
			used, err := q.CafeIngredientUsed(ctx, id)
			if err != nil {
				return err
			}
			if used != nil && *used {
				return apierr.Conflict(CodeIngredientInUse,
					"A branch counted it or a recipe uses it: its unit only changes between g and kg, or ml and l.")
			}
		}
		if other, err := q.CafeIngredientNamed(ctx, req.Name); err == nil && other.ID != id {
			return nameTaken()
		} else if err != nil && !db.IsNoRows(err) {
			return err
		}
		err = q.UpdateCafeIngredient(ctx, stockdb.UpdateCafeIngredientParams{
			ID: id, Name: req.Name, NameAm: req.NameAm, Unit: req.Unit, UnitName: req.UnitName, UnitNameAm: req.UnitNameAm, Packs: packs,
		})
		if db.IsUnique(err, "cafe_ingredients_name_key") {
			return nameTaken()
		}
		if err != nil {
			return err
		}
		// The branches' rows take the names, and the base unit when it changed.
		err = q.RenameBranchRows(ctx, stockdb.RenameBranchRowsParams{
			CafeIngredientID: id, Name: req.Name, NameAm: req.NameAm, Unit: baseUnit(req.Unit),
		})
		if db.IsUnique(err, "ingredients_branch_name_key") {
			return apierr.Conflict(CodeNameTaken, "A branch already has another ingredient of that name.")
		}
		if err != nil {
			return err
		}
		details := audit.Details{}.Change("name", before.Name, req.Name).Change("name_am", before.NameAm, req.NameAm).
			Change("unit", before.Unit, req.Unit).Change("unit_name", text(before.UnitName), text(req.UnitName)).
			Change("packs", packWords(had), packWords(req.Packs))
		if len(details) > 0 {
			if err := s.audit.Record(ctx, tx, audit.Entry{
				Action: actionCafeIngredientUpdated, ThingType: thingCafeIngredient, ThingID: id, Details: details,
			}); err != nil {
				return err
			}
		}
		out, err = cafeIngredients(ctx, q)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// cafeIngredientFor is the cafe ingredient a branch ingredient made through
// the older endpoints belongs to: the one of its name and base unit, made
// when there is none. A name the cafe has in another unit gets its unit
// after it, as migration 00039 did.
func cafeIngredientFor(ctx context.Context, q *stockdb.Queries, name string, nameAm *string, unit string) (uuid.UUID, error) {
	for _, n := range []string{name, name + " (" + unit + ")"} {
		found, err := q.CafeIngredientNamed(ctx, n)
		if err == nil {
			if baseUnit(found.Unit) == unit {
				return found.ID, nil
			}
			continue
		}
		if !db.IsNoRows(err) {
			return uuid.Nil, err
		}
		kind := "food"
		if unit == "ml" || unit == "bottle" {
			kind = "drink"
		}
		return q.CreateCafeIngredient(ctx, stockdb.CreateCafeIngredientParams{Name: n, NameAm: nameAm, Unit: unit, Kind: kind, Packs: []byte("[]")})
	}
	return uuid.Nil, apierr.Conflict(CodeNameTaken, "The cafe already has an ingredient of that name in another unit.")
}

// branchRow is a branch's row of a cafe ingredient, made (not counted yet)
// when the branch has none. The caller checked the cafe ingredient.
func branchRow(ctx context.Context, q *stockdb.Queries, branch, cafe uuid.UUID) (uuid.UUID, error) {
	id, err := q.BranchRow(ctx, stockdb.BranchRowParams{BranchID: branch, CafeIngredientID: cafe})
	if err == nil || !db.IsNoRows(err) {
		return id, err
	}
	id, err = q.MakeBranchRow(ctx, stockdb.MakeBranchRowParams{BranchID: branch, CafeIngredientID: cafe})
	if db.IsUnique(err, "ingredients_branch_name_key") {
		return uuid.Nil, apierr.Conflict(CodeNameTaken,
			"This branch already has another ingredient of that name: rename one of them first.")
	}
	return id, err
}

// activeCafeIngredients is the cafe's ingredients switched on, by ID.
func activeCafeIngredients(ctx context.Context, q *stockdb.Queries) (map[uuid.UUID]stockdb.CafeIngredientsRow, error) {
	rows, err := q.CafeIngredients(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]stockdb.CafeIngredientsRow, len(rows))
	for _, r := range rows {
		out[r.ID] = r
	}
	return out, nil
}
