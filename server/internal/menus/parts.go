package menus

import (
	"errors"
	"io"
	"net/http"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/menus/menusdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/photos"
	"goomcafe.et/server/internal/platform/valid"
)

// This file is an item's parts: its photo, its sizes and its options.

// --- The photo -------------------------------------------------------------------

// setPhoto keeps the body as the item's photo. The picture is checked and
// stored before the item is locked, so that a slow upload holds no lock; if
// the change then fails, the stored file is deleted.
//
// The old photo's file stays: a branch's copy may still name it.
func (h *handlers) setPhoto(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return err
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, photos.MaxBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return apierr.BodyTooLarge(photos.MaxBytes)
	}
	if err != nil {
		return err
	}
	stored, err := h.photos.Save(body)
	if errors.Is(err, photos.ErrNotAllowed) {
		return apierr.New(http.StatusUnprocessableEntity, CodePhotoNotAllowed,
			"The photo must be a whole JPEG, PNG or WebP picture.")
	}
	if err != nil {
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
		updated, err := q.SetItemPhoto(ctx, menusdb.SetItemPhotoParams{ID: got.ID, Photo: &stored})
		if err != nil {
			return err
		}
		if item, err = itemWithParts(ctx, q, itemRow(updated)); err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionPhotoSet,
			ThingType: thingItem,
			ThingID:   got.ID,
			BranchID:  branchOf(got.BranchID),
			Details:   audit.Details{}.Change("photo", got.Photo, updated.Photo),
		})
	})
	if err != nil {
		h.photos.Discard(stored)
		return err
	}
	return httpx.JSON(w, http.StatusOK, item)
}

// removePhoto leaves the item with no photo. An item that has none answers
// the same, and nothing is logged: nothing changed.
func (h *handlers) removePhoto(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "item_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		got, err := lockedItem(ctx, q, id)
		if err != nil || got.Photo == nil {
			return err
		}
		if _, err := q.SetItemPhoto(ctx, menusdb.SetItemPhotoParams{ID: got.ID}); err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionPhotoRemoved,
			ThingType: thingItem,
			ThingID:   got.ID,
			BranchID:  branchOf(got.BranchID),
			Details:   audit.Details{}.Change("photo", got.Photo, nil),
		})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// --- Sizes -----------------------------------------------------------------------

type sizeCreate struct {
	Name       string  `json:"name"`
	NameAm     *string `json:"name_am"`
	PriceCents *int64  `json:"price_cents"`
	SortOrder  *int64  `json:"sort_order"`
}

// createSize adds a size to an item, switched on. Without a sort order it
// comes after the item's last size. An item with sizes is sold at the price
// of the size the guest picks.
func (h *handlers) createSize(w http.ResponseWriter, r *http.Request) error {
	itemID, err := access.PathID(r, "item_id")
	if err != nil {
		return err
	}
	var req sizeCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	nameAm := v.OptionalName("name_am", req.NameAm)
	newPrice(&v, "price_cents", req.PriceCents)
	sortOrder(&v, req.SortOrder)
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var s ItemSize
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		item, err := lockedItem(ctx, q, itemID)
		if err != nil {
			return err
		}
		order, err := orderOr(req.SortOrder, func() (int32, error) { return q.NextSizeSortOrder(ctx, item.ID) })
		if err != nil {
			return err
		}
		created, err := q.CreateSize(ctx, menusdb.CreateSizeParams{
			MenuID:     item.MenuID,
			ItemID:     item.ID,
			Name:       name,
			NameAm:     nameAm,
			PriceCents: *req.PriceCents,
			SortOrder:  order,
		})
		if err != nil {
			return err
		}
		s = sizeOf(sizeRow(created))
		details := audit.Details{}.
			Change("item_id", nil, s.ItemID).
			Change("name", nil, s.Name).
			Change("price_cents", nil, s.PriceCents).
			Change("sort_order", nil, s.SortOrder)
		if s.NameAm != nil {
			details.Change("name_am", nil, *s.NameAm)
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionSizeCreated,
			ThingType: thingSize,
			ThingID:   s.ID,
			BranchID:  branchOf(item.BranchID),
			Details:   details,
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, s)
}

type sizeUpdate struct {
	Name       httpx.Optional[string] `json:"name"`
	NameAm     httpx.Nullable[string] `json:"name_am"`
	PriceCents httpx.Optional[int64]  `json:"price_cents"`
	SortOrder  httpx.Optional[int64]  `json:"sort_order"`
	Active     httpx.Optional[bool]   `json:"active"`
}

// updateSize changes a size, or switches it off or on. A new price counts
// from the next order.
func (h *handlers) updateSize(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "size_id")
	if err != nil {
		return err
	}
	var req sizeUpdate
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
	var s ItemSize
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		got, err := q.GetSizeForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such size.")
		}
		if err != nil {
			return err
		}
		if err := reach(ctx, got.BranchID); err != nil {
			return err
		}
		p := menusdb.UpdateSizeParams{
			ID: got.ID, Name: got.Name, NameAm: got.NameAm,
			PriceCents: got.PriceCents, SortOrder: got.SortOrder, Active: got.Active,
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
		if req.SortOrder.Set {
			p.SortOrder = int32(req.SortOrder.Value)
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		updated, err := q.UpdateSize(ctx, p)
		if err != nil {
			return err
		}
		s = sizeOf(sizeRow(updated))
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionSizeUpdated,
			ThingType: thingSize,
			ThingID:   s.ID,
			BranchID:  branchOf(got.BranchID),
			Details: audit.Details{}.
				Change("name", got.Name, s.Name).
				Change("name_am", got.NameAm, s.NameAm).
				Change("price_cents", got.PriceCents, s.PriceCents).
				Change("sort_order", got.SortOrder, s.SortOrder).
				Change("active", got.Active, s.Active),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, s)
}

// --- Options ---------------------------------------------------------------------

type optionCreate struct {
	Name            string  `json:"name"`
	NameAm          *string `json:"name_am"`
	ExtraPriceCents *int64  `json:"extra_price_cents"`
	SortOrder       *int64  `json:"sort_order"`
}

// createOption adds an option to an item, switched on. Its extra price is
// 0 when it is left out. Without a sort order it comes after the item's
// last option.
func (h *handlers) createOption(w http.ResponseWriter, r *http.Request) error {
	itemID, err := access.PathID(r, "item_id")
	if err != nil {
		return err
	}
	var req optionCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	nameAm := v.OptionalName("name_am", req.NameAm)
	var extra int64
	if req.ExtraPriceCents != nil {
		extra = *req.ExtraPriceCents
		price(&v, "extra_price_cents", extra)
	}
	sortOrder(&v, req.SortOrder)
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var o ItemOption
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		item, err := lockedItem(ctx, q, itemID)
		if err != nil {
			return err
		}
		order, err := orderOr(req.SortOrder, func() (int32, error) { return q.NextOptionSortOrder(ctx, item.ID) })
		if err != nil {
			return err
		}
		created, err := q.CreateOption(ctx, menusdb.CreateOptionParams{
			MenuID:          item.MenuID,
			ItemID:          item.ID,
			Name:            name,
			NameAm:          nameAm,
			ExtraPriceCents: extra,
			SortOrder:       order,
		})
		if err != nil {
			return err
		}
		o = optionOf(optionRow(created))
		details := audit.Details{}.
			Change("item_id", nil, o.ItemID).
			Change("name", nil, o.Name).
			Change("extra_price_cents", nil, o.ExtraPriceCents).
			Change("sort_order", nil, o.SortOrder)
		if o.NameAm != nil {
			details.Change("name_am", nil, *o.NameAm)
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionOptionCreated,
			ThingType: thingOption,
			ThingID:   o.ID,
			BranchID:  branchOf(item.BranchID),
			Details:   details,
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, o)
}

type optionUpdate struct {
	Name            httpx.Optional[string] `json:"name"`
	NameAm          httpx.Nullable[string] `json:"name_am"`
	ExtraPriceCents httpx.Optional[int64]  `json:"extra_price_cents"`
	SortOrder       httpx.Optional[int64]  `json:"sort_order"`
	Active          httpx.Optional[bool]   `json:"active"`
}

// updateOption changes an option, or switches it off or on. A new price
// counts from the next order.
func (h *handlers) updateOption(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "option_id")
	if err != nil {
		return err
	}
	var req optionUpdate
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
	if req.ExtraPriceCents.Set {
		price(&v, "extra_price_cents", req.ExtraPriceCents.Value)
	}
	if req.SortOrder.Set {
		sortOrder(&v, &req.SortOrder.Value)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var o ItemOption
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := menusdb.New(tx)
		got, err := q.GetOptionForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such option.")
		}
		if err != nil {
			return err
		}
		if err := reach(ctx, got.BranchID); err != nil {
			return err
		}
		p := menusdb.UpdateOptionParams{
			ID: got.ID, Name: got.Name, NameAm: got.NameAm,
			ExtraPriceCents: got.ExtraPriceCents, SortOrder: got.SortOrder, Active: got.Active,
		}
		if req.Name.Set {
			p.Name = req.Name.Value
		}
		if req.NameAm.Set {
			p.NameAm = nameAm
		}
		if req.ExtraPriceCents.Set {
			p.ExtraPriceCents = req.ExtraPriceCents.Value
		}
		if req.SortOrder.Set {
			p.SortOrder = int32(req.SortOrder.Value)
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		updated, err := q.UpdateOption(ctx, p)
		if err != nil {
			return err
		}
		o = optionOf(optionRow(updated))
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionOptionUpdated,
			ThingType: thingOption,
			ThingID:   o.ID,
			BranchID:  branchOf(got.BranchID),
			Details: audit.Details{}.
				Change("name", got.Name, o.Name).
				Change("name_am", got.NameAm, o.NameAm).
				Change("extra_price_cents", got.ExtraPriceCents, o.ExtraPriceCents).
				Change("sort_order", got.SortOrder, o.SortOrder).
				Change("active", got.Active, o.Active),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, o)
}
