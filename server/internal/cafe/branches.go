package cafe

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe/cafedb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// Branch matches the Branch schema in contract/openapi.yaml.
type Branch struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	// NameAm is the name in Amharic, for the guest page; null for none.
	NameAm  *string `json:"name_am"`
	Address string  `json:"address"`
	Active  bool    `json:"active"`
	// CoverURL is the branch's own cover on the guest page; null for none.
	CoverURL *string `json:"cover_url"`
	// ClosingTime ends the branch's day: "HH:MM", Addis time (point 24).
	ClosingTime string `json:"closing_time"`
	// Deleted is a branch kept only for the history that names it.
	Deleted bool `json:"deleted"`
}

// BranchList matches the BranchList schema in the contract.
type BranchList struct {
	Branches []Branch `json:"branches"`
}

// BranchName matches the BranchName schema in the contract.
type BranchName struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// BranchNameList matches the BranchNameList schema in the contract.
type BranchNameList struct {
	Branches []BranchName `json:"branches"`
}

func branchOf(b cafedb.Branch) Branch {
	return Branch{
		ID: b.ID, Name: b.Name, NameAm: b.NameAm, Address: b.Address, Active: b.Active,
		CoverURL: PhotoURL(b.Cover), ClosingTime: clockTime(b.ClosingMinute),
		Deleted: b.DeletedAt != nil,
	}
}

// clockTime is minutes after midnight as "HH:MM".
func clockTime(minute int16) string {
	return fmt.Sprintf("%02d:%02d", minute/60, minute%60)
}

// closingTime is "HH:MM", from 00:00 to 23:59.
var closingTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

type closingTimeSet struct {
	ClosingTime string `json:"closing_time"`
}

// setClosingTime is PUT /branches/{branch_id}/closing-time: the time the
// branch's day ends, from the day in progress on. The night report
// (package reports) reads it; a day that has ended keeps its own end.
func (h *handlers) setClosingTime(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, id); err != nil {
		return err
	}
	var req closingTimeSet
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	v.Match("closing_time", req.ClosingTime, closingTime, "a time from 00:00 to 23:59")
	if err := v.Err(); err != nil {
		return err
	}
	hours, _ := strconv.Atoi(req.ClosingTime[:2])
	minutes, _ := strconv.Atoi(req.ClosingTime[3:])

	var b cafedb.Branch
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := cafedb.New(tx)
		old, err := q.GetBranchForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such branch.")
		}
		if err != nil {
			return err
		}
		b, err = q.SetClosingMinute(ctx, cafedb.SetClosingMinuteParams{ID: id, ClosingMinute: int16(hours*60 + minutes)})
		if err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionClosingTime,
			ThingType: thingBranch,
			ThingID:   b.ID,
			BranchID:  b.ID,
			Details:   audit.Details{}.Change("closing_time", clockTime(old.ClosingMinute), clockTime(b.ClosingMinute)),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, branchOf(b))
}

// listBranches answers with the branches the caller works for: every branch
// for the owner, his own for a manager or a waiter. The branch comes from
// the login; the request cannot ask for another one. The owner may ask for
// the deleted ones too (?deleted=true): old orders and reports name them.
func (h *handlers) listBranches(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := actor.Must(ctx)

	var rows []cafedb.Branch
	if caller.IsOwner() {
		all, err := h.q.ListBranches(ctx, r.URL.Query().Get("deleted") == "true")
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
		list.Branches = append(list.Branches, branchOf(b))
	}
	return httpx.JSON(w, http.StatusOK, list)
}

// listBranchNames answers with the branches that are switched on, by name:
// what a manager chooses from when he moves a waiter. GET /branches gives
// him his own branch only.
func (h *handlers) listBranchNames(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.q.ListActiveBranchNames(r.Context())
	if err != nil {
		return err
	}
	list := BranchNameList{Branches: make([]BranchName, 0, len(rows))}
	for _, b := range rows {
		list.Branches = append(list.Branches, BranchName{ID: b.ID, Name: b.Name})
	}
	return httpx.JSON(w, http.StatusOK, list)
}

type branchCreate struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// createBranch adds a branch: switched on, and empty.
func (h *handlers) createBranch(w http.ResponseWriter, r *http.Request) error {
	var req branchCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	address := v.Text("address", req.Address, valid.AddressMax)
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var b cafedb.Branch
	err := h.db.InTx(ctx, func(tx db.Tx) error {
		var err error
		b, err = cafedb.New(tx).CreateBranch(ctx, cafedb.CreateBranchParams{Name: name, Address: address})
		if err != nil {
			return branchWriteError(err)
		}
		details := audit.Details{}.Change("name", nil, b.Name)
		if b.Address != "" {
			details.Change("address", nil, b.Address)
		}
		// A new branch belongs to the whole cafe's log, not to its own
		// (the contract, GET /audit-log).
		if err := h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionBranchCreated,
			ThingType: thingBranch,
			ThingID:   b.ID,
			Details:   details,
		}); err != nil {
			return err
		}
		if h.newBranch == nil {
			return nil
		}
		return h.newBranch(ctx, tx, b.ID)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, branchOf(b))
}

type branchUpdate struct {
	Name    httpx.Optional[string] `json:"name"`
	NameAm  httpx.Nullable[string] `json:"name_am"`
	Address httpx.Optional[string] `json:"address"`
	Active  httpx.Optional[bool]   `json:"active"`
}

// updateBranch changes a branch, or switches it off or on. Switching it off
// closes it to guests (GOO-123 reads it); nothing is deleted.
func (h *handlers) updateBranch(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	var req branchUpdate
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
	if req.Address.Set {
		req.Address.Value = v.Text("address", req.Address.Value, valid.AddressMax)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var b cafedb.Branch
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := cafedb.New(tx)
		old, err := q.GetBranchForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such branch.")
		}
		if err != nil {
			return err
		}

		p := cafedb.UpdateBranchParams{ID: old.ID, Name: old.Name, NameAm: old.NameAm, Address: old.Address, Active: old.Active}
		if req.NameAm.Set {
			p.NameAm = nameAm
		}
		if req.Name.Set {
			p.Name = req.Name.Value
		}
		if req.Address.Set {
			p.Address = req.Address.Value
		}
		if req.Active.Set {
			p.Active = req.Active.Value
		}
		b, err = q.UpdateBranch(ctx, p)
		if err != nil {
			return branchWriteError(err)
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionBranchUpdated,
			ThingType: thingBranch,
			ThingID:   b.ID,
			BranchID:  b.ID,
			Details: audit.Details{}.
				Change("name", old.Name, b.Name).
				Change("name_am", old.NameAm, b.NameAm).
				Change("address", old.Address, b.Address).
				Change("active", old.Active, b.Active),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, branchOf(b))
}

type branchDelete struct {
	Password string `json:"password"`
}

// deleteBranch is POST /branches/{branch_id}/delete: the branch is gone from
// every list, for good, with its people and its own bank accounts. Its
// orders, payments and reports stay, under its name. The owner types their
// password for it. The branch is switched off first, unless it never served
// anybody; and no guest may be at its tables.
func (h *handlers) deleteBranch(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	var req branchDelete
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Password == "" {
		var v valid.Fields
		v.Add("password", "required", "This field is required.")
		return v.Err()
	}
	if h.confirm == nil {
		return apierr.Forbidden("Branches cannot be deleted here.")
	}
	if err := h.confirm(r, req.Password); err != nil {
		return err
	}

	ctx := r.Context()
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := cafedb.New(tx)
		b, err := q.GetBranchForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such branch.")
		}
		if err != nil {
			return err
		}
		busy, err := q.BranchBusy(ctx, id)
		if err != nil {
			return err
		}
		if busy {
			return apierr.Conflict(CodeBranchBusy, "Guests are at its tables: close their bills first.")
		}
		if b.Active {
			found, err := q.BranchHasHistory(ctx, id)
			if err != nil {
				return err
			}
			if found {
				return apierr.Conflict(CodeSwitchOffFirst, "Switch the branch off first: it has a history.")
			}
		}
		people, err := q.DeleteBranchStaff(ctx, id)
		if err != nil {
			return err
		}
		ids, names := make([]uuid.UUID, len(people)), make([]string, len(people))
		for i, p := range people {
			ids[i], names[i] = p.ID, p.Name
		}
		if err := q.ForgetPhones(ctx, cafedb.ForgetPhonesParams{By: actor.Must(ctx).StaffID, StaffIds: ids}); err != nil {
			return err
		}
		if err := q.CloseBranchShifts(ctx, id); err != nil {
			return err
		}
		accounts, err := q.ForgetBranchAccounts(ctx, id)
		if err != nil {
			return err
		}
		if accounts > 0 {
			if err := q.BankAccountsChanged(ctx, actor.Must(ctx).StaffID); err != nil {
				return err
			}
		}
		if err := q.DeleteBranch(ctx, id); err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionBranchDeleted,
			ThingType: thingBranch,
			ThingID:   id,
			BranchID:  id,
			Details:   audit.Details{}.Change("name", b.Name, nil).Change("staff", names, nil),
		})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// branchWriteError says "name_taken" for the one refusal a client can cause.
func branchWriteError(err error) error {
	if db.IsUnique(err, "branches_name_key") {
		return apierr.Conflict(CodeNameTaken, "A branch already has this name.")
	}
	return err
}
