// Package menus is what a branch sells: shared menus that can be given to
// branches, each branch's own copy, their categories and items, and each
// item's sizes, options and photo.
//
//	GET     /api/v1/menus                          manager  the menus the caller may work on
//	POST    /api/v1/menus                          manager  a new, empty menu: shared, or a branch's
//	GET     /api/v1/menus/{menu_id}                manager  a menu, with everything on it
//	PATCH   /api/v1/menus/{menu_id}                manager  rename a menu, or switch it off
//	POST    /api/v1/menus/{menu_id}/give           manager  give a shared menu to branches
//	GET     /api/v1/branches/{branch_id}/menu      staff    the menu a branch serves from
//	POST    /api/v1/menus/{menu_id}/categories     manager  add a category
//	PATCH   /api/v1/menu-categories/{category_id}  manager  change a category, or switch it off
//	POST    /api/v1/menus/{menu_id}/items          manager  add an item
//	PATCH   /api/v1/menu-items/{item_id}           manager  change an item, mark it sold out, or switch it off
//	PUT     /api/v1/menu-items/{item_id}/photo     manager  set an item's photo (the body is the picture)
//	DELETE  /api/v1/menu-items/{item_id}/photo     manager  remove an item's photo
//	POST    /api/v1/menu-items/{item_id}/sizes     manager  add a size, with its own price
//	PATCH   /api/v1/item-sizes/{size_id}           manager  change a size, or switch it off
//	POST    /api/v1/menu-items/{item_id}/options   manager  add an option, with its extra price
//	PATCH   /api/v1/item-options/{option_id}       manager  change an option, or switch it off
//
// A shared menu belongs to no branch, and nobody is served from it. Given to
// a branch, it becomes the branch's own copy, which the branch edits freely:
// the copy shares no row with the shared menu or with another branch, so
// editing it changes neither. Given again, it adds only what is new (point
// 9 of the backend plan, as the contract has it): every copied row keeps the
// ID of the shared row it came from, and a shared row the copy already came
// from is not added again, however the branch has changed its copy.
//
// Who reaches what: the owner, every menu. A manager, the shared menus and
// the menus of the manager's own branch; a menu of another branch answers
// not_found. A waiter reads only the menu the waiter's branch serves from.
//
// What holds whatever the order of the requests:
//
//   - A branch serves from at most one menu: its menu that is switched on
//     (a unique index).
//   - An item's category is on the item's own menu (a foreign key).
//   - Two gifts to one branch wait for each other: the branch's menu is
//     locked, and a menu holds at most one copy of each shared row.
//
// Prices are whole cents, VAT included. Every change writes an audit entry
// in its own transaction; a change to a shared menu belongs to no branch.
//
// A photo's file is kept by package photos; an item holds only its name. A
// branch's copy names the same files as the shared menu it came from.
package menus

import (
	"context"
	"math"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/menus/menusdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/photos"
	"goomcafe.et/server/internal/platform/valid"
)

// CodeBranchHasMenu answers a second menu switched on in one branch. It is
// in the API contract.
const CodeBranchHasMenu apierr.Code = "branch_has_menu"

// CodePhotoNotAllowed answers a photo that is not a whole JPEG, PNG or WebP
// picture. It is in the API contract.
const CodePhotoNotAllowed apierr.Code = "photo_not_allowed"

// The audit actions of this package, as the contract lists them.
const (
	actionMenuCreated     = "menu.created"
	actionMenuUpdated     = "menu.updated"
	actionMenuGiven       = "menu.given"
	actionCategoryCreated = "menu_category.created"
	actionCategoryUpdated = "menu_category.updated"
	actionItemCreated     = "menu_item.created"
	actionItemUpdated     = "menu_item.updated"
	actionPhotoSet        = "menu_item.photo_set"
	actionPhotoRemoved    = "menu_item.photo_removed"
	actionSizeCreated     = "item_size.created"
	actionSizeUpdated     = "item_size.updated"
	actionOptionCreated   = "item_option.created"
	actionOptionUpdated   = "item_option.updated"
	thingMenu             = "menu"
	thingCategory         = "menu_category"
	thingItem             = "menu_item"
	thingSize             = "item_size"
	thingOption           = "item_option"
)

// maxPriceCents is the highest price the contract takes: one million birr.
const maxPriceCents = 100_000_000

// photoPath is where package photos serves the photos.
const photoPath = "/photos/"

// Register adds the routes of the menus.
func Register(api *access.Router, database *db.DB, log *audit.Log, store *photos.Store) {
	h := &handlers{db: database, q: menusdb.New(database), audit: log, photos: store}
	api.Get(access.Manager, "/menus", h.listMenus)
	api.Post(access.Manager, "/menus", h.createMenu)
	api.Get(access.Manager, "/menus/{menu_id}", h.getMenu)
	api.Patch(access.Manager, "/menus/{menu_id}", h.updateMenu)
	api.Post(access.Manager, "/menus/{menu_id}/give", h.giveMenu)
	api.Get(access.Staff, "/branches/{branch_id}/menu", h.branchMenu)
	api.Post(access.Manager, "/menus/{menu_id}/categories", h.createCategory)
	api.Patch(access.Manager, "/menu-categories/{category_id}", h.updateCategory)
	api.Post(access.Manager, "/menus/{menu_id}/items", h.createItem)
	api.Patch(access.Manager, "/menu-items/{item_id}", h.updateItem)
	api.Put(access.Manager, "/menu-items/{item_id}/photo", h.setPhoto)
	api.Delete(access.Manager, "/menu-items/{item_id}/photo", h.removePhoto)
	api.Post(access.Manager, "/menu-items/{item_id}/sizes", h.createSize)
	api.Patch(access.Manager, "/item-sizes/{size_id}", h.updateSize)
	api.Post(access.Manager, "/menu-items/{item_id}/options", h.createOption)
	api.Patch(access.Manager, "/item-options/{option_id}", h.updateOption)
}

type handlers struct {
	db     *db.DB
	q      *menusdb.Queries
	audit  *audit.Log
	photos *photos.Store
}

// reach answers not_found for a menu the caller does not work on: one of
// another branch. A shared menu (no branch) is every manager's.
func reach(ctx context.Context, branch *uuid.UUID) error {
	if branch == nil {
		return nil
	}
	return access.RequireBranch(ctx, *branch)
}

// branchOf is the branch an audit entry belongs to: none for a shared menu.
func branchOf(branch *uuid.UUID) uuid.UUID {
	if branch == nil {
		return uuid.Nil
	}
	return *branch
}

func sortOrder(v *valid.Fields, order *int64) {
	if order != nil {
		v.Range("sort_order", *order, 0, math.MaxInt32)
	}
}

// --- Menus ----------------------------------------------------------------------

// MenuSummary matches the MenuSummary schema in contract/openapi.yaml.
type MenuSummary struct {
	ID           uuid.UUID  `json:"id"`
	Name         string     `json:"name"`
	BranchID     *uuid.UUID `json:"branch_id"`
	SourceMenuID *uuid.UUID `json:"source_menu_id"`
	Active       bool       `json:"active"`
}

// MenuSummaryList matches the MenuSummaryList schema in the contract.
type MenuSummaryList struct {
	Menus []MenuSummary `json:"menus"`
}

// Menu matches the Menu schema in the contract.
type Menu struct {
	ID           uuid.UUID      `json:"id"`
	Name         string         `json:"name"`
	BranchID     *uuid.UUID     `json:"branch_id"`
	SourceMenuID *uuid.UUID     `json:"source_menu_id"`
	Active       bool           `json:"active"`
	Categories   []MenuCategory `json:"categories"`
	Items        []MenuItem     `json:"items"`
}

// menuRow is the shape every menu query answers with. The generated row
// types all have it, so each converts to it.
type menuRow = menusdb.GetMenuRow

func summaryOf(m menuRow) MenuSummary {
	return MenuSummary{ID: m.ID, Name: m.Name, BranchID: m.BranchID, SourceMenuID: m.SourceMenuID, Active: m.Active}
}

// menuFromPath reads the menu of the address, and answers not_found for one
// the caller does not work on.
func (h *handlers) menuFromPath(r *http.Request) (menuRow, error) {
	id, err := access.PathID(r, "menu_id")
	if err != nil {
		return menuRow{}, err
	}
	ctx := r.Context()
	m, err := h.q.GetMenu(ctx, id)
	if db.IsNoRows(err) {
		return menuRow{}, apierr.NotFound("There is no such menu.")
	}
	if err != nil {
		return menuRow{}, err
	}
	if err := reach(ctx, m.BranchID); err != nil {
		return menuRow{}, err
	}
	return m, nil
}

// listMenus answers with the menus the caller works on, without what is on
// them.
func (h *handlers) listMenus(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := actor.Must(ctx)
	var rows []menuRow
	if caller.IsOwner() {
		all, err := h.q.ListAllMenus(ctx)
		if err != nil {
			return err
		}
		for _, m := range all {
			rows = append(rows, menuRow(m))
		}
	} else {
		mine, err := h.q.ListMenusForBranch(ctx, &caller.BranchID)
		if err != nil {
			return err
		}
		for _, m := range mine {
			rows = append(rows, menuRow(m))
		}
	}
	list := MenuSummaryList{Menus: make([]MenuSummary, 0, len(rows))}
	for _, m := range rows {
		list.Menus = append(list.Menus, summaryOf(m))
	}
	return httpx.JSON(w, http.StatusOK, list)
}

type menuCreate struct {
	Name     string                 `json:"name"`
	BranchID httpx.Nullable[string] `json:"branch_id"`
}

// createMenu makes an empty menu, switched on: a shared one when branch_id
// is null, else the branch's own.
func (h *handlers) createMenu(w http.ResponseWriter, r *http.Request) error {
	var req menuCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	var branch *uuid.UUID
	switch {
	case !req.BranchID.Set:
		// Sent always, so that a shared menu is never made by mistake.
		v.Add("branch_id", "required", "This field is required: null makes a shared menu.")
	case !req.BranchID.Null:
		id := v.ID("branch_id", req.BranchID.Value, "a branch")
		branch = &id
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	if branch != nil {
		if err := access.RequireBranch(ctx, *branch); err != nil {
			return err
		}
		exists, err := h.q.BranchExists(ctx, *branch)
		if err != nil {
			return err
		}
		if !exists {
			return apierr.NotFound("There is no such branch.")
		}
	}
	var m menuRow
	err := h.db.InTx(ctx, func(tx db.Tx) error {
		created, err := menusdb.New(tx).CreateMenu(ctx, menusdb.CreateMenuParams{BranchID: branch, Name: name})
		if err != nil {
			return menuWriteError(err)
		}
		m = menuRow(created)
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionMenuCreated,
			ThingType: thingMenu,
			ThingID:   m.ID,
			BranchID:  branchOf(m.BranchID),
			Details:   audit.Details{}.Change("name", nil, m.Name),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, summaryOf(m))
}

func (h *handlers) getMenu(w http.ResponseWriter, r *http.Request) error {
	m, err := h.menuFromPath(r)
	if err != nil {
		return err
	}
	full, err := h.fullMenu(r.Context(), m)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, full)
}

// branchMenu answers with the menu the branch serves from, for the waiter
// app.
func (h *handlers) branchMenu(w http.ResponseWriter, r *http.Request) error {
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	m, err := h.q.GetBranchMenu(ctx, &branch)
	if db.IsNoRows(err) {
		return apierr.NotFound("This branch has no menu that is switched on.")
	}
	if err != nil {
		return err
	}
	full, err := h.fullMenu(ctx, menuRow(m))
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, full)
}

// fullMenu reads everything on a menu, switched off or not, in the order the
// menu shows it. The reads share one snapshot, so that no item is in a
// category the answer does not have.
func (h *handlers) fullMenu(ctx context.Context, m menuRow) (Menu, error) {
	full := Menu{ID: m.ID, Name: m.Name, BranchID: m.BranchID, SourceMenuID: m.SourceMenuID, Active: m.Active}
	err := h.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		cats, err := q.ListCategories(ctx, m.ID)
		if err != nil {
			return err
		}
		items, err := q.ListItems(ctx, m.ID)
		if err != nil {
			return err
		}
		sizes, err := q.ListSizes(ctx, m.ID)
		if err != nil {
			return err
		}
		options, err := q.ListOptions(ctx, m.ID)
		if err != nil {
			return err
		}

		sizesOf := map[uuid.UUID][]ItemSize{}
		for _, s := range sizes {
			sizesOf[s.ItemID] = append(sizesOf[s.ItemID], sizeOf(sizeRow(s)))
		}
		optionsOf := map[uuid.UUID][]ItemOption{}
		for _, o := range options {
			optionsOf[o.ItemID] = append(optionsOf[o.ItemID], optionOf(optionRow(o)))
		}
		full.Categories = make([]MenuCategory, 0, len(cats))
		for _, c := range cats {
			full.Categories = append(full.Categories, categoryOf(categoryRow(c)))
		}
		full.Items = make([]MenuItem, 0, len(items))
		for _, i := range items {
			full.Items = append(full.Items, itemOf(itemRow(i), sizesOf[i.ID], optionsOf[i.ID]))
		}
		return nil
	})
	return full, err
}

type menuUpdate struct {
	Name   httpx.Optional[string] `json:"name"`
	Active httpx.Optional[bool]   `json:"active"`
}

// updateMenu renames a menu, or switches it off or on. A branch whose menu
// is switched off has none: its guests see an empty menu.
func (h *handlers) updateMenu(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "menu_id")
	if err != nil {
		return err
	}
	var req menuUpdate
	if err := httpx.DecodePatch(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if req.Name.Set {
		req.Name.Value = v.Name("name", req.Name.Value)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var m menuRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		got, err := q.GetMenuForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such menu.")
		}
		if err != nil {
			return err
		}
		old := menuRow(got)
		if err := reach(ctx, old.BranchID); err != nil {
			return err
		}
		p := menusdb.UpdateMenuParams{ID: old.ID, Name: old.Name, Active: old.Active}
		if req.Name.Set {
			p.Name = req.Name.Value
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		updated, err := q.UpdateMenu(ctx, p)
		if err != nil {
			return menuWriteError(err)
		}
		m = menuRow(updated)
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionMenuUpdated,
			ThingType: thingMenu,
			ThingID:   m.ID,
			BranchID:  branchOf(m.BranchID),
			Details: audit.Details{}.
				Change("name", old.Name, m.Name).
				Change("active", old.Active, m.Active),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, summaryOf(m))
}

// menuWriteError says "branch_has_menu" for the one refusal a client can
// cause.
func menuWriteError(err error) error {
	if db.IsUnique(err, "menus_branch_id_key") {
		return apierr.Conflict(CodeBranchHasMenu, "The branch already has a menu that is switched on. A branch serves from one menu.")
	}
	return err
}

// --- Giving a shared menu -----------------------------------------------------

type menuGive struct {
	BranchIDs []string `json:"branch_ids"`
}

// GiveResult matches the MenuGiveResult schema in the contract.
type GiveResult struct {
	Results []GiveBranchResult `json:"results"`
}

// GiveBranchResult matches the MenuGiveBranchResult schema: what happened
// in one branch.
type GiveBranchResult struct {
	BranchID   uuid.UUID  `json:"branch_id"`
	Outcome    string     `json:"outcome"`
	MenuID     *uuid.UUID `json:"menu_id"`
	ItemsAdded int64      `json:"items_added"`
}

// The outcomes of a gift, as the contract lists them.
const (
	outcomeCreated = "created"
	outcomeUpdated = "updated"
	outcomeRefused = "refused"
)

// giveMenu gives a shared menu to branches, in one transaction: a branch
// with no menu gets a copy; a branch with a copy of this menu gets what is
// new; a branch with another menu keeps it, untouched.
func (h *handlers) giveMenu(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "menu_id")
	if err != nil {
		return err
	}
	var req menuGive
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	branches := make([]uuid.UUID, 0, len(req.BranchIDs))
	seen := map[uuid.UUID]bool{}
	if len(req.BranchIDs) == 0 {
		v.Add("branch_ids", "required", "Name at least one branch.")
	}
	for _, s := range req.BranchIDs {
		b := v.ID("branch_ids", s, "a branch")
		if seen[b] && b != uuid.Nil {
			v.Add("branch_ids", "duplicate", "Each branch may be named once.")
		}
		seen[b] = true
		branches = append(branches, b)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	res := GiveResult{Results: make([]GiveBranchResult, 0, len(branches))}
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		shared, err := q.GetMenu(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such menu.")
		}
		if err != nil {
			return err
		}
		if shared.BranchID != nil {
			if err := reach(ctx, shared.BranchID); err != nil {
				return err
			}
			return apierr.Conflict(apierr.CodeConflict, "Only a shared menu can be given. This one is a branch's own.")
		}
		for _, b := range branches {
			result, err := h.giveTo(ctx, tx, q, shared, b)
			if err != nil {
				return err
			}
			res.Results = append(res.Results, result)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, res)
}

// giveTo gives the shared menu to one branch.
func (h *handlers) giveTo(ctx context.Context, tx db.Tx, q *menusdb.Queries, shared menusdb.GetMenuRow, branch uuid.UUID) (GiveBranchResult, error) {
	res := GiveBranchResult{BranchID: branch}
	if err := access.RequireBranch(ctx, branch); err != nil {
		return res, err
	}
	exists, err := q.BranchExists(ctx, branch)
	if err != nil {
		return res, err
	}
	if !exists {
		return res, apierr.NotFound("There is no such branch.")
	}

	current, err := q.GetBranchMenuForUpdate(ctx, &branch)
	var copyID uuid.UUID
	switch {
	case db.IsNoRows(err):
		copyID, err = q.CreateCopy(ctx, menusdb.CreateCopyParams{BranchID: &branch, SourceMenuID: &shared.ID, Name: shared.Name})
		if err != nil {
			return res, menuWriteError(err)
		}
		res.Outcome = outcomeCreated
	case err != nil:
		return res, err
	case current.SourceMenuID != nil && *current.SourceMenuID == shared.ID:
		copyID = current.ID
		res.Outcome = outcomeUpdated
	default:
		// The branch's own menu is never replaced.
		res.Outcome = outcomeRefused
		return res, nil
	}
	res.MenuID = &copyID

	copied := struct{ CopyID, SharedID uuid.UUID }{copyID, shared.ID}
	if err := q.CopyNewCategories(ctx, menusdb.CopyNewCategoriesParams(copied)); err != nil {
		return res, err
	}
	if res.ItemsAdded, err = q.CopyNewItems(ctx, menusdb.CopyNewItemsParams(copied)); err != nil {
		return res, err
	}
	if err := q.CopyNewSizes(ctx, menusdb.CopyNewSizesParams(copied)); err != nil {
		return res, err
	}
	if err := q.CopyNewOptions(ctx, menusdb.CopyNewOptionsParams(copied)); err != nil {
		return res, err
	}
	return res, h.audit.Record(ctx, tx, audit.Entry{
		Action:    actionMenuGiven,
		ThingType: thingMenu,
		ThingID:   copyID,
		BranchID:  branch,
		Details: audit.Details{
			"source_menu_id": shared.ID,
			"outcome":        res.Outcome,
			"items_added":    res.ItemsAdded,
		},
	})
}

// --- Categories -----------------------------------------------------------------

// MenuCategory matches the MenuCategory schema in the contract.
type MenuCategory struct {
	ID        uuid.UUID `json:"id"`
	MenuID    uuid.UUID `json:"menu_id"`
	Name      string    `json:"name"`
	NameAm    *string   `json:"name_am"`
	SortOrder int32     `json:"sort_order"`
	Active    bool      `json:"active"`
}

type categoryRow = menusdb.ListCategoriesRow

func categoryOf(c categoryRow) MenuCategory {
	return MenuCategory{ID: c.ID, MenuID: c.MenuID, Name: c.Name, NameAm: c.NameAm, SortOrder: c.SortOrder, Active: c.Active}
}

type categoryCreate struct {
	Name      string  `json:"name"`
	NameAm    *string `json:"name_am"`
	SortOrder *int64  `json:"sort_order"`
}

// createCategory adds a category, switched on. Without a sort order it comes
// after the menu's last one.
func (h *handlers) createCategory(w http.ResponseWriter, r *http.Request) error {
	m, err := h.menuFromPath(r)
	if err != nil {
		return err
	}
	var req categoryCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	nameAm := v.OptionalName("name_am", req.NameAm)
	sortOrder(&v, req.SortOrder)
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var c categoryRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		order, err := orderOr(req.SortOrder, func() (int32, error) { return q.NextCategorySortOrder(ctx, m.ID) })
		if err != nil {
			return err
		}
		created, err := q.CreateCategory(ctx, menusdb.CreateCategoryParams{MenuID: m.ID, Name: name, NameAm: nameAm, SortOrder: order})
		if err != nil {
			return err
		}
		c = categoryRow(created)
		details := audit.Details{}.
			Change("menu_id", nil, c.MenuID).
			Change("name", nil, c.Name).
			Change("sort_order", nil, c.SortOrder)
		if c.NameAm != nil {
			details.Change("name_am", nil, *c.NameAm)
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionCategoryCreated,
			ThingType: thingCategory,
			ThingID:   c.ID,
			BranchID:  branchOf(m.BranchID),
			Details:   details,
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, categoryOf(c))
}

// orderOr is the sort order asked for, or else the next one.
func orderOr(asked *int64, next func() (int32, error)) (int32, error) {
	if asked != nil {
		return int32(*asked), nil
	}
	return next()
}

type categoryUpdate struct {
	Name      httpx.Optional[string] `json:"name"`
	NameAm    httpx.Nullable[string] `json:"name_am"`
	SortOrder httpx.Optional[int64]  `json:"sort_order"`
	Active    httpx.Optional[bool]   `json:"active"`
}

// updateCategory changes a category, or switches it off or on. A category
// switched off hides its items from guests; the items are not changed.
func (h *handlers) updateCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "category_id")
	if err != nil {
		return err
	}
	var req categoryUpdate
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
	if req.SortOrder.Set {
		sortOrder(&v, &req.SortOrder.Value)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var c categoryRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		got, err := q.GetCategoryForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such category.")
		}
		if err != nil {
			return err
		}
		if err := reach(ctx, got.BranchID); err != nil {
			return err
		}
		p := menusdb.UpdateCategoryParams{ID: got.ID, Name: got.Name, NameAm: got.NameAm, SortOrder: got.SortOrder, Active: got.Active}
		if req.Name.Set {
			p.Name = req.Name.Value
		}
		if req.NameAm.Set {
			p.NameAm = nameAm
		}
		if req.SortOrder.Set {
			p.SortOrder = int32(req.SortOrder.Value)
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		updated, err := q.UpdateCategory(ctx, p)
		if err != nil {
			return err
		}
		c = categoryRow(updated)
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionCategoryUpdated,
			ThingType: thingCategory,
			ThingID:   c.ID,
			BranchID:  branchOf(got.BranchID),
			Details: audit.Details{}.
				Change("name", got.Name, c.Name).
				Change("name_am", got.NameAm, c.NameAm).
				Change("sort_order", got.SortOrder, c.SortOrder).
				Change("active", got.Active, c.Active),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, categoryOf(c))
}

// --- Items ----------------------------------------------------------------------

// MenuItem matches the MenuItem schema in the contract.
type MenuItem struct {
	ID         uuid.UUID    `json:"id"`
	MenuID     uuid.UUID    `json:"menu_id"`
	CategoryID uuid.UUID    `json:"category_id"`
	Name       string       `json:"name"`
	NameAm     *string      `json:"name_am"`
	PriceCents int64        `json:"price_cents"`
	PhotoURL   *string      `json:"photo_url"`
	SoldOut    bool         `json:"sold_out"`
	SortOrder  int32        `json:"sort_order"`
	Active     bool         `json:"active"`
	Sizes      []ItemSize   `json:"sizes"`
	Options    []ItemOption `json:"options"`
}

// ItemSize matches the ItemSize schema in the contract.
type ItemSize struct {
	ID         uuid.UUID `json:"id"`
	ItemID     uuid.UUID `json:"item_id"`
	Name       string    `json:"name"`
	NameAm     *string   `json:"name_am"`
	PriceCents int64     `json:"price_cents"`
	SortOrder  int32     `json:"sort_order"`
	Active     bool      `json:"active"`
}

// ItemOption matches the ItemOption schema in the contract.
type ItemOption struct {
	ID              uuid.UUID `json:"id"`
	ItemID          uuid.UUID `json:"item_id"`
	Name            string    `json:"name"`
	NameAm          *string   `json:"name_am"`
	ExtraPriceCents int64     `json:"extra_price_cents"`
	SortOrder       int32     `json:"sort_order"`
	Active          bool      `json:"active"`
}

type (
	itemRow   = menusdb.ListItemsRow
	sizeRow   = menusdb.ListSizesRow
	optionRow = menusdb.ListOptionsRow
)

// itemOf is the item with its sizes and options; nil lists are empty ones.
func itemOf(i itemRow, sizes []ItemSize, options []ItemOption) MenuItem {
	if sizes == nil {
		sizes = []ItemSize{}
	}
	if options == nil {
		options = []ItemOption{}
	}
	var photo *string
	if i.Photo != nil {
		url := photoPath + *i.Photo
		photo = &url
	}
	return MenuItem{
		ID: i.ID, MenuID: i.MenuID, CategoryID: i.CategoryID, Name: i.Name, NameAm: i.NameAm,
		PriceCents: i.PriceCents, PhotoURL: photo, SoldOut: i.SoldOut, SortOrder: i.SortOrder, Active: i.Active,
		Sizes: sizes, Options: options,
	}
}

func sizeOf(s sizeRow) ItemSize {
	return ItemSize{ID: s.ID, ItemID: s.ItemID, Name: s.Name, NameAm: s.NameAm, PriceCents: s.PriceCents, SortOrder: s.SortOrder, Active: s.Active}
}

func optionOf(o optionRow) ItemOption {
	return ItemOption{ID: o.ID, ItemID: o.ItemID, Name: o.Name, NameAm: o.NameAm, ExtraPriceCents: o.ExtraPriceCents, SortOrder: o.SortOrder, Active: o.Active}
}

type itemCreate struct {
	CategoryID string  `json:"category_id"`
	Name       string  `json:"name"`
	NameAm     *string `json:"name_am"`
	PriceCents *int64  `json:"price_cents"`
	SortOrder  *int64  `json:"sort_order"`
}

// price checks a price in cents; field is its name in the request.
func price(v *valid.Fields, field string, cents int64) {
	v.Range(field, cents, 0, maxPriceCents)
}

// newPrice checks the price of a new thing, which must be sent.
func newPrice(v *valid.Fields, field string, cents *int64) {
	if cents == nil {
		v.Add(field, "required", "This field is required.")
		return
	}
	price(v, field, *cents)
}

// createItem adds an item, switched on and not sold out. Without a sort
// order it comes after the last one of its category.
func (h *handlers) createItem(w http.ResponseWriter, r *http.Request) error {
	m, err := h.menuFromPath(r)
	if err != nil {
		return err
	}
	var req itemCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	category := v.ID("category_id", req.CategoryID, "a category")
	name := v.Name("name", req.Name)
	nameAm := v.OptionalName("name_am", req.NameAm)
	newPrice(&v, "price_cents", req.PriceCents)
	sortOrder(&v, req.SortOrder)
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var i itemRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		if err := categoryOnMenu(ctx, q, category, m.ID); err != nil {
			return err
		}
		order, err := orderOr(req.SortOrder, func() (int32, error) { return q.NextItemSortOrder(ctx, category) })
		if err != nil {
			return err
		}
		created, err := q.CreateItem(ctx, menusdb.CreateItemParams{
			MenuID:     m.ID,
			CategoryID: category,
			Name:       name,
			NameAm:     nameAm,
			PriceCents: *req.PriceCents,
			SortOrder:  order,
		})
		if err != nil {
			return err
		}
		i = itemRow(created)
		details := audit.Details{}.
			Change("menu_id", nil, i.MenuID).
			Change("category_id", nil, i.CategoryID).
			Change("name", nil, i.Name).
			Change("price_cents", nil, i.PriceCents).
			Change("sort_order", nil, i.SortOrder)
		if i.NameAm != nil {
			details.Change("name_am", nil, *i.NameAm)
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionItemCreated,
			ThingType: thingItem,
			ThingID:   i.ID,
			BranchID:  branchOf(m.BranchID),
			Details:   details,
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, itemOf(i, nil, nil))
}

// categoryOnMenu answers validation_failed unless the category is on the
// menu.
func categoryOnMenu(ctx context.Context, q *menusdb.Queries, category, menu uuid.UUID) error {
	ok, err := q.CategoryIsOnMenu(ctx, menusdb.CategoryIsOnMenuParams{ID: category, MenuID: menu})
	if err != nil {
		return err
	}
	if !ok {
		var v valid.Fields
		v.Add("category_id", "not_found", "There is no such category on this menu.")
		return v.Err()
	}
	return nil
}

type itemUpdate struct {
	CategoryID httpx.Optional[string] `json:"category_id"`
	Name       httpx.Optional[string] `json:"name"`
	NameAm     httpx.Nullable[string] `json:"name_am"`
	PriceCents httpx.Optional[int64]  `json:"price_cents"`
	SoldOut    httpx.Optional[bool]   `json:"sold_out"`
	SortOrder  httpx.Optional[int64]  `json:"sort_order"`
	Active     httpx.Optional[bool]   `json:"active"`
}

// updateItem changes an item, marks it sold out or back, or switches it off
// or on. A new price counts from the next order: an order keeps the prices
// it was made with.
func (h *handlers) updateItem(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return err
	}
	var req itemUpdate
	if err := httpx.DecodePatch(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	var category uuid.UUID
	if req.CategoryID.Set {
		category = v.ID("category_id", req.CategoryID.Value, "a category")
	}
	if req.Name.Set {
		req.Name.Value = v.Name("name", req.Name.Value)
	}
	var nameAm *string
	if req.NameAm.Set {
		nameAm = v.OptionalName("name_am", req.NameAm.Ptr())
	}
	if req.PriceCents.Set {
		price(&v, "price_cents", req.PriceCents.Value)
	}
	if req.SortOrder.Set {
		sortOrder(&v, &req.SortOrder.Value)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var item MenuItem
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		got, err := lockedItem(ctx, q, id)
		if err != nil {
			return err
		}
		p := menusdb.UpdateItemParams{
			ID: got.ID, CategoryID: got.CategoryID, Name: got.Name, NameAm: got.NameAm,
			PriceCents: got.PriceCents, SoldOut: got.SoldOut, SortOrder: got.SortOrder, Active: got.Active,
		}
		if req.CategoryID.Set {
			if err := categoryOnMenu(ctx, q, category, got.MenuID); err != nil {
				return err
			}
			p.CategoryID = category
		}
		if req.Name.Set {
			p.Name = req.Name.Value
		}
		if req.NameAm.Set {
			p.NameAm = nameAm
		}
		if req.PriceCents.Set {
			p.PriceCents = req.PriceCents.Value
		}
		if req.SoldOut.Set {
			p.SoldOut = req.SoldOut.Value
		}
		if req.SortOrder.Set {
			p.SortOrder = int32(req.SortOrder.Value)
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		updated, err := q.UpdateItem(ctx, p)
		if err != nil {
			return err
		}
		i := itemRow(updated)
		if item, err = itemWithParts(ctx, q, i); err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionItemUpdated,
			ThingType: thingItem,
			ThingID:   i.ID,
			BranchID:  branchOf(got.BranchID),
			Details: audit.Details{}.
				Change("category_id", got.CategoryID, i.CategoryID).
				Change("name", got.Name, i.Name).
				Change("name_am", got.NameAm, i.NameAm).
				Change("price_cents", got.PriceCents, i.PriceCents).
				Change("sold_out", got.SoldOut, i.SoldOut).
				Change("sort_order", got.SortOrder, i.SortOrder).
				Change("active", got.Active, i.Active),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, item)
}

// lockedItem is an item, locked until the transaction ends, if the caller
// works on its menu.
func lockedItem(ctx context.Context, q *menusdb.Queries, id uuid.UUID) (menusdb.GetItemForUpdateRow, error) {
	got, err := q.GetItemForUpdate(ctx, id)
	if db.IsNoRows(err) {
		return got, apierr.NotFound("There is no such item.")
	}
	if err != nil {
		return got, err
	}
	return got, reach(ctx, got.BranchID)
}

// itemWithParts is an item with its sizes and options.
func itemWithParts(ctx context.Context, q *menusdb.Queries, i itemRow) (MenuItem, error) {
	sizes, err := q.ListItemSizes(ctx, i.ID)
	if err != nil {
		return MenuItem{}, err
	}
	options, err := q.ListItemOptions(ctx, i.ID)
	if err != nil {
		return MenuItem{}, err
	}
	item := itemOf(i, make([]ItemSize, 0, len(sizes)), make([]ItemOption, 0, len(options)))
	for _, s := range sizes {
		item.Sizes = append(item.Sizes, sizeOf(sizeRow(s)))
	}
	for _, o := range options {
		item.Options = append(item.Options, optionOf(optionRow(o)))
	}
	return item, nil
}
