package menus

// The staff pages' menu (contract 0.21.0, docs/WEB-MENU-STOCK.md): one cafe
// menu that every branch follows, and what each branch changes of it. New
// routes beside the others; no route above changes.
//
//	GET     /api/v1/manage/menu                                          manager  the cafe menu
//	POST    /api/v1/manage/menu/categories                               owner    add a category, in every branch
//	PATCH   /api/v1/manage/menu/categories/{category_id}                 owner    change it, in every branch
//	DELETE  /api/v1/manage/menu/categories/{category_id}                 owner    take it off, its dishes moved
//	PUT     /api/v1/manage/menu/category-order                           owner    order the categories
//	POST    /api/v1/manage/menu/items                                    owner    add a cafe dish
//	PUT     /api/v1/manage/menu/items/{item_id}                          owner    save a cafe dish
//	DELETE  /api/v1/manage/menu/items/{item_id}                          owner    take a cafe dish off everywhere
//	PUT     /api/v1/manage/menu/items/{item_id}/photo                    owner    a cafe dish's photo
//	DELETE  /api/v1/manage/menu/items/{item_id}/photo                    owner
//	GET     /api/v1/manage/branches/{branch_id}/menu                     manager  a branch's menu
//	POST    /api/v1/manage/branches/{branch_id}/menu/items               manager  a dish only this branch serves
//	PUT     /api/v1/manage/branches/{branch_id}/menu/items/{item_id}     manager  save a dish of the branch
//	DELETE  /api/v1/manage/branches/{branch_id}/menu/items/{item_id}     manager  stop offering it here
//	POST    /api/v1/manage/branches/{branch_id}/menu/items/{item_id}/restore   manager
//	PUT     /api/v1/manage/branches/{branch_id}/menu/items/{item_id}/sold-out  manager
//	PUT     /api/v1/manage/branches/{branch_id}/menu/items/{item_id}/photo     manager
//	DELETE  /api/v1/manage/branches/{branch_id}/menu/items/{item_id}/photo     manager
//
// The cafe menu is a shared menu marked cafe_menu. Each branch serves from
// its own copy (source_menu_id), as the waiter app and the guests read it.
// A copy's dish keeps the cafe dish it came from (source_id) and the fields
// the branch changed (changed); every other field is written again from the
// cafe dish whenever that changes, in the same transaction. So what the
// owner changes reaches every branch at once, and what a manager changes in
// a branch reaches only that branch.
//
// Every write locks the cafe menu first: the cafe menu's changes and the
// copies they reach wait for each other.

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/menus/menusdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/photos"
)

// CodeCategoryNotEmpty answers taking off a category that still has dishes,
// with nowhere to move them. It is in the API contract.
const CodeCategoryNotEmpty apierr.Code = "category_not_empty"

// eventMenuChanged tells a branch's waiters and guests to read the menu
// again. It is in the API contract (EventKind).
const eventMenuChanged = "menu.changed"

// cafeMenuName is the cafe menu's name; the pages do not show it.
const cafeMenuName = "Cafe menu"

// The fields a branch may change on a cafe dish, as the contract names them.
const (
	fieldCategory      = "category_id"
	fieldName          = "name"
	fieldNameAm        = "name_am"
	fieldDescription   = "description"
	fieldDescriptionAm = "description_am"
	fieldPrice         = "price_cents"
	fieldFasting       = "fasting"
	fieldTags          = "tags"
	fieldPopular       = "popular"
	fieldSizes         = "sizes"
	fieldOptions       = "options"
	fieldOptionChoice  = "option_choice"
	fieldPhoto         = "photo_url"
)

// Stock is what the menu asks package stock about a branch's dishes. Package
// app passes stock in.
type Stock interface {
	MenuFacts(ctx context.Context, tx db.Tx, branch uuid.UUID, dishes []Dish) ([]DishFacts, error)
	// CafeRecipes says which cafe dishes have a recipe.
	CafeRecipes(ctx context.Context, tx db.Tx, items []uuid.UUID) (map[uuid.UUID]bool, error)
	// FollowRecipes writes the cafe's recipes into the branches' copies
	// that follow them (all branches when branch is nil): called after every
	// change of the cafe menu or of a copy, whose sizes and options may have
	// changed.
	FollowRecipes(ctx context.Context, tx db.Tx, branch *uuid.UUID) error
}

// Dish is one dish of a branch's menu, with its sizes switched on.
type Dish struct {
	Item  uuid.UUID
	Sizes []uuid.UUID
}

// DishFacts is what the stock says of a dish.
type DishFacts struct {
	HasRecipe bool
	// Stock is nil when the stock counts nothing its recipe takes.
	Stock *ManageItemStock
	Short []ManageShortIngredient
}

type manage struct {
	db     *db.DB
	audit  *audit.Log
	events *events.Log
	photos *photos.Store
	stock  Stock
}

// RegisterManage adds the routes of the staff pages' menu.
func RegisterManage(api *access.Router, database *db.DB, log *audit.Log, ev *events.Log, store *photos.Store, stock Stock) {
	m := &manage{db: database, audit: log, events: ev, photos: store, stock: stock}
	api.Get(access.Manager, "/manage/menu", m.getCafe)
	api.Post(access.Owner, "/manage/menu/categories", m.addCategory)
	api.Patch(access.Owner, "/manage/menu/categories/{category_id}", m.renameCategory)
	api.Delete(access.Owner, "/manage/menu/categories/{category_id}", m.removeCategory)
	api.Put(access.Owner, "/manage/menu/category-order", m.orderCategories)
	api.Post(access.Owner, "/manage/menu/items", m.addCafeItem)
	api.Put(access.Owner, "/manage/menu/items/{item_id}", m.saveCafeItem)
	api.Delete(access.Owner, "/manage/menu/items/{item_id}", m.removeCafeItem)
	api.Put(access.Owner, "/manage/menu/items/{item_id}/photo", m.setCafePhoto)
	api.Delete(access.Owner, "/manage/menu/items/{item_id}/photo", m.removeCafePhoto)
	api.Get(access.Manager, "/manage/branches/{branch_id}/menu", m.getBranch)
	api.Post(access.Manager, "/manage/branches/{branch_id}/menu/items", m.addBranchItem)
	api.Put(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}", m.saveBranchItem)
	api.Delete(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}", m.removeBranchItem)
	api.Post(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}/restore", m.restoreBranchItem)
	api.Put(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}/sold-out", m.soldOut)
	api.Put(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}/photo", m.setBranchPhoto)
	api.Delete(access.Manager, "/manage/branches/{branch_id}/menu/items/{item_id}/photo", m.removeBranchPhoto)
}

// --- The answers ---------------------------------------------------------------------

// ManageMenu matches the ManageMenu schema in the contract.
type ManageMenu struct {
	Categories []ManageCategory `json:"categories"`
	Items      []ManageItem     `json:"items"`
}

// ManageMenuAdded matches the ManageMenuAdded schema.
type ManageMenuAdded struct {
	ManageMenu
	AddedID uuid.UUID `json:"added_id"`
}

// ManageCategory matches the ManageCategory schema.
type ManageCategory struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	NameAm *string   `json:"name_am"`
	// Kind is kindFood or kindDrink. Fasting means nothing for a drink, and
	// may be left unsaid for food.
	Kind string `json:"kind"`
}

// What a category holds.
const (
	kindFood  = "food"
	kindDrink = "drink"
)

// ManageSizeShown matches the ManageSizeShown schema.
type ManageSizeShown struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	NameAm     *string   `json:"name_am"`
	PriceCents int64     `json:"price_cents"`
}

// ManageOptionShown matches the ManageOptionShown schema.
type ManageOptionShown struct {
	ID              uuid.UUID `json:"id"`
	Name            string    `json:"name"`
	NameAm          *string   `json:"name_am"`
	ExtraPriceCents int64     `json:"extra_price_cents"`
}

// ManageItemContent matches the ManageItemContent schema: a dish as a menu
// has it.
type ManageItemContent struct {
	CategoryID    uuid.UUID `json:"category_id"`
	Name          string    `json:"name"`
	NameAm        *string   `json:"name_am"`
	Description   *string   `json:"description"`
	DescriptionAm *string   `json:"description_am"`
	PriceCents    int64     `json:"price_cents"`
	// Fasting is null when it was not said.
	Fasting      *bool               `json:"fasting"`
	Tags         []string            `json:"tags"`
	Popular      bool                `json:"popular"`
	Sizes        []ManageSizeShown   `json:"sizes"`
	Options      []ManageOptionShown `json:"options"`
	OptionChoice string              `json:"option_choice"`
	PhotoURL     *string             `json:"photo_url"`
}

// ManageItem matches the ManageItem schema.
type ManageItem struct {
	ManageItemContent
	ID        uuid.UUID               `json:"id"`
	SoldOut   bool                    `json:"sold_out"`
	Stock     *ManageItemStock        `json:"stock"`
	HasRecipe bool                    `json:"has_recipe"`
	Short     []ManageShortIngredient `json:"short"`
	Source    string                  `json:"source"`
	Changed   []string                `json:"changed"`
	Hidden    bool                    `json:"hidden"`
	Shared    *ManageItemContent      `json:"shared"`
}

// ManageItemStock matches the ManageItemStock schema.
type ManageItemStock struct {
	Level string     `json:"level"`
	Left  *int64     `json:"left"`
	Sizes []SizeLeft `json:"sizes"`
}

// SizeLeft is how many of one size the stock still makes.
type SizeLeft struct {
	ID   uuid.UUID `json:"id"`
	Left int64     `json:"left"`
}

// ManageShortIngredient matches the ManageShortIngredient schema.
type ManageShortIngredient struct {
	IngredientID uuid.UUID `json:"ingredient_id"`
	Name         string    `json:"name"`
	NameAm       *string   `json:"name_am"`
	Level        string    `json:"level"`
}

// The sources of a dish, as the contract lists them.
const (
	sourceShared = "shared"
	sourceBranch = "branch"
)

// --- A dish, whichever query read it --------------------------------------------------

// dish is one row of menu_items as the staff pages see it.
type dish struct {
	ID, MenuID, CategoryID uuid.UUID
	// ShownCategoryID is the cafe category it is in: the category's source
	// on a copy, the category itself otherwise.
	ShownCategoryID uuid.UUID
	SourceID        *uuid.UUID
	Name            string
	NameAm          *string
	Description     *string
	DescriptionAm   *string
	PriceCents      int64
	Photo           *string
	Fasting         *bool
	Tags            []string
	Popular         bool
	OptionChoice    string
	Changed         []string
	SoldOut         bool
	SortOrder       int32
	Active          bool
	// BranchID is its menu's branch; nil on a shared menu.
	BranchID *uuid.UUID
}

func dishOfList(r menusdb.ManageItemsRow) dish {
	return dish{
		ID: r.ID, MenuID: r.MenuID, CategoryID: r.CategoryID, ShownCategoryID: r.ShownCategoryID, SourceID: r.SourceID,
		Name: r.Name, NameAm: r.NameAm, Description: r.Description, DescriptionAm: r.DescriptionAm,
		PriceCents: r.PriceCents, Photo: r.Photo, Fasting: r.Fasting, Tags: r.Tags, Popular: r.Popular,
		OptionChoice: r.OptionChoice, Changed: r.Changed, SoldOut: r.SoldOut, SortOrder: r.SortOrder, Active: r.Active,
	}
}

func dishOfLocked(r menusdb.ManageItemForUpdateRow) dish {
	d := dishOfList(menusdb.ManageItemsRow{
		ID: r.ID, MenuID: r.MenuID, CategoryID: r.CategoryID, ShownCategoryID: r.ShownCategoryID, SourceID: r.SourceID,
		Name: r.Name, NameAm: r.NameAm, Description: r.Description, DescriptionAm: r.DescriptionAm,
		PriceCents: r.PriceCents, Photo: r.Photo, Fasting: r.Fasting, Tags: r.Tags, Popular: r.Popular,
		OptionChoice: r.OptionChoice, Changed: r.Changed, SoldOut: r.SoldOut, SortOrder: r.SortOrder, Active: r.Active,
	})
	d.BranchID = r.BranchID
	return d
}

func dishOfCopy(r menusdb.CopiesOfItemRow) dish {
	return dishOfLocked(menusdb.ManageItemForUpdateRow(r))
}

func photoURL(photo *string) *string {
	if photo == nil {
		return nil
	}
	url := photoPath + *photo
	return &url
}

// content is what the pages show of a dish, with its parts switched on.
func content(d dish, sizes []ManageSizeShown, options []ManageOptionShown) ManageItemContent {
	tags := d.Tags
	if tags == nil {
		tags = []string{}
	}
	if sizes == nil {
		sizes = []ManageSizeShown{}
	}
	if options == nil {
		options = []ManageOptionShown{}
	}
	return ManageItemContent{
		CategoryID: d.ShownCategoryID, Name: d.Name, NameAm: d.NameAm, Description: d.Description,
		DescriptionAm: d.DescriptionAm, PriceCents: d.PriceCents, Fasting: d.Fasting, Tags: tags,
		Popular: d.Popular, Sizes: sizes, Options: options, OptionChoice: d.OptionChoice, PhotoURL: photoURL(d.Photo),
	}
}

// --- The cafe menu and the branches' copies -------------------------------------------

// cafeMenu makes the cafe menu if there is none, and locks it. Its ID is
// the answer. Only a change makes it, so that a read writes nothing.
func (m *manage) cafeMenu(ctx context.Context, tx db.Tx) (uuid.UUID, error) {
	q := menusdb.New(tx)
	made, err := q.MakeCafeMenu(ctx, cafeMenuName)
	if err != nil {
		return uuid.Nil, err
	}
	cafe, err := q.GetCafeMenuForUpdate(ctx)
	if err != nil || made == 0 {
		return cafe.ID, err
	}
	return cafe.ID, m.audit.Record(ctx, tx, audit.Entry{
		Action: actionMenuCreated, ThingType: thingMenu, ThingID: cafe.ID,
		Details: audit.Details{}.Change("name", nil, cafe.Name).Change("cafe_menu", nil, true),
	})
}

// findCafe is the cafe menu, for a read: false when there is none yet.
func findCafe(ctx context.Context, q *menusdb.Queries) (uuid.UUID, bool, error) {
	cafe, err := q.GetCafeMenu(ctx)
	if db.IsNoRows(err) {
		return uuid.Nil, false, nil
	}
	return cafe.ID, err == nil, err
}

// copyOf is a branch's menu switched on, given a copy of the cafe menu when
// it has none. The caller has locked the cafe menu.
func (m *manage) copyOf(ctx context.Context, tx db.Tx, cafe, branch uuid.UUID) (menusdb.GetBranchMenuForUpdateRow, error) {
	q := menusdb.New(tx)
	current, err := q.GetBranchMenuForUpdate(ctx, &branch)
	if err == nil || !db.IsNoRows(err) {
		return current, err
	}
	copyID, err := q.CreateCopy(ctx, menusdb.CreateCopyParams{BranchID: &branch, SourceMenuID: &cafe, Name: cafeMenuName})
	if err != nil {
		return current, menuWriteError(err)
	}
	copied := struct{ CopyID, SharedID uuid.UUID }{copyID, cafe}
	if err := q.CopyNewCategories(ctx, menusdb.CopyNewCategoriesParams(copied)); err != nil {
		return current, err
	}
	added, err := q.CopyNewCafeItems(ctx, menusdb.CopyNewCafeItemsParams(copied))
	if err != nil {
		return current, err
	}
	if err := q.CopyNewSizes(ctx, menusdb.CopyNewSizesParams(copied)); err != nil {
		return current, err
	}
	if err := q.CopyNewOptions(ctx, menusdb.CopyNewOptionsParams(copied)); err != nil {
		return current, err
	}
	if err := m.audit.Record(ctx, tx, audit.Entry{
		Action: actionMenuGiven, ThingType: thingMenu, ThingID: copyID, BranchID: branch,
		Details: audit.Details{"source_menu_id": cafe, "outcome": outcomeCreated, "items_added": len(added)},
	}); err != nil {
		return current, err
	}
	return menusdb.GetBranchMenuForUpdateRow{ID: copyID, SourceMenuID: &cafe}, nil
}

// GiveCopy gives a new branch its copy of the cafe menu, in tx, so that its
// waiters and guests have a menu at once. Nothing when the cafe menu has no
// dish yet: an owner who builds menus with the older /menus gives one to
// the branch there, which a copy would refuse. app calls it when a branch
// is added (package cafe).
func GiveCopy(ctx context.Context, tx db.Tx, log *audit.Log, branch uuid.UUID) error {
	q := menusdb.New(tx)
	cafe, err := q.GetCafeMenuForUpdate(ctx)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if has, err := q.CafeMenuHasDishes(ctx, cafe.ID); err != nil || !has {
		return err
	}
	_, err = (&manage{audit: log}).copyOf(ctx, tx, cafe.ID, branch)
	return err
}

// copies are the branches' menus that follow the cafe menu. A branch that
// has no menu gets a copy first, so that a change of the cafe menu reaches
// every branch.
func (m *manage) copies(ctx context.Context, tx db.Tx, cafe uuid.UUID) ([]menusdb.CafeCopiesRow, error) {
	q := menusdb.New(tx)
	bare, err := q.BranchesWithNoMenu(ctx)
	if err != nil {
		return nil, err
	}
	for _, b := range bare {
		if _, err := m.copyOf(ctx, tx, cafe, b); err != nil {
			return nil, err
		}
	}
	return q.CafeCopies(ctx, cafe)
}

// menuChanged tells each branch's waiters and guests to read the menu again.
func (m *manage) menuChanged(ctx context.Context, tx db.Tx, branches ...uuid.UUID) error {
	seen := map[uuid.UUID]bool{}
	for _, b := range branches {
		if b == uuid.Nil || seen[b] {
			continue
		}
		seen[b] = true
		if err := m.events.Record(ctx, tx, events.Event{
			Kind: eventMenuChanged, BranchID: b, To: events.Audience{AllWaiters: true, AllGuests: true},
		}); err != nil {
			return err
		}
	}
	return nil
}

// --- Reading a menu as the pages show it ----------------------------------------------

// parts are a menu's sizes and options switched on, by dish.
type parts struct {
	sizes   map[uuid.UUID][]ManageSizeShown
	options map[uuid.UUID][]ManageOptionShown
}

func partsOf(ctx context.Context, q *menusdb.Queries, menu uuid.UUID) (parts, error) {
	p := parts{sizes: map[uuid.UUID][]ManageSizeShown{}, options: map[uuid.UUID][]ManageOptionShown{}}
	sizes, err := q.ManageSizesOfMenu(ctx, menu)
	if err != nil {
		return p, err
	}
	for _, s := range sizes {
		p.sizes[s.ItemID] = append(p.sizes[s.ItemID], ManageSizeShown{ID: s.ID, Name: s.Name, NameAm: s.NameAm, PriceCents: s.PriceCents})
	}
	options, err := q.ManageOptionsOfMenu(ctx, menu)
	if err != nil {
		return p, err
	}
	for _, o := range options {
		p.options[o.ItemID] = append(p.options[o.ItemID], ManageOptionShown{ID: o.ID, Name: o.Name, NameAm: o.NameAm, ExtraPriceCents: o.ExtraPriceCents})
	}
	return p, nil
}

func categoriesOf(ctx context.Context, q *menusdb.Queries, menu uuid.UUID) ([]ManageCategory, error) {
	rows, err := q.ManageCategories(ctx, menu)
	if err != nil {
		return nil, err
	}
	out := make([]ManageCategory, 0, len(rows))
	for _, c := range rows {
		if c.Active {
			out = append(out, ManageCategory{ID: c.ID, Name: c.Name, NameAm: c.NameAm, Kind: c.Kind})
		}
	}
	return out, nil
}

// readCafe is the cafe menu as the pages show it: its dishes switched on.
func (m *manage) readCafe(ctx context.Context, tx db.Tx, cafe uuid.UUID) (ManageMenu, error) {
	q := menusdb.New(tx)
	out := ManageMenu{Items: []ManageItem{}}
	var err error
	if out.Categories, err = categoriesOf(ctx, q, cafe); err != nil {
		return out, err
	}
	rows, err := q.ManageItems(ctx, cafe)
	if err != nil {
		return out, err
	}
	p, err := partsOf(ctx, q, cafe)
	if err != nil {
		return out, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	recipes := map[uuid.UUID]bool{}
	if m.stock != nil {
		if recipes, err = m.stock.CafeRecipes(ctx, tx, ids); err != nil {
			return out, err
		}
	}
	for _, r := range rows {
		if !r.Active {
			continue
		}
		d := dishOfList(r)
		out.Items = append(out.Items, ManageItem{
			HasRecipe:         recipes[d.ID],
			ManageItemContent: content(d, p.sizes[d.ID], p.options[d.ID]),
			ID:                d.ID,
			Short:             []ManageShortIngredient{},
			Source:            sourceShared,
			Changed:           []string{},
		})
	}
	return out, nil
}

// readBranch is a branch's menu as the pages show it: its dishes switched
// on, and the cafe dishes it does not offer, each with the cafe's version
// and what the stock says.
func (m *manage) readBranch(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (ManageMenu, error) {
	q := menusdb.New(tx)
	out := ManageMenu{Items: []ManageItem{}}
	current, err := q.GetMenu(ctx, menu)
	if err != nil {
		return out, err
	}
	follows := current.SourceMenuID != nil && *current.SourceMenuID == cafe
	// A copy shows the cafe menu's categories; a branch's own menu, its own.
	from := menu
	if follows {
		from = cafe
	}
	if out.Categories, err = categoriesOf(ctx, q, from); err != nil {
		return out, err
	}
	shown := map[uuid.UUID]bool{}
	for _, c := range out.Categories {
		shown[c.ID] = true
	}

	cafeDishes := map[uuid.UUID]dish{}
	var cafeParts parts
	if follows {
		rows, err := q.ManageItems(ctx, cafe)
		if err != nil {
			return out, err
		}
		for _, r := range rows {
			cafeDishes[r.ID] = dishOfList(r)
		}
		if cafeParts, err = partsOf(ctx, q, cafe); err != nil {
			return out, err
		}
	}
	rows, err := q.ManageItems(ctx, menu)
	if err != nil {
		return out, err
	}
	p, err := partsOf(ctx, q, menu)
	if err != nil {
		return out, err
	}

	var dishes []Dish
	for _, r := range rows {
		d := dishOfList(r)
		var shared *dish
		if d.SourceID != nil {
			if s, ok := cafeDishes[*d.SourceID]; ok {
				shared = &s
			}
		}
		// A copy of a cafe dish that the cafe menu took off is gone; one
		// the branch took off is shown as not offered here.
		hidden := !d.Active && shared != nil && shared.Active
		if (!d.Active && !hidden) || (shared != nil && !shared.Active) || !shown[d.ShownCategoryID] {
			continue
		}
		item := ManageItem{
			ManageItemContent: content(d, p.sizes[d.ID], p.options[d.ID]),
			ID:                d.ID,
			SoldOut:           d.SoldOut,
			Short:             []ManageShortIngredient{},
			Source:            sourceBranch,
			Changed:           []string{},
			Hidden:            hidden,
		}
		if shared != nil {
			c := content(*shared, cafeParts.sizes[shared.ID], cafeParts.options[shared.ID])
			item.Shared = &c
			item.Source = sourceShared
			if d.Changed != nil {
				item.Changed = d.Changed
			}
		}
		out.Items = append(out.Items, item)
		ids := make([]uuid.UUID, 0, len(item.Sizes))
		for _, s := range item.Sizes {
			ids = append(ids, s.ID)
		}
		dishes = append(dishes, Dish{Item: d.ID, Sizes: ids})
	}

	if m.stock == nil || len(dishes) == 0 {
		return out, nil
	}
	facts, err := m.stock.MenuFacts(ctx, tx, branch, dishes)
	if err != nil {
		return out, err
	}
	for i := range out.Items {
		f := facts[i]
		out.Items[i].HasRecipe = f.HasRecipe
		out.Items[i].Stock = f.Stock
		if f.Short != nil {
			out.Items[i].Short = f.Short
		}
	}
	return out, nil
}

// readUncopied is a branch's menu before it has one: the cafe menu's
// dishes as its copy would show them, under the cafe dishes' IDs, which a
// change of the branch's menu takes for its copy's. The stock knows no
// recipe of a dish that is not copied yet.
func (m *manage) readUncopied(ctx context.Context, tx db.Tx, cafe uuid.UUID) (ManageMenu, error) {
	out, err := m.readCafe(ctx, tx, cafe)
	for i := range out.Items {
		shared := out.Items[i].ManageItemContent
		out.Items[i].Shared = &shared
	}
	return out, err
}

// has says whether a branch changed a field of a cafe dish.
func has(changed []string, field string) bool {
	return slices.Contains(changed, field)
}
