// Package shifts is who serves which tables: a branch's shifts, and in each
// shift, which waiter has which tables.
//
//	GET   /api/v1/branches/{branch_id}/shifts          manager  the branch's shifts
//	POST  /api/v1/branches/{branch_id}/shifts          manager  plan a shift
//	GET   /api/v1/branches/{branch_id}/shifts/current  staff    the open shift, or none
//	GET   /api/v1/shifts/{shift_id}                    manager  a shift
//	PATCH /api/v1/shifts/{shift_id}                    manager  rename a shift
//	PUT   /api/v1/shifts/{shift_id}/assignments        manager  set which waiter has which tables
//	POST  /api/v1/shifts/{shift_id}/open               manager  open a shift
//	POST  /api/v1/shifts/{shift_id}/close              manager  close a shift
//
// A shift is planned, then open, then closed. A manager opens and closes it;
// the clock does not (point 8 of the backend plan, as the contract has it).
// While a shift is open, its assignments say whose each table is. A closed
// shift is a record and never changes.
//
// What holds whatever the order of the requests:
//
//   - A branch has at most one open shift (a unique index).
//   - In one shift a table has one waiter, and the table is of the shift's
//     branch (the primary key and a foreign key).
//   - A shift that is not closed names only tables that are switched on, and
//     waiters of its branch who are switched on. Setting the assignments
//     locks the tables and people it names before the shift. Switching a
//     table or a person off, or moving a person, locks them too, then takes
//     them off those shifts in the same transaction: packages tables and
//     staff call TakeTableOff and TakeStaffOff.
//
// Every change writes an audit entry. A change of assignments is logged as
// shift.assignments_set, with each table whose waiter changed: the waiter's
// ID from and to, null for none.
package shifts

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/shifts/shiftsdb"
)

// The error codes of this package. They are in the API contract.
const (
	CodeShiftAlreadyOpen apierr.Code = "shift_already_open"
	CodeShiftClosed      apierr.Code = "shift_closed"
)

// The audit actions of this package, as the contract lists them.
const (
	actionCreated        = "shift.created"
	actionUpdated        = "shift.updated"
	actionAssignmentsSet = "shift.assignments_set"
	actionOpened         = "shift.opened"
	actionClosed         = "shift.closed"
	thingShift           = "shift"
)

// The states of a shift, as the database and the contract write them.
const (
	statePlanned = "planned"
	stateOpen    = "open"
	stateClosed  = "closed"
)

// Service is live service, as package shifts needs it: told when who serves
// which tables of a branch changes, so that the tables' open requests follow
// and the screens are told. Package service provides it.
type Service interface {
	// TablesChanged is called last in the transaction of the change.
	TablesChanged(ctx context.Context, tx db.Tx, branch uuid.UUID) error
}

// Shifts serves the routes of the shifts, and takes tables and people off
// them for packages tables and staff.
type Shifts struct {
	db      *db.DB
	q       *shiftsdb.Queries
	audit   *audit.Log
	clock   clock.Clock
	service Service
}

// New returns the shifts feature. A nil clock means the real one.
func New(database *db.DB, log *audit.Log, c clock.Clock, svc Service) *Shifts {
	if c == nil {
		c = clock.System()
	}
	return &Shifts{db: database, q: shiftsdb.New(database), audit: log, clock: c, service: svc}
}

// Register adds the routes of the shifts.
func (s *Shifts) Register(api *access.Router) {
	api.Get(access.Manager, "/branches/{branch_id}/shifts", s.list)
	api.Post(access.Manager, "/branches/{branch_id}/shifts", s.create)
	api.Get(access.Staff, "/branches/{branch_id}/shifts/current", s.current)
	api.Get(access.Manager, "/shifts/{shift_id}", s.get)
	api.Patch(access.Manager, "/shifts/{shift_id}", s.rename)
	api.Put(access.Manager, "/shifts/{shift_id}/assignments", s.setAssignments)
	api.Post(access.Manager, "/shifts/{shift_id}/open", s.openShift)
	api.Post(access.Manager, "/shifts/{shift_id}/close", s.closeShift)
}

// Shift matches the Shift schema in contract/openapi.yaml.
type Shift struct {
	ID          uuid.UUID    `json:"id"`
	BranchID    uuid.UUID    `json:"branch_id"`
	Name        string       `json:"name"`
	State       string       `json:"state"`
	OpenedAt    *time.Time   `json:"opened_at"`
	ClosedAt    *time.Time   `json:"closed_at"`
	Assignments []Assignment `json:"assignments"`
}

// Assignment matches the TableAssignment schema: the waiter who has a table.
type Assignment struct {
	TableID uuid.UUID `json:"table_id"`
	StaffID uuid.UUID `json:"staff_id"`
}

// ShiftList matches the ShiftList schema.
type ShiftList struct {
	Shifts []Shift `json:"shifts"`
}

// CurrentShift matches the CurrentShift schema: Shift is nil when no shift
// is open.
type CurrentShift struct {
	Shift *Shift `json:"shift"`
}

// shiftRow is a shift as every query returns it.
type shiftRow = shiftsdb.GetShiftRow

// withAssignments is the shifts with their assignments, by table number.
func withAssignments(ctx context.Context, q *shiftsdb.Queries, rows ...shiftRow) ([]Shift, error) {
	ids := make([]uuid.UUID, len(rows))
	out := make([]Shift, len(rows))
	at := make(map[uuid.UUID]int, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
		at[r.ID] = i
		out[i] = Shift{
			ID: r.ID, BranchID: r.BranchID, Name: r.Name, State: r.State,
			OpenedAt: r.OpenedAt, ClosedAt: r.ClosedAt, Assignments: []Assignment{},
		}
	}
	list, err := q.ListAssignments(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, a := range list {
		i := at[a.ShiftID]
		out[i].Assignments = append(out[i].Assignments, Assignment{TableID: a.TableID, StaffID: a.StaffID})
	}
	return out, nil
}

// one is a shift with its assignments.
func one(ctx context.Context, q *shiftsdb.Queries, row shiftRow) (Shift, error) {
	list, err := withAssignments(ctx, q, row)
	if err != nil {
		return Shift{}, err
	}
	return list[0], nil
}

// branchFromPath is the branch of the path, if the caller works in it and
// it exists.
func (s *Shifts) branchFromPath(r *http.Request) (uuid.UUID, error) {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return uuid.Nil, err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, id); err != nil {
		return uuid.Nil, err
	}
	// A manager's own branch exists; the owner may have typed any ID.
	exists, err := s.q.BranchExists(ctx, id)
	if err != nil {
		return uuid.Nil, err
	}
	if !exists {
		return uuid.Nil, apierr.NotFound("There is no such branch.")
	}
	return id, nil
}

// --- Reading ---------------------------------------------------------------------

// list answers every shift that is not closed and the last 20 closed ones,
// newest first, read in one snapshot.
func (s *Shifts) list(w http.ResponseWriter, r *http.Request) error {
	branch, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out ShiftList
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := shiftsdb.New(tx)
		rows, err := q.ListShifts(ctx, branch)
		if err != nil {
			return err
		}
		shifts := make([]shiftRow, len(rows))
		for i, row := range rows {
			shifts[i] = shiftRow(row)
		}
		out.Shifts, err = withAssignments(ctx, q, shifts...)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// current answers the branch's open shift. The waiter app reads it to show
// each waiter the waiter's own tables.
func (s *Shifts) current(w http.ResponseWriter, r *http.Request) error {
	branch, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out CurrentShift
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := shiftsdb.New(tx)
		row, err := q.GetOpenShift(ctx, branch)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		shift, err := one(ctx, q, shiftRow(row))
		out.Shift = &shift
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Shifts) get(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "shift_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out Shift
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := shiftsdb.New(tx)
		row, err := q.GetShift(ctx, id)
		if db.IsNoRows(err) {
			return noSuchShift()
		}
		if err != nil {
			return err
		}
		if err := access.RequireBranch(ctx, row.BranchID); err != nil {
			return err
		}
		out, err = one(ctx, q, row)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func noSuchShift() error { return apierr.NotFound("There is no such shift.") }

// --- Changing a shift ------------------------------------------------------------

type shiftName struct {
	Name string `json:"name"`
}

// create plans a shift: no tables yet, and nothing follows it until it is
// opened.
func (s *Shifts) create(w http.ResponseWriter, r *http.Request) error {
	branch, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	var req shiftName
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var row shiftRow
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		created, err := shiftsdb.New(tx).CreateShift(ctx, shiftsdb.CreateShiftParams{BranchID: branch, Name: name})
		if err != nil {
			return err
		}
		row = shiftRow(created)
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionCreated,
			ThingType: thingShift,
			ThingID:   row.ID,
			BranchID:  branch,
			Details:   audit.Details{}.Change("name", nil, row.Name),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, Shift{
		ID: row.ID, BranchID: row.BranchID, Name: row.Name, State: row.State, Assignments: []Assignment{},
	})
}

// change runs fn on the shift of the path, locked, if the caller works in
// its branch. The shift answers with its assignments as they are after fn.
func (s *Shifts) change(r *http.Request, fn func(q *shiftsdb.Queries, tx db.Tx, shift shiftRow) (shiftRow, error)) (Shift, error) {
	id, err := access.PathID(r, "shift_id")
	if err != nil {
		return Shift{}, err
	}
	ctx := r.Context()
	var out Shift
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := shiftsdb.New(tx)
		row, err := lockShift(ctx, q, id)
		if err != nil {
			return err
		}
		if row, err = fn(q, tx, row); err != nil {
			return err
		}
		out, err = one(ctx, q, row)
		return err
	})
	return out, err
}

// lockShift is a shift, locked until the transaction ends, if the caller
// works in its branch.
func lockShift(ctx context.Context, q *shiftsdb.Queries, id uuid.UUID) (shiftRow, error) {
	row, err := q.GetShiftForUpdate(ctx, id)
	if db.IsNoRows(err) {
		return shiftRow{}, noSuchShift()
	}
	if err != nil {
		return shiftRow{}, err
	}
	return shiftRow(row), access.RequireBranch(ctx, row.BranchID)
}

func shiftIsClosed() error {
	return apierr.Conflict(CodeShiftClosed, "The shift is closed. A closed shift is a record and does not change.")
}

// rename gives a shift that is not closed a new name.
func (s *Shifts) rename(w http.ResponseWriter, r *http.Request) error {
	var req shiftName
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	name := v.Name("name", req.Name)
	if err := v.Err(); err != nil {
		return err
	}
	ctx := r.Context()
	out, err := s.change(r, func(q *shiftsdb.Queries, tx db.Tx, old shiftRow) (shiftRow, error) {
		if old.State == stateClosed {
			return old, shiftIsClosed()
		}
		renamed, err := q.RenameShift(ctx, shiftsdb.RenameShiftParams{ID: old.ID, Name: name})
		if err != nil {
			return old, err
		}
		return shiftRow(renamed), s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionUpdated,
			ThingType: thingShift,
			ThingID:   old.ID,
			BranchID:  old.BranchID,
			Details:   audit.Details{}.Change("name", old.Name, renamed.Name),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// openShift opens a planned shift. From this moment its assignments say whose
// each table is. A shift that is open already answers as it is, and nothing
// is logged: nothing changed.
func (s *Shifts) openShift(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	out, err := s.change(r, func(q *shiftsdb.Queries, tx db.Tx, old shiftRow) (shiftRow, error) {
		switch old.State {
		case stateOpen:
			return old, nil
		case stateClosed:
			return old, apierr.Conflict(CodeShiftClosed, "The shift is closed. A closed shift is not opened again.")
		}
		opened, err := q.OpenShift(ctx, shiftsdb.OpenShiftParams{ID: old.ID, OpenedAt: ptr(s.clock.Now())})
		if db.IsUnique(err, "shifts_one_open_per_branch") {
			return old, apierr.Conflict(CodeShiftAlreadyOpen, "Another shift of the branch is open. Close it first.")
		}
		if err != nil {
			return old, err
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionOpened,
			ThingType: thingShift,
			ThingID:   old.ID,
			BranchID:  old.BranchID,
			Details:   audit.Details{}.Change("state", old.State, opened.State),
		})
		if err != nil {
			return old, err
		}
		return shiftRow(opened), s.service.TablesChanged(ctx, tx, old.BranchID)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// closeShift closes a shift, open or planned. Until another one is opened, no
// table of the branch has a waiter. A shift that is closed already answers
// as it is, and nothing is logged.
func (s *Shifts) closeShift(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	out, err := s.change(r, func(q *shiftsdb.Queries, tx db.Tx, old shiftRow) (shiftRow, error) {
		if old.State == stateClosed {
			return old, nil
		}
		closed, err := q.CloseShift(ctx, shiftsdb.CloseShiftParams{ID: old.ID, ClosedAt: ptr(s.clock.Now())})
		if err != nil {
			return old, err
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionClosed,
			ThingType: thingShift,
			ThingID:   old.ID,
			BranchID:  old.BranchID,
			Details:   audit.Details{}.Change("state", old.State, closed.State),
		})
		if err != nil || old.State != stateOpen {
			return shiftRow(closed), err
		}
		return shiftRow(closed), s.service.TablesChanged(ctx, tx, old.BranchID)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func ptr[T any](v T) *T { return &v }

// --- Assignments -----------------------------------------------------------------

type assignmentsBody struct {
	Assignments []struct {
		TableID string `json:"table_id"`
		StaffID string `json:"staff_id"`
	} `json:"assignments"`
}

// setAssignments replaces a shift's assignments with the list sent. A table
// left out has no waiter in this shift. On the open shift, it is how a
// table moves to another waiter during service.
func (s *Shifts) setAssignments(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "shift_id")
	if err != nil {
		return err
	}
	var req assignmentsBody
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if req.Assignments == nil {
		v.Add("assignments", "required", "This field is required. An empty list takes every table from every waiter.")
	}
	tables := make([]uuid.UUID, len(req.Assignments))
	staff := make([]uuid.UUID, len(req.Assignments))
	seen := make(map[uuid.UUID]bool, len(req.Assignments))
	for i, a := range req.Assignments {
		tableField := fmt.Sprintf("assignments.%d.table_id", i)
		tables[i] = v.ID(tableField, a.TableID, "a table")
		staff[i] = v.ID(fmt.Sprintf("assignments.%d.staff_id", i), a.StaffID, "a waiter")
		if tables[i] != uuid.Nil && seen[tables[i]] {
			v.Add(tableField, "duplicate", "This table is already in the list: in one shift, a table has one waiter.")
		}
		seen[tables[i]] = true
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var out Shift
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := shiftsdb.New(tx)
		// The shift's branch never changes, so it is read before the shift
		// is locked: the tables and people are locked first, in the order
		// that switching them off locks them.
		found, err := q.GetShift(ctx, id)
		if db.IsNoRows(err) {
			return noSuchShift()
		}
		if err != nil {
			return err
		}
		if err := access.RequireBranch(ctx, found.BranchID); err != nil {
			return err
		}
		problems, err := checkAssignments(ctx, q, found.BranchID, tables, staff)
		if err != nil {
			return err
		}
		shift, err := lockShift(ctx, q, id)
		if err != nil {
			return err
		}
		if shift.State == stateClosed {
			return shiftIsClosed()
		}
		if err := problems.Err(); err != nil {
			return err
		}

		before, err := q.ListAssignments(ctx, []uuid.UUID{shift.ID})
		if err != nil {
			return err
		}
		if err := q.ClearAssignments(ctx, shift.ID); err != nil {
			return err
		}
		err = q.AddAssignments(ctx, shiftsdb.AddAssignmentsParams{
			ShiftID: shift.ID, BranchID: shift.BranchID, TableIds: tables, StaffIds: staff,
		})
		if err != nil {
			return err
		}
		if out, err = one(ctx, q, shift); err != nil {
			return err
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionAssignmentsSet,
			ThingType: thingShift,
			ThingID:   shift.ID,
			BranchID:  shift.BranchID,
			Details:   changes(before, out.Assignments),
		})
		if err != nil || shift.State != stateOpen {
			return err
		}
		return s.service.TablesChanged(ctx, tx, shift.BranchID)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// checkAssignments locks the tables and people named, and returns what is
// wrong with each entry: a table that is not of the branch or is switched
// off; a person who is not of the branch, is switched off, or is not a
// waiter.
func checkAssignments(ctx context.Context, q *shiftsdb.Queries, branch uuid.UUID, tables, staff []uuid.UUID) (*valid.Fields, error) {
	var v valid.Fields
	switchedOn, err := q.LockTables(ctx, shiftsdb.LockTablesParams{BranchID: branch, TableIds: tables})
	if err != nil {
		return nil, err
	}
	people, err := q.LockStaff(ctx, shiftsdb.LockStaffParams{BranchID: &branch, StaffIds: staff})
	if err != nil {
		return nil, err
	}
	usable := make(map[uuid.UUID]bool, len(switchedOn))
	for _, id := range switchedOn {
		usable[id] = true
	}
	who := make(map[uuid.UUID]shiftsdb.LockStaffRow, len(people))
	for _, p := range people {
		who[p.ID] = p
	}
	for i := range tables {
		if !usable[tables[i]] {
			v.Add(fmt.Sprintf("assignments.%d.table_id", i), "not_found", "There is no such table in this branch, or it is switched off.")
		}
		field := fmt.Sprintf("assignments.%d.staff_id", i)
		switch p, ok := who[staff[i]]; {
		case !ok || !p.Active:
			v.Add(field, "not_found", "There is no such person in this branch, or they are switched off.")
		case p.Role != "waiter":
			v.Add(field, "not_a_waiter", "Only a waiter has tables.")
		}
	}
	return &v, nil
}

// changes is what an audit entry says about new assignments: each table
// whose waiter changed, from and to. None is null.
func changes(before []shiftsdb.ListAssignmentsRow, after []Assignment) audit.Details {
	was := make(map[uuid.UUID]*uuid.UUID, len(before))
	for _, a := range before {
		was[a.TableID] = &a.StaffID
	}
	d := audit.Details{}
	for _, a := range after {
		d.Change(a.TableID.String(), was[a.TableID], &a.StaffID)
		delete(was, a.TableID)
	}
	for table, staff := range was {
		d.Change(table.String(), staff, nil)
	}
	return d
}

// --- For packages tables and staff ----------------------------------------------

// TakeTableOff takes a table off every shift that is not closed, in the
// caller's transaction. Package tables calls it when a table is switched
// off, after locking the table. Each shift that changes is logged.
func (s *Shifts) TakeTableOff(ctx context.Context, tx db.Tx, table uuid.UUID) error {
	taken, err := shiftsdb.New(tx).TakeTableOff(ctx, table)
	if err != nil {
		return err
	}
	return s.logTakenOff(ctx, tx, taken)
}

// TakeStaffOff takes a person off every table of the shifts that are not
// closed, in the caller's transaction. Package staff calls it when a person
// is switched off or moved to another branch, after locking the person.
// Each shift that changes is logged.
func (s *Shifts) TakeStaffOff(ctx context.Context, tx db.Tx, staff uuid.UUID) error {
	taken, err := shiftsdb.New(tx).TakeStaffOff(ctx, staff)
	if err != nil {
		return err
	}
	return s.logTakenOff(ctx, tx, taken)
}

// logTakenOff writes one entry per shift, with each table that lost its
// waiter.
func (s *Shifts) logTakenOff(ctx context.Context, tx db.Tx, taken []shiftsdb.ShiftAssignment) error {
	var order []uuid.UUID
	entries := map[uuid.UUID]audit.Entry{}
	for _, a := range taken {
		e, ok := entries[a.ShiftID]
		if !ok {
			e = audit.Entry{
				Action:    actionAssignmentsSet,
				ThingType: thingShift,
				ThingID:   a.ShiftID,
				BranchID:  a.BranchID,
				Details:   audit.Details{},
			}
			entries[a.ShiftID] = e
			order = append(order, a.ShiftID)
		}
		e.Details.Change(a.TableID.String(), &a.StaffID, nil)
	}
	var branches []uuid.UUID
	for _, id := range order {
		if err := s.audit.Record(ctx, tx, entries[id]); err != nil {
			return err
		}
		if b := entries[id].BranchID; !slices.Contains(branches, b) {
			branches = append(branches, b)
		}
	}
	for _, b := range branches {
		if err := s.service.TablesChanged(ctx, tx, b); err != nil {
			return err
		}
	}
	return nil
}
