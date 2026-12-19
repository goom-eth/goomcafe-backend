// Package staff is the managers and waiters of each branch.
//
//	GET  /api/v1/branches/{branch_id}/staff   manager  the people of a branch
//	POST /api/v1/branches/{branch_id}/staff   manager  add a manager or a waiter
//	PATCH /api/v1/staff/{staff_id}            manager  rename, switch off or on
//	PUT  /api/v1/staff/{staff_id}/pin         manager  give a new PIN
//	POST /api/v1/staff/{staff_id}/move        manager  move to another branch
//	DELETE /api/v1/staff/{staff_id}           manager  delete, once switched off
//
// Who may do what (decisions, sections 3 and 11):
//
//   - A manager manages the waiters of his own branch. A person of another
//     branch answers not_found, as if they did not exist.
//   - Only the owner adds, changes, moves or switches off a manager. A
//     manager who tries gets forbidden.
//   - The owner belongs to no branch and is reached by none of these routes.
//
// Switching a person off, giving a new PIN and moving all end every login
// the person holds, at once: they raise the token version that the login
// check compares (internal/auth). Every change writes an audit entry in its
// own transaction.
//
// A person deleted is gone from every list, for good, and their code is free.
// The orders, payments and reports that name them stay as they are: the row
// is kept, marked (migration 00049).
package staff

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/passhash"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/staff/staffdb"
)

// CodeLoginTaken answers a login code that somebody already has. It is in
// the API contract.
const CodeLoginTaken apierr.Code = "login_taken"

// CodeSwitchOffFirst refuses to delete somebody who still works here: a
// person with any history is switched off first. It is in the API contract.
const CodeSwitchOffFirst apierr.Code = "switch_off_first"

// The audit actions of this package, as the contract lists them.
const (
	actionCreated  = "staff.created"
	actionUpdated  = "staff.updated"
	actionPINReset = "staff.pin_reset"
	actionMoved    = "staff.moved"
	actionDeleted  = "staff.deleted"
	thingStaff     = "staff"
)

// How many free codes are tried before giving up. With a cafe's few dozen
// people among 9000 codes, the first try is almost always free.
const codeTries = 20

// Shifts is what staff needs from package shifts.
type Shifts interface {
	// TakeStaffOff takes a person off every table of the shifts that are
	// not closed, in the caller's transaction, after the caller has locked
	// the person.
	TakeStaffOff(ctx context.Context, tx db.Tx, staff uuid.UUID) error
}

// Register adds the staff routes.
func Register(api *access.Router, database *db.DB, log *audit.Log, shifts Shifts) {
	h := &handlers{db: database, q: staffdb.New(database), audit: log, shifts: shifts}
	api.Get(access.Manager, "/branches/{branch_id}/staff", h.list)
	api.Post(access.Manager, "/branches/{branch_id}/staff", h.create)
	api.Patch(access.Manager, "/staff/{staff_id}", h.update)
	api.Put(access.Manager, "/staff/{staff_id}/pin", h.resetPIN)
	api.Post(access.Manager, "/staff/{staff_id}/move", h.move)
	api.Delete(access.Manager, "/staff/{staff_id}", h.remove)
}

type handlers struct {
	db     *db.DB
	q      *staffdb.Queries
	audit  *audit.Log
	shifts Shifts
}

// Staff matches the Staff schema in contract/openapi.yaml.
type Staff struct {
	ID       uuid.UUID  `json:"id"`
	BranchID uuid.UUID  `json:"branch_id"`
	Role     actor.Role `json:"role"`
	Name     string     `json:"name"`
	Code     string     `json:"code"`
	Active   bool       `json:"active"`
}

// StaffList matches the StaffList schema in the contract.
type StaffList struct {
	Staff []Staff `json:"staff"`
}

// row is the shape every query of this package answers with. The generated
// row types all have it, so each converts to it.
type row = staffdb.ListStaffRow

func staffOf(r row) Staff {
	s := Staff{ID: r.ID, Role: actor.Role(r.Role), Name: r.Name, Code: r.Login, Active: r.Active}
	if r.BranchID != nil {
		s.BranchID = *r.BranchID
	}
	return s
}

// --- A branch's people --------------------------------------------------------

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
	if _, err := h.q.GetBranchState(ctx, id); db.IsNoRows(err) {
		return uuid.Nil, apierr.NotFound("There is no such branch.")
	} else if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) error {
	branch, err := h.branchFromPath(r)
	if err != nil {
		return err
	}
	rows, err := h.q.ListStaff(r.Context(), branch)
	if err != nil {
		return err
	}
	list := StaffList{Staff: make([]Staff, 0, len(rows))}
	for _, person := range rows {
		list.Staff = append(list.Staff, staffOf(person))
	}
	return httpx.JSON(w, http.StatusOK, list)
}

type staffCreate struct {
	Name string  `json:"name"`
	Role string  `json:"role"`
	Code *string `json:"code"`
	PIN  string  `json:"pin"`
}

// create adds a manager or a waiter to a branch. Without a code, the server
// makes a free one of 4 digits.
func (h *handlers) create(w http.ResponseWriter, r *http.Request) error {
	branch, err := h.branchFromPath(r)
	if err != nil {
		return err
	}
	var req staffCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	role := actor.Role(req.Role)
	if role == actor.RoleManager && !actor.Must(ctx).IsOwner() {
		return apierr.Forbidden("Only the owner adds a manager.")
	}

	var v valid.Fields
	name := v.Name("name", req.Name)
	if role != actor.RoleManager && role != actor.RoleWaiter {
		v.Add("role", "invalid", `Must be "manager" or "waiter".`)
	}
	if req.Code != nil {
		v.Match("code", *req.Code, valid.LoginCode, "2 to 12 letters or digits")
	}
	v.Match("pin", req.PIN, valid.PIN, "4 digits")
	if err := v.Err(); err != nil {
		return err
	}

	// bcrypt is slow on purpose; do it before the transaction holds a
	// connection.
	hash, err := passhash.Hash(req.PIN)
	if err != nil {
		return err
	}

	var created row
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		var err error
		created, err = insertWithFreeCode(ctx, tx, staffdb.CreateStaffParams{
			BranchID: branch, Role: string(role), Name: name, SecretHash: hash,
		}, req.Code)
		if err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionCreated,
			ThingType: thingStaff,
			ThingID:   created.ID,
			BranchID:  branch,
			Details: audit.Details{}.
				Change("name", nil, created.Name).
				Change("role", nil, created.Role).
				Change("code", nil, created.Login),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, staffOf(created))
}

// insertWithFreeCode inserts the person with the code given, or with a free
// one it makes. Each try runs in a savepoint: a refused INSERT would
// otherwise end the whole transaction.
func insertWithFreeCode(ctx context.Context, tx db.Tx, p staffdb.CreateStaffParams, given *string) (row, error) {
	for try := 1; ; try++ {
		if given != nil {
			p.Login = *given
		} else {
			code, err := randomCode()
			if err != nil {
				return row{}, err
			}
			p.Login = code
		}

		sp, err := tx.Begin(ctx)
		if err != nil {
			return row{}, err
		}
		created, err := staffdb.New(sp).CreateStaff(ctx, p)
		if err == nil {
			return row(created), sp.Commit(ctx)
		}
		_ = sp.Rollback(ctx)
		if !db.IsUnique(err, "staff_login_key") {
			return row{}, err
		}
		if given != nil {
			return row{}, apierr.Conflict(CodeLoginTaken, "Somebody already has this code.")
		}
		if try == codeTries {
			return row{}, fmt.Errorf("staff: no free code after %d tries", codeTries)
		}
	}
}

// randomCode returns 4 digits, 1000 to 9999: no code starts with 0, which
// people drop when they read it aloud.
func randomCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(9000))
	if err != nil {
		return "", err
	}
	return fmt.Sprint(1000 + n.Int64()), nil
}

// --- One person ---------------------------------------------------------------

// target loads the person of the address, locked, and answers as the rules
// say: not_found for the owner, for nobody and for a person of another
// branch; forbidden for a manager when the caller is not the owner.
func target(ctx context.Context, q *staffdb.Queries, r *http.Request) (row, error) {
	id, err := access.PathID(r, "staff_id")
	if err != nil {
		return row{}, err
	}
	got, err := q.GetStaffForUpdate(ctx, id)
	if db.IsNoRows(err) || (err == nil && (got.Role == string(actor.RoleOwner) || got.BranchID == nil)) {
		return row{}, apierr.NotFound("There is no such person.")
	}
	if err != nil {
		return row{}, err
	}
	if err := access.RequireBranch(ctx, *got.BranchID); err != nil {
		return row{}, err
	}
	if got.Role == string(actor.RoleManager) && !actor.Must(ctx).IsOwner() {
		return row{}, apierr.Forbidden("Only the owner changes a manager.")
	}
	return row(got), nil
}

type staffUpdate struct {
	Name   httpx.Optional[string] `json:"name"`
	Active httpx.Optional[bool]   `json:"active"`
}

// update renames a person, or switches them off or on. Switching off ends
// every login they hold, and those logins do not come back when the person
// is switched on again.
func (h *handlers) update(w http.ResponseWriter, r *http.Request) error {
	var req staffUpdate
	if err := httpx.DecodePatch(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if req.Name.Set {
		req.Name.Value = v.Name("name", req.Name.Value)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var updated row
	err := h.db.InTx(ctx, func(tx db.Tx) error {
		q := staffdb.New(tx)
		old, err := target(ctx, q, r)
		if err != nil {
			return err
		}
		p := staffdb.UpdateStaffParams{ID: old.ID, Name: old.Name, Active: old.Active}
		if req.Name.Set {
			p.Name = req.Name.Value
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		p.EndLogins = old.Active && !p.Active
		got, err := q.UpdateStaff(ctx, p)
		if err != nil {
			return err
		}
		updated = row(got)
		err = h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionUpdated,
			ThingType: thingStaff,
			ThingID:   updated.ID,
			BranchID:  *updated.BranchID,
			Details: audit.Details{}.
				Change("name", old.Name, updated.Name).
				Change("active", old.Active, updated.Active),
		})
		if err != nil || !p.EndLogins {
			return err
		}
		// Switched off, they serve no table.
		return h.shifts.TakeStaffOff(ctx, tx, updated.ID)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, staffOf(updated))
}

type pinReset struct {
	PIN string `json:"pin"`
}

// resetPIN gives a person a new PIN. Every login they hold stops working,
// and they sign in again with the new PIN.
func (h *handlers) resetPIN(w http.ResponseWriter, r *http.Request) error {
	var req pinReset
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	v.Match("pin", req.PIN, valid.PIN, "4 digits")
	if err := v.Err(); err != nil {
		return err
	}
	hash, err := passhash.Hash(req.PIN)
	if err != nil {
		return err
	}

	ctx := r.Context()
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := staffdb.New(tx)
		person, err := target(ctx, q, r)
		if err != nil {
			return err
		}
		if err := q.SetPIN(ctx, staffdb.SetPINParams{ID: person.ID, SecretHash: hash}); err != nil {
			return err
		}
		// The PIN itself is never in the log; the action says it changed.
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionPINReset,
			ThingType: thingStaff,
			ThingID:   person.ID,
			BranchID:  *person.BranchID,
		})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

type staffMove struct {
	BranchID string `json:"branch_id"`
}

// move puts a person in another branch that is switched on. Every login
// they hold stops working; they sign in again and see only the new branch.
// They are taken off the tables of the old
// branch's shifts that are not closed; the closed ones keep them.
func (h *handlers) move(w http.ResponseWriter, r *http.Request) error {
	var req staffMove
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	to, err := uuid.Parse(req.BranchID)
	if err != nil || len(req.BranchID) != 36 {
		return badBranch("invalid", "Must be the ID of a branch.")
	}

	ctx := r.Context()
	var moved row
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := staffdb.New(tx)
		person, err := target(ctx, q, r)
		if err != nil {
			return err
		}
		from := *person.BranchID

		active, err := q.GetBranchState(ctx, to)
		switch {
		case db.IsNoRows(err):
			return badBranch("not_found", "There is no such branch.")
		case err != nil:
			return err
		case !active:
			return badBranch("switched_off", "The branch is switched off.")
		case to == from:
			return badBranch("same_branch", "The person already works in this branch.")
		}

		got, err := q.MoveStaff(ctx, staffdb.MoveStaffParams{ID: person.ID, BranchID: to})
		if err != nil {
			return err
		}
		moved = row(got)
		// One entry, in the log of the branch the person left: that is
		// where the change was made. Its details name both branches.
		err = h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionMoved,
			ThingType: thingStaff,
			ThingID:   moved.ID,
			BranchID:  from,
			Details:   audit.Details{}.Change("branch_id", from, to),
		})
		if err != nil {
			return err
		}
		return h.shifts.TakeStaffOff(ctx, tx, moved.ID)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, staffOf(moved))
}

// remove deletes a person who is switched off, or who never did anything
// here (added by mistake).
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	err := h.db.InTx(ctx, func(tx db.Tx) error {
		q := staffdb.New(tx)
		person, err := target(ctx, q, r)
		if err != nil {
			return err
		}
		if person.Active {
			found, err := q.StaffHasHistory(ctx, person.ID)
			if err != nil {
				return err
			}
			if found {
				return apierr.Conflict(CodeSwitchOffFirst, "Switch them off first: they have worked here.")
			}
		}
		if err := q.DeleteStaff(ctx, person.ID); err != nil {
			return err
		}
		if err := q.ForgetPhones(ctx, staffdb.ForgetPhonesParams{By: actor.Must(ctx).StaffID, StaffID: person.ID}); err != nil {
			return err
		}
		err = h.audit.Record(ctx, tx, audit.Entry{
			Action: actionDeleted, ThingType: thingStaff, ThingID: person.ID, BranchID: *person.BranchID,
			Details: audit.Details{}.Change("name", person.Name, nil).Change("role", person.Role, nil),
		})
		if err != nil {
			return err
		}
		return h.shifts.TakeStaffOff(ctx, tx, person.ID)
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func badBranch(code, message string) error {
	var v valid.Fields
	v.Add("branch_id", code, message)
	return v.Err()
}
