package shifts

import (
	"context"
	"slices"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/shifts/shiftsdb"
)

// The staff pages' Live: a table given to another waiter
// (docs/WEB-LIVE-REPORTS.md, stage A, decision 3).

const (
	actionWaiterChanged = "table.waiter_changed"
	thingTable          = "table"

	// CodeNoOpenShift: no shift is open, so there is nobody to give it to.
	CodeNoOpenShift apierr.Code = "no_open_shift"
)

// GiveTable gives the table to the waiter in the branch's open shift, as a
// manager's PUT /shifts/{shift_id}/assignments would for that one table. The
// shifts planned for later, and the standing plans, do not change. The
// caller has checked the branch is theirs and the table is of it.
func (s *Shifts) GiveTable(ctx context.Context, branch, table, waiter uuid.UUID) error {
	return s.db.InTx(ctx, func(tx db.Tx) error {
		q := shiftsdb.New(tx)
		open, err := q.GetOpenShiftPlan(ctx, branch)
		if db.IsNoRows(err) {
			return apierr.Conflict(CodeNoOpenShift, "No shift is open: open one first.")
		}
		if err != nil {
			return err
		}
		on, err := q.LockTables(ctx, shiftsdb.LockTablesParams{BranchID: branch, TableIds: []uuid.UUID{table}})
		if err != nil {
			return err
		}
		if len(on) == 0 {
			return apierr.NotFound("There is no such table in this branch.")
		}
		people, err := q.LockStaff(ctx, shiftsdb.LockStaffParams{BranchID: &branch, StaffIds: []uuid.UUID{waiter}})
		if err != nil {
			return err
		}
		if len(people) == 0 || !people[0].Active || people[0].Role != "waiter" {
			return apierr.Validation(apierr.Field{Field: "staff_id", Code: "not_a_waiter", Message: "Not a waiter of this branch, or switched off."})
		}
		before, err := q.ListAssignments(ctx, []uuid.UUID{open.ID})
		if err != nil {
			return err
		}
		var tables, staff []uuid.UUID
		var was any
		for _, a := range before {
			if a.TableID == table {
				was = a.StaffID
				continue
			}
			tables, staff = append(tables, a.TableID), append(staff, a.StaffID)
		}
		if was == waiter {
			return nil
		}
		tables, staff = append(tables, table), append(staff, waiter)
		if err := q.ClearAssignments(ctx, open.ID); err != nil {
			return err
		}
		err = q.AddAssignments(ctx, shiftsdb.AddAssignmentsParams{
			ShiftID: open.ID, BranchID: branch, TableIds: slices.Clip(tables), StaffIds: slices.Clip(staff),
		})
		if err != nil {
			return err
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action: actionWaiterChanged, ThingType: thingTable, ThingID: table, BranchID: branch,
			Details: audit.Details{"shift_id": open.ID}.Change("staff_id", was, waiter),
		})
		if err != nil {
			return err
		}
		return s.service.TablesChanged(ctx, tx, branch)
	})
}
