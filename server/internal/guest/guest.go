// Package guest is what a guest's phone reads, with no login.
//
//	GET /api/v1/guest/tables/{sticker_code}   public   the table a sticker opens, and its menu
//
// A code that was replaced, a table, an area or a branch that is switched
// off, and a code that never existed all answer not_found, in the same
// words: the answer tells nothing about which it was.
//
// Still to come here:
//
//   - The menu is empty until the menus are built (GOO-127, and GOO-152 for
//     sizes, options and photos). The types below already match the
//     contract.
//   - Routes with no login are limited per address (the contract, "Who may
//     call what"). The limiter comes with GOO-88.
package guest

import (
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
	h := &handlers{q: guestdb.New(database)}
	api.Get(access.Public, "/guest/tables/{sticker_code}", h.table)
}

type handlers struct {
	q *guestdb.Queries
}

// Table matches the GuestTable schema in contract/openapi.yaml.
type Table struct {
	Cafe   Cafe      `json:"cafe"`
	Branch Branch    `json:"branch"`
	Table  TableInfo `json:"table"`
	Menu   Menu      `json:"menu"`
}

// Cafe matches the GuestCafe schema.
type Cafe struct {
	Name      string   `json:"name"`
	Languages []string `json:"languages"`
}

// Branch matches the GuestBranch schema.
type Branch struct {
	Name string `json:"name"`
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
	ID         uuid.UUID  `json:"id"`
	CategoryID uuid.UUID  `json:"category_id"`
	Name       string     `json:"name"`
	NameAm     *string    `json:"name_am"`
	PriceCents int64      `json:"price_cents"`
	PhotoURL   *string    `json:"photo_url"`
	SoldOut    bool       `json:"sold_out"`
	Sizes      []ItemSize `json:"sizes"`
	Options    []Option   `json:"options"`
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

// table answers with what a sticker opens.
func (h *handlers) table(w http.ResponseWriter, r *http.Request) error {
	notFound := apierr.NotFound("This sticker opens no table.")
	code := r.PathValue("sticker_code")
	// No code the server made has another length: no need to ask the
	// database.
	if len(code) < minCodeLen || len(code) > maxCodeLen {
		return notFound
	}
	row, err := h.q.GetTable(r.Context(), code)
	if db.IsNoRows(err) {
		return notFound
	}
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, Table{
		Cafe:   Cafe{Name: row.CafeName, Languages: row.CafeLanguages},
		Branch: Branch{Name: row.BranchName},
		Table:  TableInfo{Number: row.Number, AreaName: row.AreaName, AreaNameAm: row.AreaNameAm},
		Menu:   Menu{Categories: []MenuCategory{}, Items: []MenuItem{}},
	})
}
