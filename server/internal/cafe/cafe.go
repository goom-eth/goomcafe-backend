// Package cafe is the cafe's own settings and its branches.
//
//	GET   /api/v1/cafe                    staff    the cafe's settings
//	PATCH /api/v1/cafe                    owner    change them
//	GET   /api/v1/branches                staff    the branches the caller works for
//	POST  /api/v1/branches                owner    add a branch
//	PATCH /api/v1/branches/{branch_id}    owner    change a branch, or switch it off
//	GET   /api/v1/branch-names            manager  where a waiter can be moved
//
// The cafe's logo and the branches' covers are in brand.go.
//
// Every change writes an audit entry in its own transaction.
//
// It is also the model of how a feature keeps its queries: queries.sql, and
// the Go code that sqlc generates from it in cafedb.
//
//	q := cafedb.New(database)            // single statements
//	branches, err := q.ListBranches(ctx)
//
//	err := database.InTx(ctx, func(tx db.Tx) error {
//	    q := cafedb.New(tx)              // the same queries, in one transaction
//	    …
//	})
package cafe

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe/cafedb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/photos"
)

// CodeNameTaken answers a branch name that another branch already has. It
// is in the API contract.
const CodeNameTaken apierr.Code = "name_taken"

// Why a branch is not deleted. They are in the API contract.
const (
	// CodeSwitchOffFirst is a branch with a history that is still switched on.
	CodeSwitchOffFirst apierr.Code = "switch_off_first"
	// CodeBranchBusy is a branch with an open bill, or an order that waits.
	CodeBranchBusy apierr.Code = "branch_busy"
)

// The audit actions of this package, as the contract lists them.
const (
	actionCafeUpdated   = "cafe.updated"
	actionBranchCreated = "branch.created"
	actionBranchUpdated = "branch.updated"
	actionBranchDeleted = "branch.deleted"
	actionClosingTime   = "branch.closing_time_set"
	thingBranch         = "branch"
)

// NewBranch is what else a new branch is given, in the transaction that
// adds it: app gives it the cafe menu's copy (package menus).
type NewBranch func(ctx context.Context, tx db.Tx, branch uuid.UUID) error

// Confirm checks the password of the owner who makes the request, for what
// cannot be undone (package auth).
type Confirm func(r *http.Request, password string) error

// Register adds the cafe's routes.
func Register(api *access.Router, database *db.DB, log *audit.Log) {
	RegisterWith(api, database, log, nil, nil, nil)
}

// RegisterWith adds the cafe's routes; a new branch is also given what
// newBranch gives, when it is not nil. The logo and the covers are kept in
// store; without one they cannot be set. Without confirm, no branch can be
// deleted.
func RegisterWith(api *access.Router, database *db.DB, log *audit.Log, newBranch NewBranch, store *photos.Store, confirm Confirm) {
	h := &handlers{db: database, q: cafedb.New(database), audit: log, newBranch: newBranch, photos: store, confirm: confirm}

	api.Get(access.Staff, "/cafe", h.getCafe)
	api.Patch(access.Owner, "/cafe", h.updateCafe)
	api.Put(access.Manager, "/cafe/logo", h.setLogo)
	api.Delete(access.Manager, "/cafe/logo", h.removeLogo)

	api.Get(access.Staff, "/branches", h.listBranches)
	api.Post(access.Owner, "/branches", h.createBranch)
	api.Patch(access.Owner, "/branches/{branch_id}", h.updateBranch)
	api.Post(access.Owner, "/branches/{branch_id}/delete", h.deleteBranch)
	api.Put(access.Manager, "/branches/{branch_id}/closing-time", h.setClosingTime)
	api.Put(access.Manager, "/branches/{branch_id}/cover", h.setCover)
	api.Delete(access.Manager, "/branches/{branch_id}/cover", h.removeCover)
	api.Get(access.Manager, "/branch-names", h.listBranchNames)
}

type handlers struct {
	db        *db.DB
	q         *cafedb.Queries
	audit     *audit.Log
	newBranch NewBranch
	photos    *photos.Store
	confirm   Confirm
}
