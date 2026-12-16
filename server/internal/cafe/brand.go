package cafe

import (
	"errors"
	"io"
	"net/http"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe/cafedb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/photos"
)

// The cafe's one logo and each branch's own cover, for the staff pages and
// the guest page (the website's handoff of 16 December 2026, B2 and C4):
//
//	PUT    /api/v1/cafe/logo                   manager  the cafe's logo, for every branch
//	DELETE /api/v1/cafe/logo                   manager  no logo
//	PUT    /api/v1/branches/{branch_id}/cover  manager  the branch's cover
//	DELETE /api/v1/branches/{branch_id}/cover  manager  no cover
//
// The owner or any manager changes the logo; a manager changes only his own
// branch's cover. As a dish's photo, the body is the picture itself, checked
// by its content and kept in the photo store; an old file stays on the disk.

// CodePhotoNotAllowed answers a body that is not a whole JPEG, PNG or WebP
// picture. It is in the API contract (the same code as a dish's photo).
const CodePhotoNotAllowed apierr.Code = "photo_not_allowed"

const (
	actionLogoSet      = "cafe.logo_set"
	actionLogoRemoved  = "cafe.logo_removed"
	actionCoverSet     = "branch.cover_set"
	actionCoverRemoved = "branch.cover_removed"
)

// photoPath is where the photo store serves a photo (photos.Register).
const photoPath = "/photos/"

// PhotoURL is where a stored photo is served, or nil for none.
func PhotoURL(stored *string) *string {
	if stored == nil {
		return nil
	}
	u := photoPath + *stored
	return &u
}

// storePhoto checks and stores the body as a photo, and answers its name.
func (h *handlers) storePhoto(w http.ResponseWriter, r *http.Request) (string, error) {
	if h.photos == nil {
		return "", errors.New("cafe: no photo store")
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, photos.MaxBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return "", apierr.BodyTooLarge(photos.MaxBytes)
	}
	if err != nil {
		return "", err
	}
	stored, err := h.photos.Save(body)
	if errors.Is(err, photos.ErrNotAllowed) {
		return "", apierr.New(http.StatusUnprocessableEntity, CodePhotoNotAllowed,
			"The picture must be a whole JPEG, PNG or WebP picture.")
	}
	return stored, err
}

func (h *handlers) setLogo(w http.ResponseWriter, r *http.Request) error {
	stored, err := h.storePhoto(w, r)
	if err != nil {
		return err
	}
	return h.writeLogo(w, r, &stored)
}

func (h *handlers) removeLogo(w http.ResponseWriter, r *http.Request) error {
	return h.writeLogo(w, r, nil)
}

// writeLogo gives the cafe the logo, or none, and answers the cafe.
func (h *handlers) writeLogo(w http.ResponseWriter, r *http.Request, stored *string) error {
	ctx := r.Context()
	var c cafedb.Cafe
	err := h.db.InTx(ctx, func(tx db.Tx) error {
		q := cafedb.New(tx)
		old, err := q.GetCafeForUpdate(ctx)
		if err != nil {
			return err
		}
		if c, err = q.SetCafeLogo(ctx, stored); err != nil {
			return err
		}
		action := actionLogoSet
		if stored == nil {
			action = actionLogoRemoved
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action: action, ThingType: audit.ThingCafe,
			Details: audit.Details{}.Change("logo", old.Logo, c.Logo),
		})
	})
	if err != nil {
		if stored != nil {
			h.photos.Discard(*stored)
		}
		return err
	}
	return httpx.JSON(w, http.StatusOK, cafeOf(c))
}

func (h *handlers) setCover(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	if err := access.RequireBranch(r.Context(), id); err != nil {
		return err
	}
	stored, err := h.storePhoto(w, r)
	if err != nil {
		return err
	}
	return h.writeCover(w, r, &stored)
}

func (h *handlers) removeCover(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	if err := access.RequireBranch(r.Context(), id); err != nil {
		return err
	}
	return h.writeCover(w, r, nil)
}

// writeCover gives the branch of the path the cover, or none, and answers
// the branch. The caller has checked the branch.
func (h *handlers) writeCover(w http.ResponseWriter, r *http.Request, stored *string) error {
	id, _ := access.PathID(r, "branch_id")
	ctx := r.Context()
	var b cafedb.Branch
	err := h.db.InTx(ctx, func(tx db.Tx) error {
		q := cafedb.New(tx)
		old, err := q.GetBranchForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such branch.")
		}
		if err != nil {
			return err
		}
		if b, err = q.SetBranchCover(ctx, cafedb.SetBranchCoverParams{ID: id, Cover: stored}); err != nil {
			return err
		}
		action := actionCoverSet
		if stored == nil {
			action = actionCoverRemoved
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action: action, ThingType: thingBranch, ThingID: b.ID, BranchID: b.ID,
			Details: audit.Details{}.Change("cover", old.Cover, b.Cover),
		})
	})
	if err != nil {
		if stored != nil {
			h.photos.Discard(*stored)
		}
		return err
	}
	return httpx.JSON(w, http.StatusOK, branchOf(b))
}
