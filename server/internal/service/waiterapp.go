package service

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/service/servicedb"
)

// The waiter app's own paths, in its words (its contract draft; GOO-165):
//
//	POST   /api/v1/my-tables/{table_id}           staff  help at a table, for the rest of the shift
//	DELETE /api/v1/my-tables/{table_id}           staff  stop helping there
//	POST   /api/v1/alerts/{table_id}/handled      staff  "I handled it": the table's call ends for everyone, the first or the third

// The waiter app's codes, in its contract.
const (
	CodeNoTable       apierr.Code = "no_table"
	CodeAssignedTable apierr.Code = "assigned_table"
)

func noTable() error {
	return apierr.New(http.StatusNotFound, CodeNoTable, "There is no such table in your branch.")
}

// appTable answers the app's no_table for a table that is not found.
func appTable(err error) error {
	var e *apierr.Error
	if errors.As(err, &e) && e.Code == apierr.CodeNotFound {
		return noTable()
	}
	return err
}

func (s *Service) addMyTable(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	if a.Role != actor.RoleWaiter {
		return apierr.Forbidden("Only a waiter helps at a table.")
	}
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return noTable()
	}
	if _, err := s.addHelper(ctx, a, tableID); err != nil {
		return appTable(err)
	}
	return httpx.NoContent(w)
}

// removeMyTable stops helping at a table. A table the waiter serves in the
// shift is theirs until a manager moves it: assigned_table.
func (s *Service) removeMyTable(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return noTable()
	}
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		switch waiter, err := q.TableWaiter(ctx, table.ID); {
		case err == nil && waiter.ID == a.StaffID:
			return apierr.Conflict(CodeAssignedTable, "This table is yours in the shift: a manager moves it.")
		case err != nil && !db.IsNoRows(err):
			return err
		}
		n, err := q.RemoveHelper(ctx, servicedb.RemoveHelperParams{TableID: table.ID, StaffID: a.StaffID})
		if err != nil || n == 0 {
			return err
		}
		return s.recordTablesChanged(ctx, tx, table.BranchID, []uuid.UUID{a.StaffID})
	})
	if err != nil {
		return appTable(err)
	}
	return httpx.NoContent(w)
}

// alertHandled is "I handled it": the table's call ends for everyone, by the
// caller, whether it is the first or the third; so does everything else of
// the table in alert. An order's request stays open while its order waits:
// only its alert ends.
func (s *Service) alertHandled(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return noTable()
	}
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		alerts, err := q.TableAlerts(ctx, table.ID)
		if err != nil {
			return err
		}
		var list []events.Event
		for _, req := range alerts {
			if req.Kind == kindOrder {
				req, err = q.EndAlert(ctx, req.ID)
			} else {
				req, err = q.EndRequest(ctx, servicedb.EndRequestParams{Now: s.now(), EndReason: endHandled, EndedBy: &a.StaffID, ID: req.ID})
			}
			if err != nil {
				return err
			}
			e, err := s.requestEvent(ctx, q, eventRequestEnded, req)
			if err != nil {
				return err
			}
			list = append(list, e)
		}
		calls, err := s.endCalls(ctx, q, table.ID, a.StaffID)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, append(list, calls...)...)
	})
	if err != nil {
		return appTable(err)
	}
	return httpx.NoContent(w)
}
