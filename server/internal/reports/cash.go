package reports

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/reports/reportsdb"
)

// The shift cash check (GOO-135): at the end of a shift each waiter hands
// in the cash they took, a manager enters how much, and the check compares
// it with the cash payments that person took at the branch while the
// shift was open, the tips included.

const (
	actionCashHandedIn = "cash.handed_in"
	thingShift         = "shift"

	// handInMax is the contract's largest amount: a billion birr.
	handInMax = 100_000_000_000
	noteMax   = 200
)

// ShiftCash matches the ShiftCash schema.
type ShiftCash struct {
	ShiftID  uuid.UUID   `json:"shift_id"`
	BranchID uuid.UUID   `json:"branch_id"`
	State    string      `json:"state"`
	OpenedAt *time.Time  `json:"opened_at"`
	ClosedAt *time.Time  `json:"closed_at"`
	People   []CashCheck `json:"people"`
}

// CashCheck matches the CashCheck schema: one person's line.
type CashCheck struct {
	StaffID         uuid.UUID  `json:"staff_id"`
	Name            string     `json:"name"`
	Payments        int32      `json:"payments"`
	ExpectedCents   int64      `json:"expected_cents"`
	TipCents        int64      `json:"tip_cents"`
	HandedInCents   *int64     `json:"handed_in_cents"`
	DifferenceCents *int64     `json:"difference_cents"`
	Note            string     `json:"note"`
	EnteredBy       *uuid.UUID `json:"entered_by"`
	EnteredByName   *string    `json:"entered_by_name"`
	EnteredAt       *time.Time `json:"entered_at"`
}

// cashHandIn is the CashHandIn schema.
type cashHandIn struct {
	HandedInCents *int64  `json:"handed_in_cents"`
	Note          *string `json:"note"`
}

type cashShift = reportsdb.CashShiftRow

func noSuchShift() error { return apierr.NotFound("There is no such shift.") }

// shiftCash is GET /shifts/{shift_id}/cash.
func (s *Reports) shiftCash(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "shift_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out ShiftCash
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := reportsdb.New(tx)
		shift, err := q.CashShift(ctx, id)
		if db.IsNoRows(err) {
			return noSuchShift()
		}
		if err != nil {
			return err
		}
		if err := access.RequireBranch(ctx, shift.BranchID); err != nil {
			return err
		}
		out, err = cashOf(ctx, q, shift)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// setShiftCash is PUT /shifts/{shift_id}/cash/{staff_id}: the cash a
// person handed in. Entering it again replaces it; the log keeps each one.
func (s *Reports) setShiftCash(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "shift_id")
	if err != nil {
		return err
	}
	staffID, err := access.PathID(r, "staff_id")
	if err != nil {
		return err
	}
	var req cashHandIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if req.HandedInCents == nil {
		v.Add("handed_in_cents", "required", "This field is required.")
	} else {
		v.Range("handed_in_cents", *req.HandedInCents, 0, handInMax)
	}
	note := ""
	if req.Note != nil {
		note = v.Text("note", *req.Note, noteMax)
	}
	if err := v.Err(); err != nil {
		return err
	}
	amount := *req.HandedInCents

	ctx := r.Context()
	var line CashCheck
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := reportsdb.New(tx)
		locked, err := q.LockCashShift(ctx, id)
		if db.IsNoRows(err) {
			return noSuchShift()
		}
		if err != nil {
			return err
		}
		shift := cashShift(locked)
		if err := access.RequireBranch(ctx, shift.BranchID); err != nil {
			return err
		}
		if shift.OpenedAt == nil {
			return apierr.Conflict("", "The shift was never opened: it has no cash.")
		}
		branch, err := q.StaffBranch(ctx, staffID)
		if db.IsNoRows(err) || (err == nil && (branch == nil || *branch != shift.BranchID)) {
			return apierr.NotFound("There is no such person in the shift's branch.")
		}
		if err != nil {
			return err
		}

		var before *int64
		old, err := q.CashHandIn(ctx, reportsdb.CashHandInParams{ShiftID: id, StaffID: staffID})
		switch {
		case err == nil:
			before = &old.HandedInCents
		case !db.IsNoRows(err):
			return err
		}
		err = q.SetCashHandIn(ctx, reportsdb.SetCashHandInParams{
			ShiftID:       id,
			BranchID:      shift.BranchID,
			StaffID:       staffID,
			HandedInCents: amount,
			Note:          note,
			EnteredBy:     actor.Must(ctx).StaffID,
			EnteredAt:     s.clock.Now(),
		})
		if err != nil {
			return err
		}
		check, err := cashOf(ctx, q, shift)
		if err != nil {
			return err
		}
		for _, p := range check.People {
			if p.StaffID == staffID {
				line = p
			}
		}
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionCashHandedIn,
			ThingType: thingShift,
			ThingID:   id,
			BranchID:  shift.BranchID,
			Details: audit.Details{
				"staff_id":        staffID,
				"staff_name":      line.Name,
				"handed_in_cents": map[string]any{"from": before, "to": amount},
				"expected_cents":  line.ExpectedCents,
				"note":            note,
			},
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, line)
}

// cashOf is a shift's cash check, read in q's transaction. A shift never
// opened has no cash; one still open counts up to now.
func cashOf(ctx context.Context, q *reportsdb.Queries, shift cashShift) (ShiftCash, error) {
	out := ShiftCash{
		ShiftID:  shift.ID,
		BranchID: shift.BranchID,
		State:    shift.State,
		OpenedAt: shift.OpenedAt,
		ClosedAt: shift.ClosedAt,
		People:   []CashCheck{},
	}
	if shift.OpenedAt == nil {
		return out, nil
	}
	rows, err := q.ShiftCash(ctx, reportsdb.ShiftCashParams{
		ShiftID:  shift.ID,
		BranchID: shift.BranchID,
		Since:    *shift.OpenedAt,
		Until:    shift.ClosedAt,
	})
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		c := CashCheck{
			StaffID:       row.StaffID,
			Name:          row.Name,
			Payments:      row.Payments,
			ExpectedCents: row.ExpectedCents,
			TipCents:      row.TipCents,
			HandedInCents: row.HandedInCents,
			Note:          row.Note,
			EnteredBy:     row.EnteredBy,
			EnteredByName: row.EnteredByName,
			EnteredAt:     row.EnteredAt,
		}
		if c.HandedInCents != nil {
			difference := *c.HandedInCents - c.ExpectedCents
			c.DifferenceCents = &difference
		}
		out.People = append(out.People, c)
	}
	return out, nil
}
