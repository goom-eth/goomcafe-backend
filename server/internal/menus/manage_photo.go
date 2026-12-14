package menus

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/menus/menusdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/photos"
)

// This file is the staff pages' photos of dishes. As with the waiter app's
// menu, a picture is checked and stored before anything is locked, and
// deleted again if the change fails; an old photo's file stays, since a copy
// may still name it.

func pathItem(r *http.Request) (uuid.UUID, error) {
	return access.PathID(r, "item_id")
}

// storePhoto checks and stores the body as a photo, and answers its name.
func (m *manage) storePhoto(w http.ResponseWriter, r *http.Request) (string, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, photos.MaxBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return "", apierr.BodyTooLarge(photos.MaxBytes)
	}
	if err != nil {
		return "", err
	}
	stored, err := m.photos.Save(body)
	if errors.Is(err, photos.ErrNotAllowed) {
		return "", apierr.New(http.StatusUnprocessableEntity, CodePhotoNotAllowed,
			"The photo must be a whole JPEG, PNG or WebP picture.")
	}
	return stored, err
}

// photoAction is the audit action of a photo set or removed.
func photoAction(photo *string) string {
	if photo == nil {
		return actionPhotoRemoved
	}
	return actionPhotoSet
}

// setCafeDishPhoto gives a cafe dish a photo, or none, and each copy that has
// not its own photo the same.
func (m *manage) setCafeDishPhoto(ctx context.Context, tx db.Tx, cafe uuid.UUID, r *http.Request, photo *string) error {
	id, err := pathItem(r)
	if err != nil {
		return err
	}
	q := menusdb.New(tx)
	d, err := cafeDish(ctx, q, cafe, id)
	if err != nil || eqText(d.Photo, photo) {
		return err
	}
	next := d
	next.Photo = photo
	if err := write(ctx, q, next); err != nil {
		return err
	}
	if err := m.audit.Record(ctx, tx, audit.Entry{
		Action: photoAction(photo), ThingType: thingItem, ThingID: id,
		Details: audit.Details{}.Change("photo", d.Photo, photo),
	}); err != nil {
		return err
	}
	return m.followAll(ctx, tx, next)
}

// setBranchDishPhoto gives a branch's dish a photo, or none. On a cafe dish
// that is the branch's change: the cafe's photo no longer shows there.
func (m *manage) setBranchDishPhoto(ctx context.Context, tx db.Tx, branch, menu uuid.UUID, r *http.Request, photo *string) error {
	q := menusdb.New(tx)
	d, err := branchDish(ctx, q, menu, r)
	if err != nil {
		return err
	}
	next := d
	next.Photo = photo
	if d.SourceID != nil && !has(d.Changed, fieldPhoto) {
		next.Changed = append(slices.Clone(d.Changed), fieldPhoto)
	}
	if eqText(d.Photo, photo) && len(next.Changed) == len(d.Changed) {
		return nil
	}
	if err := write(ctx, q, next); err != nil {
		return err
	}
	details := changes(d, next)
	if err := m.audit.Record(ctx, tx, audit.Entry{
		Action: photoAction(photo), ThingType: thingItem, ThingID: d.ID, BranchID: branch, Details: details,
	}); err != nil {
		return err
	}
	return m.menuChanged(ctx, tx, branch)
}

func (m *manage) setCafePhoto(w http.ResponseWriter, r *http.Request) error {
	if _, err := pathItem(r); err != nil {
		return err
	}
	stored, err := m.storePhoto(w, r)
	if err != nil {
		return err
	}
	err = m.cafeWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		return uuid.Nil, m.setCafeDishPhoto(ctx, tx, cafe, r, &stored)
	})
	if err != nil {
		m.photos.Discard(stored)
	}
	return err
}

func (m *manage) removeCafePhoto(w http.ResponseWriter, r *http.Request) error {
	return m.cafeWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe uuid.UUID) (uuid.UUID, error) {
		return uuid.Nil, m.setCafeDishPhoto(ctx, tx, cafe, r, nil)
	})
}

func (m *manage) setBranchPhoto(w http.ResponseWriter, r *http.Request) error {
	if _, err := pathItem(r); err != nil {
		return err
	}
	// Another branch's manager stores nothing.
	if err := reachBranch(r); err != nil {
		return err
	}
	stored, err := m.storePhoto(w, r)
	if err != nil {
		return err
	}
	err = m.branchWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (uuid.UUID, error) {
		return uuid.Nil, m.setBranchDishPhoto(ctx, tx, branch, menu, r, &stored)
	})
	if err != nil {
		m.photos.Discard(stored)
	}
	return err
}

func (m *manage) removeBranchPhoto(w http.ResponseWriter, r *http.Request) error {
	return m.branchWrite(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, cafe, branch, menu uuid.UUID) (uuid.UUID, error) {
		return uuid.Nil, m.setBranchDishPhoto(ctx, tx, branch, menu, r, nil)
	})
}
