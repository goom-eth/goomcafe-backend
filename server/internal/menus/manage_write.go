package menus

import (
	"context"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/menus/menusdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// The contract's limits on a dish.
const (
	descriptionMax = 500
	maxTags        = 8
	maxSizes       = 10
	maxOptions     = 20
)

// dietTags are the contract's DietTag values.
var dietTags = []string{"vegetarian", "vegan", "gluten_free", "dairy_free", "nut_free", "spicy", "halal", "kosher"}

// The option choices of the contract.
const (
	choiceOne  = "one"
	choiceMany = "many"
)

// --- What the dish window sends --------------------------------------------------------

type sizeIn struct {
	ID         *string `json:"id"`
	Name       string  `json:"name"`
	NameAm     *string `json:"name_am"`
	PriceCents *int64  `json:"price_cents"`
}

type optionIn struct {
	ID              *string `json:"id"`
	Name            string  `json:"name"`
	NameAm          *string `json:"name_am"`
	ExtraPriceCents *int64  `json:"extra_price_cents"`
}

type itemIn struct {
	CategoryID    string     `json:"category_id"`
	Name          string     `json:"name"`
	NameAm        *string    `json:"name_am"`
	Description   *string    `json:"description"`
	DescriptionAm *string    `json:"description_am"`
	PriceCents    *int64     `json:"price_cents"`
	Fasting       *bool      `json:"fasting"`
	Tags          []string   `json:"tags"`
	Popular       bool       `json:"popular"`
	Sizes         []sizeIn   `json:"sizes"`
	Options       []optionIn `json:"options"`
	OptionChoice  string     `json:"option_choice"`
}

// part is a size or an option as asked: its ID when it is one already.
type part struct {
	id     *uuid.UUID
	name   string
	nameAm *string
	cents  int64
}

// fields is a dish as asked, checked.
type fields struct {
	category      uuid.UUID
	name          string
	nameAm        *string
	description   *string
	descriptionAm *string
	price         int64
	fasting       *bool
	tags          []string
	popular       bool
	sizes         []part
	options       []part
	optionChoice  string
}

func optionalText(v *valid.Fields, field string, s *string) *string {
	if s == nil {
		return nil
	}
	t := v.Text(field, *s, descriptionMax)
	if t == "" {
		return nil
	}
	return &t
}

// readItem reads and checks the dish window's fields.
func readItem(w http.ResponseWriter, r *http.Request) (fields, error) {
	var req itemIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return fields{}, err
	}
	var v valid.Fields
	f := fields{
		category:      v.ID("category_id", req.CategoryID, "a category"),
		name:          v.Name("name", req.Name),
		nameAm:        v.OptionalName("name_am", req.NameAm),
		description:   optionalText(&v, "description", req.Description),
		descriptionAm: optionalText(&v, "description_am", req.DescriptionAm),
		popular:       req.Popular,
		optionChoice:  req.OptionChoice,
	}
	newPrice(&v, "price_cents", req.PriceCents)
	if req.PriceCents != nil {
		f.price = *req.PriceCents
	}
	// It need not be said: injera and other extras are neither.
	f.fasting = req.Fasting
	if len(req.Tags) > maxTags {
		v.Range("tags", int64(len(req.Tags)), 0, maxTags)
	}
	f.tags = []string{}
	for _, t := range req.Tags {
		switch {
		case !slices.Contains(dietTags, t):
			v.Add("tags", "invalid", "Not a diet tag.")
		case slices.Contains(f.tags, t):
			v.Add("tags", "duplicate", "Each tag may be named once.")
		default:
			f.tags = append(f.tags, t)
		}
	}
	slices.Sort(f.tags)
	if req.OptionChoice != choiceOne && req.OptionChoice != choiceMany {
		v.Add("option_choice", "invalid", "Must be one or many.")
	}
	if req.Sizes == nil {
		v.Add("sizes", "required", "This field is required: an empty list for none.")
	}
	if len(req.Sizes) > maxSizes {
		v.Range("sizes", int64(len(req.Sizes)), 0, maxSizes)
	}
	for _, s := range req.Sizes {
		p := part{name: v.Name("sizes.name", s.Name), nameAm: v.OptionalName("sizes.name_am", s.NameAm)}
		p.id = optionalID(&v, "sizes.id", s.ID)
		newPrice(&v, "sizes.price_cents", s.PriceCents)
		if s.PriceCents != nil {
			p.cents = *s.PriceCents
		}
		f.sizes = append(f.sizes, p)
	}
	if req.Options == nil {
		v.Add("options", "required", "This field is required: an empty list for none.")
	}
	if len(req.Options) > maxOptions {
		v.Range("options", int64(len(req.Options)), 0, maxOptions)
	}
	for _, o := range req.Options {
		p := part{name: v.Name("options.name", o.Name), nameAm: v.OptionalName("options.name_am", o.NameAm)}
		p.id = optionalID(&v, "options.id", o.ID)
		newPrice(&v, "options.extra_price_cents", o.ExtraPriceCents)
		if o.ExtraPriceCents != nil {
			p.cents = *o.ExtraPriceCents
		}
		f.options = append(f.options, p)
	}
	return f, v.Err()
}

func optionalID(v *valid.Fields, field string, s *string) *uuid.UUID {
	if s == nil {
		return nil
	}
	id := v.ID(field, *s, "one of the dish's")
	return &id
}

// --- Sizes and options ------------------------------------------------------------------

// partRow is a size or an option as stored, whichever it is.
type partRow struct {
	id       uuid.UUID
	sourceID *uuid.UUID
	name     string
	nameAm   *string
	cents    int64
	order    int32
	active   bool
}

// partStore reads and writes one kind of part: sizes or options.
type partStore struct {
	list   func(ctx context.Context, item uuid.UUID) ([]partRow, error)
	create func(ctx context.Context, menu, item uuid.UUID, source *uuid.UUID, p partRow) error
	update func(ctx context.Context, p partRow) error
}

func sizeStore(q *menusdb.Queries) partStore {
	return partStore{
		list: func(ctx context.Context, item uuid.UUID) ([]partRow, error) {
			rows, err := q.ManageSizes(ctx, item)
			out := make([]partRow, 0, len(rows))
			for _, s := range rows {
				out = append(out, partRow{s.ID, s.SourceID, s.Name, s.NameAm, s.PriceCents, s.SortOrder, s.Active})
			}
			return out, err
		},
		create: func(ctx context.Context, menu, item uuid.UUID, source *uuid.UUID, p partRow) error {
			return q.ManageCreateSize(ctx, menusdb.ManageCreateSizeParams{
				MenuID: menu, ItemID: item, SourceID: source, Name: p.name, NameAm: p.nameAm, PriceCents: p.cents, SortOrder: p.order,
			})
		},
		update: func(ctx context.Context, p partRow) error {
			return q.ManageUpdateSize(ctx, menusdb.ManageUpdateSizeParams{
				ID: p.id, SourceID: p.sourceID, Name: p.name, NameAm: p.nameAm, PriceCents: p.cents, SortOrder: p.order, Active: p.active,
			})
		},
	}
}

func optionStore(q *menusdb.Queries) partStore {
	return partStore{
		list: func(ctx context.Context, item uuid.UUID) ([]partRow, error) {
			rows, err := q.ManageOptions(ctx, item)
			out := make([]partRow, 0, len(rows))
			for _, o := range rows {
				out = append(out, partRow{o.ID, o.SourceID, o.Name, o.NameAm, o.ExtraPriceCents, o.SortOrder, o.Active})
			}
			return out, err
		},
		create: func(ctx context.Context, menu, item uuid.UUID, source *uuid.UUID, p partRow) error {
			return q.ManageCreateOption(ctx, menusdb.ManageCreateOptionParams{
				MenuID: menu, ItemID: item, SourceID: source, Name: p.name, NameAm: p.nameAm, ExtraPriceCents: p.cents, SortOrder: p.order,
			})
		},
		update: func(ctx context.Context, p partRow) error {
			return q.ManageUpdateOption(ctx, menusdb.ManageUpdateOptionParams{
				ID: p.id, SourceID: p.sourceID, Name: p.name, NameAm: p.nameAm, ExtraPriceCents: p.cents, SortOrder: p.order, Active: p.active,
			})
		},
	}
}

// shownParts are a dish's parts switched on, as the pages compare them.
func shownParts(rows []partRow) []part {
	var out []part
	for _, r := range rows {
		if r.active {
			id := r.id
			out = append(out, part{id: &id, name: r.name, nameAm: r.nameAm, cents: r.cents})
		}
	}
	return out
}

// sameParts says whether two lists hold the same names and prices, in order.
func sameParts(a, b []part) bool {
	return slices.EqualFunc(a, b, func(x, y part) bool {
		return x.name == y.name && eqText(x.nameAm, y.nameAm) && x.cents == y.cents
	})
}

func eqText(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// applyParts makes a dish's parts what was asked: one named by an ID of the
// dish is changed in place, one without is added, and one left out is
// switched off. Orders point at sizes, so nothing is deleted.
func applyParts(ctx context.Context, s partStore, menu, item uuid.UUID, want []part) error {
	have, err := s.list(ctx, item)
	if err != nil {
		return err
	}
	kept := map[uuid.UUID]bool{}
	for i, w := range want {
		var found *partRow
		if w.id != nil {
			for j := range have {
				if have[j].id == *w.id && !kept[have[j].id] {
					found = &have[j]
					break
				}
			}
		}
		next := partRow{name: w.name, nameAm: w.nameAm, cents: w.cents, order: int32(i), active: true}
		if found == nil {
			if err := s.create(ctx, menu, item, nil, next); err != nil {
				return err
			}
			continue
		}
		kept[found.id] = true
		next.id, next.sourceID = found.id, found.sourceID
		if err := s.update(ctx, next); err != nil {
			return err
		}
	}
	for _, h := range have {
		if h.active && !kept[h.id] {
			h.active = false
			if err := s.update(ctx, h); err != nil {
				return err
			}
		}
	}
	return nil
}

// followParts makes a copy's parts the cafe dish's: each cafe part switched
// on has its copy (made when missing), and the copy's other parts are
// switched off.
func followParts(ctx context.Context, s partStore, copyMenu, copyItem, cafeItem uuid.UUID) error {
	cafe, err := s.list(ctx, cafeItem)
	if err != nil {
		return err
	}
	have, err := s.list(ctx, copyItem)
	if err != nil {
		return err
	}
	kept := map[uuid.UUID]bool{}
	for _, c := range cafe {
		if !c.active {
			continue
		}
		source := c.id
		next := partRow{sourceID: &source, name: c.name, nameAm: c.nameAm, cents: c.cents, order: c.order, active: true}
		i := slices.IndexFunc(have, func(h partRow) bool { return h.sourceID != nil && *h.sourceID == c.id })
		if i < 0 {
			if err := s.create(ctx, copyMenu, copyItem, &source, next); err != nil {
				return err
			}
			continue
		}
		kept[have[i].id] = true
		next.id = have[i].id
		if have[i] != next {
			if err := s.update(ctx, next); err != nil {
				return err
			}
		}
	}
	for _, h := range have {
		if h.active && !kept[h.id] {
			h.active = false
			if err := s.update(ctx, h); err != nil {
				return err
			}
		}
	}
	return nil
}

// --- Writing a dish ---------------------------------------------------------------------

// write saves a dish's fields as they are in d.
func write(ctx context.Context, q *menusdb.Queries, d dish) error {
	changed := d.Changed
	if changed == nil {
		changed = []string{}
	}
	tags := d.Tags
	if tags == nil {
		tags = []string{}
	}
	return q.ManageUpdateItem(ctx, menusdb.ManageUpdateItemParams{
		ID: d.ID, CategoryID: d.CategoryID, Name: d.Name, NameAm: d.NameAm, Description: d.Description,
		DescriptionAm: d.DescriptionAm, PriceCents: d.PriceCents, Photo: d.Photo, Fasting: d.Fasting,
		Tags: tags, Popular: d.Popular, OptionChoice: d.OptionChoice, Changed: changed, Active: d.Active,
	})
}

// set puts the asked fields on a dish; category is the dish's own menu's
// category.
func set(d dish, f fields, category uuid.UUID) dish {
	d.CategoryID, d.ShownCategoryID = category, f.category
	d.Name, d.NameAm, d.Description, d.DescriptionAm = f.name, f.nameAm, f.description, f.descriptionAm
	d.PriceCents, d.Fasting, d.Tags, d.Popular, d.OptionChoice = f.price, f.fasting, f.tags, f.popular, f.optionChoice
	return d
}

// changes are the fields of a dish that differ between two versions, for the
// audit log.
func changes(before, after dish) audit.Details {
	return audit.Details{}.
		Change("category_id", before.CategoryID, after.CategoryID).
		Change("name", before.Name, after.Name).
		Change("name_am", before.NameAm, after.NameAm).
		Change("description", before.Description, after.Description).
		Change("description_am", before.DescriptionAm, after.DescriptionAm).
		Change("price_cents", before.PriceCents, after.PriceCents).
		Change("photo", before.Photo, after.Photo).
		Change("fasting", before.Fasting, after.Fasting).
		Change("tags", orNone(before.Tags), orNone(after.Tags)).
		Change("popular", before.Popular, after.Popular).
		Change("option_choice", before.OptionChoice, after.OptionChoice).
		Change("changed", orNone(before.Changed), orNone(after.Changed)).
		Change("sold_out", before.SoldOut, after.SoldOut).
		Change("active", before.Active, after.Active)
}

func orNone(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// follow writes a cafe dish into one branch's copy of it, except the fields
// the branch changed. It answers whether the copy changed.
func (m *manage) follow(ctx context.Context, tx db.Tx, cafe dish, c dish) (bool, error) {
	q := menusdb.New(tx)
	next := c
	if !has(c.Changed, fieldCategory) {
		cat, err := q.CopyCategoryOf(ctx, menusdb.CopyCategoryOfParams{MenuID: c.MenuID, SourceID: &cafe.CategoryID})
		if err != nil && !db.IsNoRows(err) {
			return false, err
		}
		if err == nil {
			next.CategoryID = cat
		}
	}
	take := func(field string, apply func()) {
		if !has(c.Changed, field) {
			apply()
		}
	}
	take(fieldName, func() { next.Name = cafe.Name })
	take(fieldNameAm, func() { next.NameAm = cafe.NameAm })
	take(fieldDescription, func() { next.Description = cafe.Description })
	take(fieldDescriptionAm, func() { next.DescriptionAm = cafe.DescriptionAm })
	take(fieldPrice, func() { next.PriceCents = cafe.PriceCents })
	take(fieldFasting, func() { next.Fasting = cafe.Fasting })
	take(fieldTags, func() { next.Tags = cafe.Tags })
	take(fieldPopular, func() { next.Popular = cafe.Popular })
	take(fieldOptionChoice, func() { next.OptionChoice = cafe.OptionChoice })
	take(fieldPhoto, func() { next.Photo = cafe.Photo })
	if !cafe.Active {
		next.Active = false
	}
	if !has(c.Changed, fieldSizes) {
		if err := followParts(ctx, sizeStore(q), c.MenuID, c.ID, cafe.ID); err != nil {
			return false, err
		}
	}
	if !has(c.Changed, fieldOptions) {
		if err := followParts(ctx, optionStore(q), c.MenuID, c.ID, cafe.ID); err != nil {
			return false, err
		}
	}
	details := changes(c, next)
	if len(details) == 0 {
		return false, nil
	}
	if err := write(ctx, q, next); err != nil {
		return false, err
	}
	details["follows"] = cafe.ID
	return true, m.audit.Record(ctx, tx, audit.Entry{
		Action: actionItemUpdated, ThingType: thingItem, ThingID: c.ID, BranchID: *c.BranchID, Details: details,
	})
}

// followAll writes a cafe dish into every copy of it, and tells the
// branches whose copy changed.
func (m *manage) followAll(ctx context.Context, tx db.Tx, cafe dish) error {
	rows, err := menusdb.New(tx).CopiesOfItem(ctx, &cafe.ID)
	if err != nil {
		return err
	}
	var told []uuid.UUID
	for _, r := range rows {
		c := dishOfCopy(r)
		if c.BranchID == nil {
			continue
		}
		moved, err := m.follow(ctx, tx, cafe, c)
		if err != nil {
			return err
		}
		if moved {
			told = append(told, *c.BranchID)
		}
	}
	return m.menuChanged(ctx, tx, told...)
}

// --- The cafe menu's categories --------------------------------------------------------

// cafeCategory is a category of the cafe menu switched on, locked by the
// cafe menu's lock.
func cafeCategory(ctx context.Context, q *menusdb.Queries, cafe, id uuid.UUID) (menusdb.ManageCategoriesRow, error) {
	cats, err := q.ManageCategories(ctx, cafe)
	if err != nil {
		return menusdb.ManageCategoriesRow{}, err
	}
	for _, c := range cats {
		if c.ID == id && c.Active {
			return c, nil
		}
	}
	return menusdb.ManageCategoriesRow{}, apierr.NotFound("There is no such category on the cafe menu.")
}

// saveCategory writes a cafe category, and the same into every copy of it.
func saveCategory(ctx context.Context, q *menusdb.Queries, c menusdb.ManageCategoriesRow) error {
	if _, err := q.UpdateCategory(ctx, menusdb.UpdateCategoryParams{
		ID: c.ID, Name: c.Name, NameAm: c.NameAm, SortOrder: c.SortOrder, Active: c.Active,
	}); err != nil {
		return err
	}
	return q.SyncCopyCategories(ctx, menusdb.SyncCopyCategoriesParams{
		SourceID: &c.ID, Name: c.Name, NameAm: c.NameAm, SortOrder: c.SortOrder, Active: c.Active,
	})
}

// branchesOf are the branches of the copies.
func branchesOf(copies []menusdb.CafeCopiesRow) []uuid.UUID {
	out := make([]uuid.UUID, 0, len(copies))
	for _, c := range copies {
		if c.BranchID != nil {
			out = append(out, *c.BranchID)
		}
	}
	return out
}

// cafeWrite runs a change of the cafe menu, then answers with the cafe menu.
func (m *manage) cafeWrite(w http.ResponseWriter, r *http.Request, status int, change func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error)) error {
	ctx := r.Context()
	var out ManageMenu
	var added uuid.UUID
	err := m.db.InTx(ctx, func(tx db.Tx) error {
		cafe, err := m.cafeMenu(ctx, tx)
		if err != nil {
			return err
		}
		if added, err = change(ctx, tx, cafe); err != nil {
			return err
		}
		if m.stock != nil {
			if err := m.stock.FollowRecipes(ctx, tx, nil); err != nil {
				return err
			}
		}
		out, err = m.readCafe(ctx, tx, cafe)
		return err
	})
	if err != nil {
		return err
	}
	if added != uuid.Nil {
		return httpx.JSON(w, status, ManageMenuAdded{ManageMenu: out, AddedID: added})
	}
	return httpx.JSON(w, status, out)
}

// getCafe reads the cafe menu; before it is made, it has nothing.
func (m *manage) getCafe(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	out := emptyMenu()
	err := m.db.InSnapshot(ctx, func(tx db.Tx) error {
		cafe, found, err := findCafe(ctx, menusdb.New(tx))
		if err != nil || !found {
			return err
		}
		out, err = m.readCafe(ctx, tx, cafe)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func emptyMenu() ManageMenu {
	return ManageMenu{Categories: []ManageCategory{}, Items: []ManageItem{}}
}

type categoryNames struct {
	Name   string  `json:"name"`
	NameAm *string `json:"name_am"`
	// Kind left out: food for a new category, as it was for one that is there.
	Kind *string `json:"kind"`
}

func readCategory(w http.ResponseWriter, r *http.Request) (categoryNames, error) {
	var req categoryNames
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return req, err
	}
	var v valid.Fields
	req.Name = v.Name("name", req.Name)
	req.NameAm = v.OptionalName("name_am", req.NameAm)
	if req.Kind != nil && *req.Kind != kindFood && *req.Kind != kindDrink {
		v.Add("kind", "invalid", "Must be food or drink.")
	}
	return req, v.Err()
}

// addCategory adds a category last on the cafe menu, and on every copy.
func (m *manage) addCategory(w http.ResponseWriter, r *http.Request) error {
	asked, err := readCategory(w, r)
	if err != nil {
		return err
	}
	kind := kindFood
	if asked.Kind != nil {
		kind = *asked.Kind
	}
	return m.cafeWrite(w, r, http.StatusCreated, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		order, err := q.NextCategorySortOrder(ctx, cafe)
		if err != nil {
			return uuid.Nil, err
		}
		c, err := q.CreateCategory(ctx, menusdb.CreateCategoryParams{MenuID: cafe, Name: asked.Name, NameAm: asked.NameAm, SortOrder: order})
		if err != nil {
			return uuid.Nil, err
		}
		if err := q.SetCategoryKind(ctx, menusdb.SetCategoryKindParams{ID: c.ID, Kind: kind}); err != nil {
			return uuid.Nil, err
		}
		copies, err := m.copies(ctx, tx, cafe)
		if err != nil {
			return uuid.Nil, err
		}
		for _, k := range copies {
			if err := q.CopyNewCategories(ctx, menusdb.CopyNewCategoriesParams{CopyID: k.ID, SharedID: cafe}); err != nil {
				return uuid.Nil, err
			}
		}
		details := audit.Details{}.Change("menu_id", nil, cafe).Change("name", nil, c.Name).Change("sort_order", nil, c.SortOrder).Change("kind", nil, kind)
		if asked.NameAm != nil {
			details.Change("name_am", nil, *asked.NameAm)
		}
		return uuid.Nil, m.audit.Record(ctx, tx, audit.Entry{Action: actionCategoryCreated, ThingType: thingCategory, ThingID: c.ID, Details: details})
	})
}

// renameCategory renames a cafe category, or says whether it holds food or
// drinks, in every branch.
func (m *manage) renameCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "category_id")
	if err != nil {
		return err
	}
	asked, err := readCategory(w, r)
	if err != nil {
		return err
	}
	return m.cafeWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		c, err := cafeCategory(ctx, q, cafe, id)
		if err != nil {
			return uuid.Nil, err
		}
		before := c
		c.Name, c.NameAm = asked.Name, asked.NameAm
		if asked.Kind != nil {
			c.Kind = *asked.Kind
		}
		if err := saveCategory(ctx, q, c); err != nil {
			return uuid.Nil, err
		}
		if err := q.SetCategoryKind(ctx, menusdb.SetCategoryKindParams{ID: c.ID, Kind: c.Kind}); err != nil {
			return uuid.Nil, err
		}
		copies, err := m.copies(ctx, tx, cafe)
		if err != nil {
			return uuid.Nil, err
		}
		if err := m.menuChanged(ctx, tx, branchesOf(copies)...); err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.audit.Record(ctx, tx, audit.Entry{
			Action: actionCategoryUpdated, ThingType: thingCategory, ThingID: c.ID,
			Details: audit.Details{}.Change("name", before.Name, c.Name).Change("name_am", before.NameAm, c.NameAm).
				Change("kind", before.Kind, c.Kind),
		})
	})
}

// removeCategory switches a cafe category off, and every copy of it, after
// moving their dishes to another.
func (m *manage) removeCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "category_id")
	if err != nil {
		return err
	}
	var moveTo *uuid.UUID
	if s := r.URL.Query().Get("move_to"); s != "" {
		var v valid.Fields
		to := v.ID("move_to", s, "a category")
		if err := v.Err(); err != nil {
			return err
		}
		moveTo = &to
	}
	return m.cafeWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		c, err := cafeCategory(ctx, q, cafe, id)
		if err != nil {
			return uuid.Nil, err
		}
		copies, err := m.copies(ctx, tx, cafe)
		if err != nil {
			return uuid.Nil, err
		}
		details := audit.Details{}.Change("active", true, false)
		if moveTo == nil {
			n, err := q.ActiveItemsIn(ctx, c.ID)
			if err != nil {
				return uuid.Nil, err
			}
			if n > 0 {
				return uuid.Nil, apierr.Conflict(CodeCategoryNotEmpty, "The category has dishes. Say where they go.")
			}
		} else {
			if *moveTo == c.ID {
				return uuid.Nil, notOnCafeMenu()
			}
			if _, err := cafeCategory(ctx, q, cafe, *moveTo); err != nil {
				return uuid.Nil, notOnCafeMenu()
			}
			if err := q.MoveItemsTo(ctx, menusdb.MoveItemsToParams{FromID: c.ID, ToID: *moveTo}); err != nil {
				return uuid.Nil, err
			}
			for _, k := range copies {
				from, errFrom := q.CopyCategoryOf(ctx, menusdb.CopyCategoryOfParams{MenuID: k.ID, SourceID: &c.ID})
				to, errTo := q.CopyCategoryOf(ctx, menusdb.CopyCategoryOfParams{MenuID: k.ID, SourceID: moveTo})
				if db.IsNoRows(errFrom) || db.IsNoRows(errTo) {
					continue
				}
				if errFrom != nil {
					return uuid.Nil, errFrom
				}
				if errTo != nil {
					return uuid.Nil, errTo
				}
				if err := q.MoveItemsTo(ctx, menusdb.MoveItemsToParams{FromID: from, ToID: to}); err != nil {
					return uuid.Nil, err
				}
			}
			details["moved_to"] = *moveTo
		}
		c.Active = false
		if err := saveCategory(ctx, q, c); err != nil {
			return uuid.Nil, err
		}
		if err := m.menuChanged(ctx, tx, branchesOf(copies)...); err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.audit.Record(ctx, tx, audit.Entry{Action: actionCategoryUpdated, ThingType: thingCategory, ThingID: c.ID, Details: details})
	})
}

func notOnCafeMenu() error {
	var v valid.Fields
	v.Add("move_to", "not_found", "Must be another category of the cafe menu.")
	return v.Err()
}

type categoryOrder struct {
	IDs []string `json:"ids"`
}

// orderCategories puts the cafe categories in the order asked, in every
// branch.
func (m *manage) orderCategories(w http.ResponseWriter, r *http.Request) error {
	var req categoryOrder
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	ids := make([]uuid.UUID, 0, len(req.IDs))
	for _, s := range req.IDs {
		ids = append(ids, v.ID("ids", s, "a category"))
	}
	if err := v.Err(); err != nil {
		return err
	}
	return m.cafeWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		cats, err := q.ManageCategories(ctx, cafe)
		if err != nil {
			return uuid.Nil, err
		}
		var on []menusdb.ManageCategoriesRow
		for _, c := range cats {
			if c.Active {
				on = append(on, c)
			}
		}
		if len(on) != len(ids) || !everyOnce(on, ids) {
			var v valid.Fields
			v.Add("ids", "invalid", "Name every category of the cafe menu once.")
			return uuid.Nil, v.Err()
		}
		before := map[uuid.UUID]int32{}
		for _, c := range on {
			before[c.ID] = c.SortOrder
		}
		for i, id := range ids {
			c := on[slices.IndexFunc(on, func(c menusdb.ManageCategoriesRow) bool { return c.ID == id })]
			if c.SortOrder == int32(i) {
				continue
			}
			c.SortOrder = int32(i)
			if err := saveCategory(ctx, q, c); err != nil {
				return uuid.Nil, err
			}
			if err := m.audit.Record(ctx, tx, audit.Entry{
				Action: actionCategoryUpdated, ThingType: thingCategory, ThingID: c.ID,
				Details: audit.Details{}.Change("sort_order", before[c.ID], c.SortOrder),
			}); err != nil {
				return uuid.Nil, err
			}
		}
		copies, err := m.copies(ctx, tx, cafe)
		if err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.menuChanged(ctx, tx, branchesOf(copies)...)
	})
}

func everyOnce(on []menusdb.ManageCategoriesRow, ids []uuid.UUID) bool {
	seen := map[uuid.UUID]bool{}
	for _, id := range ids {
		if seen[id] || !slices.ContainsFunc(on, func(c menusdb.ManageCategoriesRow) bool { return c.ID == id }) {
			return false
		}
		seen[id] = true
	}
	return true
}

// --- The cafe menu's dishes -------------------------------------------------------------

// cafeDish is a dish of the cafe menu switched on, locked.
func cafeDish(ctx context.Context, q *menusdb.Queries, cafe, id uuid.UUID) (dish, error) {
	got, err := q.ManageItemForUpdate(ctx, id)
	if db.IsNoRows(err) || (err == nil && (got.MenuID != cafe || !got.Active)) {
		return dish{}, apierr.NotFound("There is no such dish on the cafe menu.")
	}
	if err != nil {
		return dish{}, err
	}
	return dishOfLocked(got), nil
}

// addCafeItem adds a dish to the cafe menu, and to every branch's copy.
func (m *manage) addCafeItem(w http.ResponseWriter, r *http.Request) error {
	f, err := readItem(w, r)
	if err != nil {
		return err
	}
	return m.cafeWrite(w, r, http.StatusCreated, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		if _, err := cafeCategory(ctx, q, cafe, f.category); err != nil {
			return uuid.Nil, categoryNotOnMenu()
		}
		id, err := createDish(ctx, q, cafe, f.category, nil, f)
		if err != nil {
			return uuid.Nil, err
		}
		if err := m.audit.Record(ctx, tx, audit.Entry{
			Action: actionItemCreated, ThingType: thingItem, ThingID: id,
			Details: audit.Details{}.Change("menu_id", nil, cafe).Change("name", nil, f.name).Change("price_cents", nil, f.price),
		}); err != nil {
			return uuid.Nil, err
		}
		copies, err := m.copies(ctx, tx, cafe)
		if err != nil {
			return uuid.Nil, err
		}
		var told []uuid.UUID
		for _, k := range copies {
			added, err := q.CopyNewCafeItems(ctx, menusdb.CopyNewCafeItemsParams{CopyID: k.ID, SharedID: cafe})
			if err != nil {
				return uuid.Nil, err
			}
			for _, c := range added {
				if err := followParts(ctx, sizeStore(q), k.ID, c, id); err != nil {
					return uuid.Nil, err
				}
				if err := followParts(ctx, optionStore(q), k.ID, c, id); err != nil {
					return uuid.Nil, err
				}
				if err := m.audit.Record(ctx, tx, audit.Entry{
					Action: actionItemCreated, ThingType: thingItem, ThingID: c, BranchID: *k.BranchID,
					Details: audit.Details{"follows": id},
				}); err != nil {
					return uuid.Nil, err
				}
			}
			if len(added) > 0 {
				told = append(told, *k.BranchID)
			}
		}
		return id, m.menuChanged(ctx, tx, told...)
	})
}

func categoryNotOnMenu() error {
	var v valid.Fields
	v.Add("category_id", "not_found", "There is no such category on this menu.")
	return v.Err()
}

// createDish adds a dish, last in its category, with its parts.
func createDish(ctx context.Context, q *menusdb.Queries, menu, category uuid.UUID, source *uuid.UUID, f fields) (uuid.UUID, error) {
	order, err := q.NextItemSortOrder(ctx, category)
	if err != nil {
		return uuid.Nil, err
	}
	id, err := q.ManageCreateItem(ctx, menusdb.ManageCreateItemParams{
		MenuID: menu, CategoryID: category, SourceID: source, Name: f.name, NameAm: f.nameAm,
		Description: f.description, DescriptionAm: f.descriptionAm, PriceCents: f.price, Fasting: f.fasting,
		Tags: f.tags, Popular: f.popular, OptionChoice: f.optionChoice, SortOrder: order,
	})
	if err != nil {
		return uuid.Nil, err
	}
	if err := applyParts(ctx, sizeStore(q), menu, id, f.sizes); err != nil {
		return uuid.Nil, err
	}
	return id, applyParts(ctx, optionStore(q), menu, id, f.options)
}

// saveCafeItem saves a cafe dish, then what each branch has not changed of
// it.
func (m *manage) saveCafeItem(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return err
	}
	f, err := readItem(w, r)
	if err != nil {
		return err
	}
	return m.cafeWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		d, err := cafeDish(ctx, q, cafe, id)
		if err != nil {
			return uuid.Nil, err
		}
		if _, err := cafeCategory(ctx, q, cafe, f.category); err != nil {
			return uuid.Nil, categoryNotOnMenu()
		}
		next := set(d, f, f.category)
		if err := write(ctx, q, next); err != nil {
			return uuid.Nil, err
		}
		if err := applyParts(ctx, sizeStore(q), cafe, id, f.sizes); err != nil {
			return uuid.Nil, err
		}
		if err := applyParts(ctx, optionStore(q), cafe, id, f.options); err != nil {
			return uuid.Nil, err
		}
		details := changes(d, next)
		details["saved"] = true // sizes and options may have changed alone
		if err := m.audit.Record(ctx, tx, audit.Entry{Action: actionItemUpdated, ThingType: thingItem, ThingID: id, Details: details}); err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.followAll(ctx, tx, next)
	})
}

// removeCafeItem switches a cafe dish off, and every copy of it.
func (m *manage) removeCafeItem(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return err
	}
	return m.cafeWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		d, err := cafeDish(ctx, q, cafe, id)
		if err != nil {
			return uuid.Nil, err
		}
		next := d
		next.Active = false
		if err := write(ctx, q, next); err != nil {
			return uuid.Nil, err
		}
		if err := m.audit.Record(ctx, tx, audit.Entry{Action: actionItemUpdated, ThingType: thingItem, ThingID: id, Details: changes(d, next)}); err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.followAll(ctx, tx, next)
	})
}

// --- A branch's menu --------------------------------------------------------------------

// reachBranch refuses a branch of the address that is not the caller's, as
// not found, before a body is read: another branch learns nothing of what
// it would have refused (guarantee 3).
func reachBranch(r *http.Request) error {
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	return access.RequireBranch(r.Context(), branch)
}

// branchWrite runs a change of a branch's menu, then answers with it. The
// branch is the one of the address; a manager's other branch is not found.
func (m *manage) branchWrite(w http.ResponseWriter, r *http.Request, status int, change func(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (uuid.UUID, error)) error {
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	var out ManageMenu
	var added uuid.UUID
	err = m.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		exists, err := q.BranchExists(ctx, branch)
		if err != nil {
			return err
		}
		if !exists {
			return apierr.NotFound("There is no such branch.")
		}
		cafe, err := m.cafeMenu(ctx, tx)
		if err != nil {
			return err
		}
		menu, err := m.copyOf(ctx, tx, cafe, branch)
		if err != nil {
			return err
		}
		if added, err = change(ctx, tx, cafe, branch, menu.ID); err != nil {
			return err
		}
		if m.stock != nil {
			if err := m.stock.FollowRecipes(ctx, tx, &branch); err != nil {
				return err
			}
		}
		out, err = m.readBranch(ctx, tx, cafe, branch, menu.ID)
		return err
	})
	if err != nil {
		return err
	}
	if added != uuid.Nil {
		return httpx.JSON(w, status, ManageMenuAdded{ManageMenu: out, AddedID: added})
	}
	return httpx.JSON(w, status, out)
}

// getBranch reads a branch's menu. A branch with no menu yet is shown the
// cafe menu as its copy would be: the copy is made by its first change.
func (m *manage) getBranch(w http.ResponseWriter, r *http.Request) error {
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	out := emptyMenu()
	err = m.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		exists, err := q.BranchExists(ctx, branch)
		if err != nil {
			return err
		}
		if !exists {
			return apierr.NotFound("There is no such branch.")
		}
		cafe, found, err := findCafe(ctx, q)
		if err != nil {
			return err
		}
		menu, err := q.GetBranchMenu(ctx, &branch)
		switch {
		case db.IsNoRows(err) && found:
			out, err = m.readUncopied(ctx, tx, cafe)
			return err
		case db.IsNoRows(err):
			return nil
		case err != nil:
			return err
		}
		out, err = m.readBranch(ctx, tx, cafe, branch, menu.ID)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// branchDish is a dish of the branch's menu, locked. A cafe dish's ID names
// the branch's copy of it: the ID the branch's menu showed before it had a
// copy.
func branchDish(ctx context.Context, q *menusdb.Queries, menu uuid.UUID, r *http.Request) (dish, error) {
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return dish{}, err
	}
	got, err := q.ManageItemForUpdate(ctx, id)
	if err == nil && got.MenuID != menu && got.SourceID == nil {
		copies, err := q.CopiesOfItem(ctx, &id)
		if err != nil {
			return dish{}, err
		}
		for _, c := range copies {
			if c.MenuID == menu {
				return dishOfCopy(c), nil
			}
		}
	}
	if db.IsNoRows(err) || (err == nil && got.MenuID != menu) {
		return dish{}, apierr.NotFound("There is no such dish on this branch's menu.")
	}
	if err != nil {
		return dish{}, err
	}
	return dishOfLocked(got), nil
}

// branchCategory is the branch menu's category for a category of the pages:
// its copy of a cafe category, or one of its own menu.
func branchCategory(ctx context.Context, q *menusdb.Queries, menu, shown uuid.UUID) (uuid.UUID, error) {
	id, err := q.CopyCategoryOf(ctx, menusdb.CopyCategoryOfParams{MenuID: menu, SourceID: &shown})
	if err == nil || !db.IsNoRows(err) {
		return id, err
	}
	cats, err := q.ManageCategories(ctx, menu)
	if err != nil {
		return uuid.Nil, err
	}
	for _, c := range cats {
		if c.ID == shown && c.Active {
			return c.ID, nil
		}
	}
	return uuid.Nil, categoryNotOnMenu()
}

// addBranchItem adds a dish that only this branch serves.
func (m *manage) addBranchItem(w http.ResponseWriter, r *http.Request) error {
	if err := reachBranch(r); err != nil {
		return err
	}
	f, err := readItem(w, r)
	if err != nil {
		return err
	}
	return m.branchWrite(w, r, http.StatusCreated, func(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		category, err := branchCategory(ctx, q, menu, f.category)
		if err != nil {
			return uuid.Nil, err
		}
		id, err := createDish(ctx, q, menu, category, nil, f)
		if err != nil {
			return uuid.Nil, err
		}
		if err := m.audit.Record(ctx, tx, audit.Entry{
			Action: actionItemCreated, ThingType: thingItem, ThingID: id, BranchID: branch,
			Details: audit.Details{}.Change("menu_id", nil, menu).Change("name", nil, f.name).Change("price_cents", nil, f.price),
		}); err != nil {
			return uuid.Nil, err
		}
		return id, m.menuChanged(ctx, tx, branch)
	})
}

// sharedOf is the cafe dish a copy came from, locked; nil for a branch's
// own dish.
func sharedOf(ctx context.Context, q *menusdb.Queries, d dish) (*dish, error) {
	if d.SourceID == nil {
		return nil, nil
	}
	got, err := q.ManageItemForUpdate(ctx, *d.SourceID)
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	s := dishOfLocked(got)
	return &s, nil
}

// saveBranchItem saves a dish of the branch. On a cafe dish, each field that
// now differs from the cafe's is the branch's change; one set back to the
// cafe's follows it again.
func (m *manage) saveBranchItem(w http.ResponseWriter, r *http.Request) error {
	if err := reachBranch(r); err != nil {
		return err
	}
	f, err := readItem(w, r)
	if err != nil {
		return err
	}
	return m.branchWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		d, err := branchDish(ctx, q, menu, r)
		if err != nil {
			return uuid.Nil, err
		}
		category, err := branchCategory(ctx, q, menu, f.category)
		if err != nil {
			return uuid.Nil, err
		}
		shared, err := sharedOf(ctx, q, d)
		if err != nil {
			return uuid.Nil, err
		}
		next := set(d, f, category)
		if shared != nil {
			if next.Changed, err = differences(ctx, q, *shared, f, d.Changed); err != nil {
				return uuid.Nil, err
			}
		}
		if err := write(ctx, q, next); err != nil {
			return uuid.Nil, err
		}
		for _, k := range []struct {
			field string
			store partStore
			want  []part
		}{{fieldSizes, sizeStore(q), f.sizes}, {fieldOptions, optionStore(q), f.options}} {
			if shared != nil && !has(next.Changed, k.field) {
				err = followParts(ctx, k.store, menu, d.ID, shared.ID)
			} else {
				err = applyParts(ctx, k.store, menu, d.ID, k.want)
			}
			if err != nil {
				return uuid.Nil, err
			}
		}
		details := changes(d, next)
		details["saved"] = true
		if err := m.audit.Record(ctx, tx, audit.Entry{Action: actionItemUpdated, ThingType: thingItem, ThingID: d.ID, BranchID: branch, Details: details}); err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.menuChanged(ctx, tx, branch)
	})
}

// sameFasting reports whether two dishes say the same of fasting; nil says
// nothing.
func sameFasting(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// differences are the fields of the asked dish that differ from the cafe
// dish: the branch's changes. Its own photo stays a change.
func differences(ctx context.Context, q *menusdb.Queries, cafe dish, f fields, before []string) ([]string, error) {
	out := []string{}
	add := func(field string, differs bool) {
		if differs {
			out = append(out, field)
		}
	}
	add(fieldCategory, f.category != cafe.CategoryID)
	add(fieldName, f.name != cafe.Name)
	add(fieldNameAm, !eqText(f.nameAm, cafe.NameAm))
	add(fieldDescription, !eqText(f.description, cafe.Description))
	add(fieldDescriptionAm, !eqText(f.descriptionAm, cafe.DescriptionAm))
	add(fieldPrice, f.price != cafe.PriceCents)
	add(fieldFasting, !sameFasting(f.fasting, cafe.Fasting))
	add(fieldTags, !slices.Equal(f.tags, orNone(cafe.Tags)))
	add(fieldPopular, f.popular != cafe.Popular)
	sizes, err := sizeStore(q).list(ctx, cafe.ID)
	if err != nil {
		return nil, err
	}
	add(fieldSizes, !sameParts(f.sizes, shownParts(sizes)))
	options, err := optionStore(q).list(ctx, cafe.ID)
	if err != nil {
		return nil, err
	}
	add(fieldOptions, !sameParts(f.options, shownParts(options)))
	add(fieldOptionChoice, f.optionChoice != cafe.OptionChoice)
	add(fieldPhoto, has(before, fieldPhoto))
	return out, nil
}

// removeBranchItem stops offering a dish here: a cafe dish is hidden, the
// branch's own switched off.
func (m *manage) removeBranchItem(w http.ResponseWriter, r *http.Request) error {
	return m.branchWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		d, err := branchDish(ctx, q, menu, r)
		if err != nil || !d.Active {
			return uuid.Nil, err
		}
		next := d
		next.Active = false
		if err := write(ctx, q, next); err != nil {
			return uuid.Nil, err
		}
		if err := m.audit.Record(ctx, tx, audit.Entry{Action: actionItemUpdated, ThingType: thingItem, ThingID: d.ID, BranchID: branch, Details: changes(d, next)}); err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.menuChanged(ctx, tx, branch)
	})
}

type restoreIn struct {
	What string `json:"what"`
}

// The answers of a restore, as the contract lists them.
const (
	restoreOffer  = "offer"
	restoreShared = "shared"
)

// restoreBranchItem offers a hidden cafe dish again, or drops the branch's
// changes to it.
func (m *manage) restoreBranchItem(w http.ResponseWriter, r *http.Request) error {
	if err := reachBranch(r); err != nil {
		return err
	}
	var req restoreIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.What != restoreOffer && req.What != restoreShared {
		var v valid.Fields
		v.Add("what", "invalid", "Must be offer or shared.")
		return v.Err()
	}
	return m.branchWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		d, err := branchDish(ctx, q, menu, r)
		if err != nil {
			return uuid.Nil, err
		}
		shared, err := sharedOf(ctx, q, d)
		if err != nil {
			return uuid.Nil, err
		}
		if shared == nil || !shared.Active {
			return uuid.Nil, apierr.Conflict(apierr.CodeConflict, "This is not a dish of the cafe menu.")
		}
		d.BranchID = &branch
		if req.What == restoreOffer {
			if d.Active {
				return uuid.Nil, nil
			}
			next := d
			next.Active = true
			if err := write(ctx, q, next); err != nil {
				return uuid.Nil, err
			}
			if err := m.audit.Record(ctx, tx, audit.Entry{Action: actionItemUpdated, ThingType: thingItem, ThingID: d.ID, BranchID: branch, Details: changes(d, next)}); err != nil {
				return uuid.Nil, err
			}
			return uuid.Nil, m.menuChanged(ctx, tx, branch)
		}
		// Follow the cafe menu again in every field.
		cleared := d
		cleared.Changed = []string{}
		if err := write(ctx, q, cleared); err != nil {
			return uuid.Nil, err
		}
		if err := m.audit.Record(ctx, tx, audit.Entry{
			Action: actionItemUpdated, ThingType: thingItem, ThingID: d.ID, BranchID: branch,
			Details: audit.Details{}.Change("changed", orNone(d.Changed), []string{}),
		}); err != nil {
			return uuid.Nil, err
		}
		if _, err := m.follow(ctx, tx, *shared, cleared); err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.menuChanged(ctx, tx, branch)
	})
}

type soldOutIn struct {
	SoldOut *bool `json:"sold_out"`
}

// soldOut marks a dish sold out in this branch, or back: the waiter app's
// mark.
func (m *manage) soldOut(w http.ResponseWriter, r *http.Request) error {
	if err := reachBranch(r); err != nil {
		return err
	}
	var req soldOutIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.SoldOut == nil {
		var v valid.Fields
		v.Add("sold_out", "required", "This field is required.")
		return v.Err()
	}
	return m.branchWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (uuid.UUID, error) {
		q := menusdb.New(tx)
		d, err := branchDish(ctx, q, menu, r)
		if err != nil || d.SoldOut == *req.SoldOut {
			return uuid.Nil, err
		}
		if err := q.SetSoldOut(ctx, menusdb.SetSoldOutParams{ID: d.ID, SoldOut: *req.SoldOut}); err != nil {
			return uuid.Nil, err
		}
		if err := m.audit.Record(ctx, tx, audit.Entry{
			Action: actionItemUpdated, ThingType: thingItem, ThingID: d.ID, BranchID: branch,
			Details: audit.Details{}.Change("sold_out", d.SoldOut, *req.SoldOut),
		}); err != nil {
			return uuid.Nil, err
		}
		return uuid.Nil, m.menuChanged(ctx, tx, branch)
	})
}
