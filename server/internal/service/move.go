package service

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/service/servicedb"
)

// Moving guests to another table (decided by Bisrat Beriso, 10 Dec 2026):
// everything of the guests goes with them to a free table, and their table
// is free. Their visit, its orders and payments and printed bill, the
// orders that wait, the calls, "bill please" and an alert to every waiter
// move; the guests' phones follow, and keep working there. The waiter who
// moved them keeps serving them: a table that is not theirs joins their
// tables, as when they help at it.

// The waiter app's refusals of a move.
const (
	CodeNotFree        apierr.Code = "not_free"
	CodeSameTable      apierr.Code = "same_table"
	CodePayingTogether apierr.Code = "paying_together"
)

const (
	actionGuestsMoved = "table.guests_moved"
	thingTable        = "table"
	eventVisitMoved   = "visit.moved"
)

// moveBody matches the WaiterMoveRequest schema.
type moveBody struct {
	ToTableID *string `json:"to_table_id"`
}

// moveGuests is POST /tables/{table_id}/move.
func (s *Service) moveGuests(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	fromID, err := access.PathID(r, "table_id")
	if err != nil {
		return noTable()
	}
	var body moveBody
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	if body.ToTableID == nil {
		return apierr.BadRequest("to_table_id is required.")
	}
	toID, err := uuid.Parse(*body.ToTableID)
	if err != nil {
		return noTable()
	}
	if toID == fromID {
		return apierr.Conflict(CodeSameTable, "The guests are at this table already.")
	}

	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		rows, err := q.LockTablesToMove(ctx, []uuid.UUID{fromID, toID})
		if err != nil {
			return err
		}
		var from, to *servicedb.LockTablesToMoveRow
		for i := range rows {
			if access.RequireBranch(ctx, rows[i].BranchID) != nil {
				continue
			}
			if rows[i].ID == fromID {
				from = &rows[i]
			} else if rows[i].Active {
				to = &rows[i]
			}
		}
		if from == nil || to == nil || from.BranchID != to.BranchID {
			return noTable()
		}

		var visit *uuid.UUID
		switch v, err := q.OpenVisit(ctx, from.ID); {
		case err == nil:
			visit = &v.ID
		case !db.IsNoRows(err):
			return err
		}
		if visit != nil {
			together, err := q.VisitPaysTogether(ctx, *visit)
			if err != nil {
				return err
			}
			if together {
				return apierr.Conflict(CodePayingTogether, "This table pays together with others: undo that first.")
			}
		}
		free, err := q.TableIsFree(ctx, to.ID)
		if err != nil {
			return err
		}
		if !free {
			return apierr.Conflict(CodeNotFree, "The other table has guests of its own.")
		}

		if visit != nil {
			if err := q.MoveVisit(ctx, servicedb.MoveVisitParams{ToTable: to.ID, ID: *visit}); err != nil {
				return err
			}
		}
		if err := q.MoveOrders(ctx, servicedb.MoveOrdersParams{ToTable: to.ID, FromTable: from.ID, VisitID: visit}); err != nil {
			return err
		}
		if err := q.MoveRequests(ctx, servicedb.MoveRequestsParams{ToTable: to.ID, FromTable: from.ID}); err != nil {
			return err
		}
		err = q.MoveGuestPhones(ctx, servicedb.MoveGuestPhonesParams{
			ToTable: to.ID, StickerCode: to.StickerCode, FromTable: from.ID, VisitID: visit,
		})
		if err != nil {
			return err
		}
		// The requests moved reach the new table's waiter.
		if _, err := q.RouteRequests(ctx, from.BranchID); err != nil {
			return err
		}
		helping, err := s.keepServing(ctx, q, a, to.ID, to.BranchID)
		if err != nil {
			return err
		}

		details := audit.Details{"from": from.Number, "to": to.Number}
		if visit != nil {
			details["visit_id"] = *visit
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action: actionGuestsMoved, ThingType: thingTable, ThingID: from.ID, BranchID: from.BranchID, Details: details,
		})
		if err != nil {
			return err
		}
		var made []events.Event
		for _, table := range []uuid.UUID{from.ID, to.ID} {
			at := visit
			if table == from.ID {
				at = nil
			}
			_, audience, err := s.audience(ctx, q, table, at, uuid.Nil)
			if err != nil {
				return err
			}
			made = append(made, events.Event{Kind: eventVisitMoved, BranchID: from.BranchID, TableID: table, VisitID: deref(visit), To: audience})
		}
		if err := s.record(ctx, tx, made...); err != nil {
			return err
		}
		if helping {
			return s.recordTablesChanged(ctx, tx, from.BranchID, []uuid.UUID{a.StaffID})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// keepServing makes the table the waiter's to help at, for the open shift,
// when it is not their own. It reports whether that changed their tables.
// A manager, or a branch with no open shift, has nothing to change.
func (s *Service) keepServing(ctx context.Context, q *servicedb.Queries, a actor.Actor, table, branch uuid.UUID) (bool, error) {
	if a.Role != actor.RoleWaiter {
		return false, nil
	}
	switch waiter, err := q.TableWaiter(ctx, table); {
	case err == nil && waiter.ID == a.StaffID:
		return false, nil
	case err != nil && !db.IsNoRows(err):
		return false, err
	}
	shift, err := q.OpenShift(ctx, branch)
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	added, err := q.AddHelper(ctx, servicedb.AddHelperParams{ShiftID: shift, BranchID: branch, TableID: table, StaffID: a.StaffID})
	return added > 0, err
}
