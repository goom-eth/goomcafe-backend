// Package tables is the areas and tables of each branch, and the codes on
// the tables' stickers.
//
//	GET   /api/v1/branches/{branch_id}/areas    staff    the areas of a branch
//	POST  /api/v1/branches/{branch_id}/areas    manager  add an area
//	PATCH /api/v1/areas/{area_id}               manager  change an area, or switch it off
//	GET   /api/v1/branches/{branch_id}/tables   staff    the tables of a branch
//	POST  /api/v1/branches/{branch_id}/tables   manager  add a table
//	PATCH /api/v1/tables/{table_id}             manager  change a table, or switch it off
//	POST  /api/v1/tables/{table_id}/sticker     manager  give a table a new sticker code
//	GET   /api/v1/branches/{branch_id}/stickers manager  what to print on each table's sticker
//
// A table's sticker opens the cafe's address, "/t/" and the table's sticker
// code. The server makes the code: random, and long enough that nobody
// guesses one. It is in no list of tables, only in a sticker's answer, which
// is for managers. A new code replaces the old one in the same row, so the
// old one opens nothing from the moment it is replaced (package guest reads
// the codes).
//
// The sticker sheet is a PDF that "goomcafe stickers" writes on the cafe's
// server (package stickers, from StickerSheet). The manager's page may
// print its own later, from the list of stickers (point 10 of the backend
// plan); both print StickerURL.
//
// What holds whatever the order of the requests:
//
//   - A table's area is in the table's own branch (a foreign key).
//   - A branch has one area of each name, and one table of each number,
//     among those that are switched on (unique indexes).
//   - A table that is switched on is in an area that is switched on. The
//     area is locked while a table is put into it, and while it is switched
//     off.
//   - A table with a visit that is not closed stays switched on. The table
//     is locked while it is switched off, as while a visit is opened at it.
//
// A manager reaches his own branch only; an area or a table of another
// branch answers not_found. Every change writes an audit entry in its own
// transaction.
package tables

import (
	"context"
	"crypto/rand"
	"math"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/tables/tablesdb"
)

// The error codes of this package, as the API contract lists them.
const (
	CodeNameTaken   apierr.Code = "name_taken"
	CodeAreaInUse   apierr.Code = "area_in_use"
	CodeNumberTaken apierr.Code = "number_taken"
	// CodeBillOpen: the table has a visit that is not closed, so it is not
	// switched off.
	CodeBillOpen apierr.Code = "bill_open"
)

// The audit actions of this package, as the contract lists them.
const (
	actionAreaCreated     = "area.created"
	actionAreaUpdated     = "area.updated"
	actionTableCreated    = "table.created"
	actionTableUpdated    = "table.updated"
	actionStickerReplaced = "table.sticker_replaced"
	thingArea             = "area"
	thingTable            = "table"
)

// The numbers a table may have (the contract, TableCreate).
const (
	minNumber = 1
	maxNumber = 9999
)

// Shifts is what tables needs from package shifts.
type Shifts interface {
	// TakeTableOff takes a table off every shift that is not closed, in
	// the caller's transaction, after the caller has locked the table.
	TakeTableOff(ctx context.Context, tx db.Tx, table uuid.UUID) error
}

// Register adds the routes of areas and tables. publicURL is the cafe's own
// address, which every sticker opens.
func Register(api *access.Router, database *db.DB, log *audit.Log, publicURL string, shifts Shifts) {
	h := &handlers{db: database, q: tablesdb.New(database), audit: log, publicURL: publicURL, shifts: shifts}
	api.Get(access.Staff, "/branches/{branch_id}/areas", h.listAreas)
	api.Post(access.Manager, "/branches/{branch_id}/areas", h.createArea)
	api.Patch(access.Manager, "/areas/{area_id}", h.updateArea)
	api.Get(access.Staff, "/branches/{branch_id}/tables", h.listTables)
	api.Post(access.Manager, "/branches/{branch_id}/tables", h.createTable)
	api.Patch(access.Manager, "/tables/{table_id}", h.updateTable)
	api.Post(access.Manager, "/tables/{table_id}/sticker", h.replaceSticker)
	api.Get(access.Manager, "/branches/{branch_id}/stickers", h.listStickers)
}

type handlers struct {
	db        *db.DB
	q         *tablesdb.Queries
	audit     *audit.Log
	publicURL string
	shifts    Shifts
}

// branchFromPath reads the branch of the address, and answers not_found for
// a branch the caller does not work in, or that does not exist.
func (h *handlers) branchFromPath(r *http.Request) (uuid.UUID, error) {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return uuid.Nil, err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, id); err != nil {
		return uuid.Nil, err
	}
	// A manager's own branch exists; the owner may have typed any ID.
	exists, err := h.q.BranchExists(ctx, id)
	if err != nil {
		return uuid.Nil, err
	}
	if !exists {
		return uuid.Nil, apierr.NotFound("There is no such branch.")
	}
	return id, nil
}

// --- Areas ----------------------------------------------------------------------

// Area matches the Area schema in contract/openapi.yaml.
type Area struct {
	ID        uuid.UUID `json:"id"`
	BranchID  uuid.UUID `json:"branch_id"`
	Name      string    `json:"name"`
	NameAm    *string   `json:"name_am"`
	SortOrder int32     `json:"sort_order"`
	Active    bool      `json:"active"`
}

// AreaList matches the AreaList schema in the contract.
type AreaList struct {
	Areas []Area `json:"areas"`
}

// areaRow is the shape every area query answers with. The generated row
// types all have it, so each converts to it.
type areaRow = tablesdb.ListAreasRow

func areaOf(r areaRow) Area {
	return Area{ID: r.ID, BranchID: r.BranchID, Name: r.Name, NameAm: r.NameAm, SortOrder: r.SortOrder, Active: r.Active}
}

func (h *handlers) listAreas(w http.ResponseWriter, r *http.Request) error {
	branch, err := h.branchFromPath(r)
	if err != nil {
		return err
	}
	rows, err := h.q.ListAreas(r.Context(), branch)
	if err != nil {
		return err
	}
	list := AreaList{Areas: make([]Area, 0, len(rows))}
	for _, a := range rows {
		list.Areas = append(list.Areas, areaOf(a))
	}
	return httpx.JSON(w, http.StatusOK, list)
}

type areaCreate struct {
	Name      string  `json:"name"`
	NameAm    *string `json:"name_am"`
	SortOrder *int64  `json:"sort_order"`
}

// createArea adds an area, switched on. Without a sort order it comes after
// the branch's last one.
func (h *handlers) createArea(w http.ResponseWriter, r *http.Request) error {
	branch, err := h.branchFromPath(r)
	if err != nil {
		return err
	}
	var req areaCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	nameAm := v.OptionalName("name_am", req.NameAm)
	if req.SortOrder != nil {
		v.Range("sort_order", *req.SortOrder, 0, math.MaxInt32)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var a areaRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := tablesdb.New(tx)
		var order int32
		if req.SortOrder != nil {
			order = int32(*req.SortOrder)
		} else {
			next, err := q.NextAreaSortOrder(ctx, branch)
			if err != nil {
				return err
			}
			order = next
		}
		created, err := q.CreateArea(ctx, tablesdb.CreateAreaParams{BranchID: branch, Name: name, NameAm: nameAm, SortOrder: order})
		if err != nil {
			return areaWriteError(err)
		}
		a = areaRow(created)
		details := audit.Details{}.
			Change("name", nil, a.Name).
			Change("sort_order", nil, a.SortOrder)
		if a.NameAm != nil {
			details.Change("name_am", nil, *a.NameAm)
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionAreaCreated,
			ThingType: thingArea,
			ThingID:   a.ID,
			BranchID:  a.BranchID,
			Details:   details,
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, areaOf(a))
}

type areaUpdate struct {
	Name      httpx.Optional[string] `json:"name"`
	NameAm    httpx.Nullable[string] `json:"name_am"`
	SortOrder httpx.Optional[int64]  `json:"sort_order"`
	Active    httpx.Optional[bool]   `json:"active"`
}

// updateArea changes an area, or switches it off or on. An area that still
// has tables switched on cannot be switched off: they would be in nowhere.
func (h *handlers) updateArea(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "area_id")
	if err != nil {
		return err
	}
	var req areaUpdate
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
		v.Range("sort_order", req.SortOrder.Value, 0, math.MaxInt32)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var a areaRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := tablesdb.New(tx)
		got, err := q.GetAreaForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such area.")
		}
		if err != nil {
			return err
		}
		old := areaRow(got)
		if err := access.RequireBranch(ctx, old.BranchID); err != nil {
			return err
		}

		p := tablesdb.UpdateAreaParams{ID: old.ID, Name: old.Name, NameAm: old.NameAm, SortOrder: old.SortOrder, Active: old.Active}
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
		if old.Active && !p.Active {
			// The area is locked, so no table can be put into it until
			// this transaction ends.
			n, err := q.CountActiveTables(ctx, old.ID)
			if err != nil {
				return err
			}
			if n > 0 {
				return apierr.Conflict(CodeAreaInUse, "The area still has tables that are switched on. Move them or switch them off first.")
			}
		}

		updated, err := q.UpdateArea(ctx, p)
		if err != nil {
			return areaWriteError(err)
		}
		a = areaRow(updated)
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionAreaUpdated,
			ThingType: thingArea,
			ThingID:   a.ID,
			BranchID:  a.BranchID,
			Details: audit.Details{}.
				Change("name", old.Name, a.Name).
				Change("name_am", old.NameAm, a.NameAm).
				Change("sort_order", old.SortOrder, a.SortOrder).
				Change("active", old.Active, a.Active),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, areaOf(a))
}

// areaWriteError says "name_taken" for the one refusal a client can cause.
func areaWriteError(err error) error {
	if db.IsUnique(err, "areas_branch_name_key") {
		return apierr.Conflict(CodeNameTaken, "An area of this branch that is switched on has this name.")
	}
	return err
}

// --- Tables ---------------------------------------------------------------------

// Table matches the Table schema in contract/openapi.yaml. Its sticker code
// is not in it: see Sticker.
type Table struct {
	ID       uuid.UUID `json:"id"`
	BranchID uuid.UUID `json:"branch_id"`
	AreaID   uuid.UUID `json:"area_id"`
	Number   int32     `json:"number"`
	Active   bool      `json:"active"`
}

// TableList matches the TableList schema in the contract.
type TableList struct {
	Tables []Table `json:"tables"`
}

// tableRow is the shape every table query answers with.
type tableRow = tablesdb.ListTablesRow

func tableOf(r tableRow) Table {
	return Table{ID: r.ID, BranchID: r.BranchID, AreaID: r.AreaID, Number: r.Number, Active: r.Active}
}

func (h *handlers) listTables(w http.ResponseWriter, r *http.Request) error {
	branch, err := h.branchFromPath(r)
	if err != nil {
		return err
	}
	rows, err := h.q.ListTables(r.Context(), branch)
	if err != nil {
		return err
	}
	list := TableList{Tables: make([]Table, 0, len(rows))}
	for _, t := range rows {
		list.Tables = append(list.Tables, tableOf(t))
	}
	return httpx.JSON(w, http.StatusOK, list)
}

type tableCreate struct {
	AreaID string `json:"area_id"`
	Number *int64 `json:"number"`
}

// createTable adds a table, switched on, with a new sticker code.
func (h *handlers) createTable(w http.ResponseWriter, r *http.Request) error {
	branch, err := h.branchFromPath(r)
	if err != nil {
		return err
	}
	var req tableCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	area := v.ID("area_id", req.AreaID, "an area")
	if req.Number == nil {
		v.Add("number", "required", "This field is required.")
	} else {
		v.Range("number", *req.Number, minNumber, maxNumber)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var t tableRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := tablesdb.New(tx)
		if err := lockAreaForTable(ctx, q, area, branch); err != nil {
			return err
		}
		created, err := q.CreateTable(ctx, tablesdb.CreateTableParams{
			BranchID:    branch,
			AreaID:      area,
			Number:      int32(*req.Number),
			StickerCode: newStickerCode(),
		})
		if err != nil {
			return tableWriteError(err)
		}
		t = tableRow(created)
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionTableCreated,
			ThingType: thingTable,
			ThingID:   t.ID,
			BranchID:  t.BranchID,
			Details: audit.Details{}.
				Change("number", nil, t.Number).
				Change("area_id", nil, t.AreaID),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, tableOf(t))
}

type tableUpdate struct {
	AreaID httpx.Optional[string] `json:"area_id"`
	Number httpx.Optional[int64]  `json:"number"`
	Active httpx.Optional[bool]   `json:"active"`
}

// updateTable moves a table to another area, gives it another number, or
// switches it off or on. A table that is switched off opens nothing: its
// sticker answers not_found, and it is taken off every shift that is not
// closed. A table whose visit is not closed is not switched off: bill_open.
func (h *handlers) updateTable(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "table_id")
	if err != nil {
		return err
	}
	var req tableUpdate
	if err := httpx.DecodePatch(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	var area uuid.UUID
	if req.AreaID.Set {
		area = v.ID("area_id", req.AreaID.Value, "an area")
	}
	if req.Number.Set {
		v.Range("number", req.Number.Value, minNumber, maxNumber)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var t tableRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := tablesdb.New(tx)
		old, err := tableForUpdate(ctx, q, id)
		if err != nil {
			return err
		}

		p := tablesdb.UpdateTableParams{ID: old.ID, AreaID: old.AreaID, Number: old.Number, Active: old.Active}
		if req.AreaID.Set {
			p.AreaID = area
		}
		if req.Number.Set {
			p.Number = int32(req.Number.Value)
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		// A table with guests, or a bill not yet paid, stays on: its visit
		// is paid, or closed unpaid, first.
		if old.Active && !p.Active {
			open, err := q.HasOpenVisit(ctx, old.ID)
			if err != nil {
				return err
			}
			if open {
				return apierr.Conflict(CodeBillOpen, "This table has a bill that is not paid yet. Take the payment, or close it unpaid, first.")
			}
		}
		// The area asked for must take tables; so must the table's own area
		// when the table is switched back on.
		if req.AreaID.Set || (p.Active && !old.Active) {
			if err := lockAreaForTable(ctx, q, p.AreaID, old.BranchID); err != nil {
				return err
			}
		}

		updated, err := q.UpdateTable(ctx, p)
		if err != nil {
			return tableWriteError(err)
		}
		t = tableRow(updated)
		err = h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionTableUpdated,
			ThingType: thingTable,
			ThingID:   t.ID,
			BranchID:  t.BranchID,
			Details: audit.Details{}.
				Change("area_id", old.AreaID, t.AreaID).
				Change("number", old.Number, t.Number).
				Change("active", old.Active, t.Active),
		})
		if err != nil || t.Active || !old.Active {
			return err
		}
		return h.shifts.TakeTableOff(ctx, tx, t.ID)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, tableOf(t))
}

// tableForUpdate loads the table of the address, locked, and answers
// not_found for a table of another branch, as for one that does not exist.
func tableForUpdate(ctx context.Context, q *tablesdb.Queries, id uuid.UUID) (tableRow, error) {
	got, err := q.GetTableForUpdate(ctx, id)
	if db.IsNoRows(err) {
		return tableRow{}, apierr.NotFound("There is no such table.")
	}
	if err != nil {
		return tableRow{}, err
	}
	if err := access.RequireBranch(ctx, got.BranchID); err != nil {
		return tableRow{}, err
	}
	return tableRow(got), nil
}

// lockAreaForTable answers validation_failed unless the area is in the
// branch and switched on. The area stays locked until the transaction
// ends, so that it cannot be switched off meanwhile.
func lockAreaForTable(ctx context.Context, q *tablesdb.Queries, area, branch uuid.UUID) error {
	active, err := q.LockAreaForTable(ctx, tablesdb.LockAreaForTableParams{ID: area, BranchID: branch})
	var v valid.Fields
	switch {
	case db.IsNoRows(err):
		v.Add("area_id", "not_found", "There is no such area in this branch.")
	case err != nil:
		return err
	case !active:
		v.Add("area_id", "switched_off", "The area is switched off.")
	}
	return v.Err()
}

// tableWriteError says "number_taken" for the one refusal a client can
// cause.
func tableWriteError(err error) error {
	if db.IsUnique(err, "tables_branch_number_key") {
		return apierr.Conflict(CodeNumberTaken, "A table of this branch that is switched on has this number.")
	}
	return err
}

// --- Stickers -------------------------------------------------------------------

// Sticker matches the Sticker schema in contract/openapi.yaml: what to print
// on a table's sticker.
type Sticker struct {
	TableID uuid.UUID `json:"table_id"`
	Number  int32     `json:"number"`
	AreaID  uuid.UUID `json:"area_id"`
	URL     string    `json:"url"`
}

// StickerList matches the StickerList schema in the contract.
type StickerList struct {
	Stickers []Sticker `json:"stickers"`
}

// newStickerCode returns 26 random letters and digits (128 bits). Two tables
// never get the same one; if they did, tables_sticker_code_key would refuse
// the second.
func newStickerCode() string { return rand.Text() }

// StickerURL is the address a sticker opens: the cafe's own, "/t/" and the
// table's code.
func StickerURL(publicURL, code string) string { return publicURL + "/t/" + code }

func (h *handlers) stickerOf(t tableRow, code string) Sticker {
	return Sticker{TableID: t.ID, Number: t.Number, AreaID: t.AreaID, URL: StickerURL(h.publicURL, code)}
}

// listStickers answers with the sticker of each table that is switched on,
// by number: the sheet to print. A table that is switched off has none: its
// code opens nothing.
func (h *handlers) listStickers(w http.ResponseWriter, r *http.Request) error {
	branch, err := h.branchFromPath(r)
	if err != nil {
		return err
	}
	rows, err := h.q.ListStickers(r.Context(), branch)
	if err != nil {
		return err
	}
	list := StickerList{Stickers: make([]Sticker, 0, len(rows))}
	for _, t := range rows {
		row := tableRow{ID: t.ID, BranchID: t.BranchID, AreaID: t.AreaID, Number: t.Number, Active: t.Active}
		list.Stickers = append(list.Stickers, h.stickerOf(row, t.StickerCode))
	}
	return httpx.JSON(w, http.StatusOK, list)
}

// replaceSticker gives a table a new sticker code, for a sticker that was
// lost or misused. The old code opens nothing from the moment this commits.
// Neither code is written in the log: whoever has one can open the table.
func (h *handlers) replaceSticker(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "table_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	code := newStickerCode()
	var t tableRow
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := tablesdb.New(tx)
		got, err := tableForUpdate(ctx, q, id)
		if err != nil {
			return err
		}
		t = got
		if err := q.SetStickerCode(ctx, tablesdb.SetStickerCodeParams{ID: t.ID, StickerCode: code}); err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionStickerReplaced,
			ThingType: thingTable,
			ThingID:   t.ID,
			BranchID:  t.BranchID,
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, h.stickerOf(t, code))
}
