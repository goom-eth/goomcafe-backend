// Package guest is what a guest's phone reads, with no login.
//
//	GET /api/v1/guest/tables/{sticker_code}        public   the table a sticker opens, and its menu
//	GET /api/v1/guest/branches/{branch_id}/menu    public   a branch's menu, to read: no table, no ordering
//
// A code that was replaced, a table, an area or a branch that is switched
// off, and a code that never existed all answer not_found, in the same
// words: the answer tells nothing about which it was.
//
// The menu is the one the table's branch serves from, and on it only what
// is switched on (package menus). A sold-out item is shown, marked: the
// guest sees it but cannot order it. A branch with no menu switched on
// gives an empty menu, not an error: the table still opens.
//
// Like every route with no login, it is limited per address (app/routes.go).
package guest

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/guest/guestdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
)

// The lengths a sticker code may have (the contract, the StickerCode
// parameter). The server makes codes of 26 characters (package tables).
const (
	minCodeLen = 12
	maxCodeLen = 64
)

// Register adds the guest routes.
func Register(api *access.Router, database *db.DB) {
	h := &handlers{db: database}
	api.Get(access.Public, "/guest/tables/{sticker_code}", h.table)
	api.Get(access.Public, "/guest/branches/{branch_id}/menu", h.branchMenu)
}

type handlers struct {
	db *db.DB
}

// photoPath is where the server serves the photos (package menus).
const photoPath = "/photos/"

// Table matches the GuestTable schema in contract/openapi.yaml.
type Table struct {
	Cafe   Cafe      `json:"cafe"`
	Branch Branch    `json:"branch"`
	Table  TableInfo `json:"table"`
	Menu   Menu      `json:"menu"`
}

// BranchMenu matches the GuestBranchMenu schema: a menu to read, with no
// table.
type BranchMenu struct {
	Cafe   Cafe   `json:"cafe"`
	Branch Branch `json:"branch"`
	Menu   Menu   `json:"menu"`
}

// Cafe matches the GuestCafe schema.
type Cafe struct {
	Name      string   `json:"name"`
	Languages []string `json:"languages"`
	// LogoURL is the cafe's one logo; null for none.
	LogoURL *string `json:"logo_url"`
}

// Branch matches the GuestBranch schema.
type Branch struct {
	Name   string  `json:"name"`
	NameAm *string `json:"name_am"`
	// CoverURL is the branch's own cover; null for none.
	CoverURL *string `json:"cover_url"`
}

// TableInfo matches the GuestTableInfo schema.
type TableInfo struct {
	Number     int32   `json:"number"`
	AreaName   string  `json:"area_name"`
	AreaNameAm *string `json:"area_name_am"`
}

// Menu matches the GuestMenu schema: only what is switched on, in the order
// to show it. Both lists are empty when the branch has no menu.
type Menu struct {
	Categories []MenuCategory `json:"categories"`
	Items      []MenuItem     `json:"items"`
}

// MenuCategory matches the GuestMenuCategory schema.
type MenuCategory struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	NameAm *string   `json:"name_am"`
}

// MenuItem matches the GuestMenuItem schema.
type MenuItem struct {
	ID            uuid.UUID `json:"id"`
	CategoryID    uuid.UUID `json:"category_id"`
	Name          string    `json:"name"`
	NameAm        *string   `json:"name_am"`
	Description   *string   `json:"description"`
	DescriptionAm *string   `json:"description_am"`
	PriceCents    int64     `json:"price_cents"`
	PhotoURL      *string   `json:"photo_url"`
	SoldOut       bool      `json:"sold_out"`
	// Fasting is null on a drink, which is neither, and on a dish that does
	// not say.
	Fasting      *bool      `json:"fasting"`
	Popular      bool       `json:"popular"`
	Sizes        []ItemSize `json:"sizes"`
	Options      []Option   `json:"options"`
	OptionChoice string     `json:"option_choice"`
}

// ItemSize matches the GuestItemSize schema.
type ItemSize struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	NameAm     *string   `json:"name_am"`
	PriceCents int64     `json:"price_cents"`
}

// Option matches the GuestItemOption schema.
type Option struct {
	ID              uuid.UUID `json:"id"`
	Name            string    `json:"name"`
	NameAm          *string   `json:"name_am"`
	ExtraPriceCents int64     `json:"extra_price_cents"`
}

// table answers with what a sticker opens. The table and its menu are read
// in one snapshot, so that they agree.
func (h *handlers) table(w http.ResponseWriter, r *http.Request) error {
	notFound := apierr.NotFound("This sticker opens no table.")
	code := r.PathValue("sticker_code")
	// No code the server made has another length: no need to ask the
	// database.
	if len(code) < minCodeLen || len(code) > maxCodeLen {
		return notFound
	}
	ctx := r.Context()
	var answer Table
	err := h.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := guestdb.New(tx)
		row, err := q.GetTable(ctx, code)
		if db.IsNoRows(err) {
			return notFound
		}
		if err != nil {
			return err
		}
		menu, err := readMenu(ctx, q, row.BranchID)
		if err != nil {
			return err
		}
		answer = Table{
			Cafe:   Cafe{Name: row.CafeName, Languages: row.CafeLanguages, LogoURL: photoURL(row.CafeLogo)},
			Branch: Branch{Name: row.BranchName, NameAm: row.BranchNameAm, CoverURL: photoURL(row.BranchCover)},
			Table:  TableInfo{Number: row.Number, AreaName: row.AreaName, AreaNameAm: row.AreaNameAm},
			Menu:   menu,
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, answer)
}

// branchMenu answers with a branch's menu as its guests see it, to read only:
// "See what guests see" on the staff pages, or a link the cafe shares. It
// opens no table, so nothing can be ordered from it.
func (h *handlers) branchMenu(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	var answer BranchMenu
	err = h.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := guestdb.New(tx)
		row, err := q.GetBranch(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such branch.")
		}
		if err != nil {
			return err
		}
		menu, err := readMenu(ctx, q, id)
		if err != nil {
			return err
		}
		answer = BranchMenu{
			Cafe:   Cafe{Name: row.CafeName, Languages: row.CafeLanguages, LogoURL: photoURL(row.CafeLogo)},
			Branch: Branch{Name: row.BranchName, NameAm: row.BranchNameAm, CoverURL: photoURL(row.BranchCover)},
			Menu:   menu,
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, answer)
}

// readMenu reads what a guest sees of the branch's menu.
func readMenu(ctx context.Context, q *guestdb.Queries, branch uuid.UUID) (Menu, error) {
	cats, err := q.ListCategories(ctx, &branch)
	if err != nil {
		return Menu{}, err
	}
	items, err := q.ListItems(ctx, &branch)
	if err != nil {
		return Menu{}, err
	}
	sizes, err := q.ListSizes(ctx, &branch)
	if err != nil {
		return Menu{}, err
	}
	options, err := q.ListOptions(ctx, &branch)
	if err != nil {
		return Menu{}, err
	}

	sizesOf := map[uuid.UUID][]ItemSize{}
	for _, s := range sizes {
		sizesOf[s.ItemID] = append(sizesOf[s.ItemID], ItemSize{ID: s.ID, Name: s.Name, NameAm: s.NameAm, PriceCents: s.PriceCents})
	}
	optionsOf := map[uuid.UUID][]Option{}
	for _, o := range options {
		optionsOf[o.ItemID] = append(optionsOf[o.ItemID], Option{ID: o.ID, Name: o.Name, NameAm: o.NameAm, ExtraPriceCents: o.ExtraPriceCents})
	}
	menu := Menu{Categories: make([]MenuCategory, 0, len(cats)), Items: make([]MenuItem, 0, len(items))}
	for _, c := range cats {
		menu.Categories = append(menu.Categories, MenuCategory{ID: c.ID, Name: c.Name, NameAm: c.NameAm})
	}
	for _, i := range items {
		item := MenuItem{
			ID: i.ID, CategoryID: i.CategoryID, Name: i.Name, NameAm: i.NameAm, PriceCents: i.PriceCents, SoldOut: i.SoldOut,
			Description: i.Description, DescriptionAm: i.DescriptionAm, Popular: i.Popular,
			Sizes: sizesOf[i.ID], Options: optionsOf[i.ID], OptionChoice: i.OptionChoice,
		}
		if i.Kind != "drink" {
			item.Fasting = i.Fasting
		}
		if item.Sizes == nil {
			item.Sizes = []ItemSize{}
		}
		if item.Options == nil {
			item.Options = []Option{}
		}
		if i.Photo != nil {
			url := photoPath + *i.Photo
			item.PhotoURL = &url
		}
		menu.Items = append(menu.Items, item)
	}
	return menu, nil
}

// photoURL is where a stored photo is served, or nil for none.
func photoURL(stored *string) *string {
	if stored == nil {
		return nil
	}
	u := photoPath + *stored
	return &u
}
