// Package cafe is the cafe's own settings and its branches.
//
//	GET /api/v1/branches   the branches the caller works for
//
// Changing the cafe and its branches comes with GOO-86.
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
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/cafe/cafedb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
)

// Register adds the cafe's routes.
func Register(api *access.Router, database *db.DB) {
	h := &handlers{q: cafedb.New(database)}
	api.Get(access.Staff, "/branches", h.listBranches)
}

type handlers struct {
	q *cafedb.Queries
}

// Branch matches the Branch schema in contract/openapi.yaml.
type Branch struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Address string    `json:"address"`
	Active  bool      `json:"active"`
}

// BranchList matches the BranchList schema in the contract.
type BranchList struct {
	Branches []Branch `json:"branches"`
}

// listBranches answers with the branches the caller works for: every branch
// for the owner, his own for a manager or a waiter. The branch comes from
// the login; the request cannot ask for another one.
func (h *handlers) listBranches(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := actor.Must(ctx)

	var rows []cafedb.Branch
	if caller.IsOwner() {
		all, err := h.q.ListBranches(ctx)
		if err != nil {
			return err
		}
		rows = all
	} else {
		// The database does not let a person's branch be deleted, so a
		// missing row here is a fault, and is answered as one.
		own, err := h.q.GetBranch(ctx, caller.BranchID)
		if err != nil {
			return err
		}
		rows = []cafedb.Branch{own}
	}

	// Never nil: no branches is "[]" in JSON, not "null".
	list := BranchList{Branches: make([]Branch, 0, len(rows))}
	for _, b := range rows {
		list.Branches = append(list.Branches, Branch{ID: b.ID, Name: b.Name, Address: b.Address, Active: b.Active})
	}
	return httpx.JSON(w, http.StatusOK, list)
}
