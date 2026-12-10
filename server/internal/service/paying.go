package service

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/service/servicedb"
)

// The part of live service that package payments uses, through its
// interface: who is told about a visit, and closing a visit that is paid.
// Payments decides what is owed; service owns the visit and its requests.

// Audience is who is told of a change of a visit: the table's waiter and
// helpers, or every waiter, and the visit's phones.
func (s *Service) Audience(ctx context.Context, tx db.Tx, table, visit uuid.UUID) (events.Audience, error) {
	_, to, err := s.audience(ctx, servicedb.New(tx), table, &visit, uuid.Nil)
	return to, err
}

// Settle closes a visit that owes nothing, paid by the payment of by: it is
// settled, and its call and "bill please" end. The caller holds the table's
// lock, and records the events returned last, after its own.
func (s *Service) Settle(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error) {
	q := servicedb.New(tx)
	now := s.now()
	v, err := q.SettleVisit(ctx, servicedb.SettleVisitParams{Now: now, ID: visit})
	if db.IsNoRows(err) {
		return nil, fmt.Errorf("service: settle visit %s: it is not open", visit)
	}
	if err != nil {
		return nil, err
	}
	ended, err := q.EndVisitRequests(ctx, servicedb.EndVisitRequestsParams{Now: now, EndedBy: by, VisitID: visit})
	if err != nil {
		return nil, err
	}
	_, to, err := s.audience(ctx, q, v.TableID, &v.ID, uuid.Nil)
	if err != nil {
		return nil, err
	}
	list := []events.Event{{Kind: eventVisitSettled, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}}
	for _, id := range ended {
		list = append(list, events.Event{Kind: eventRequestEnded, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, RequestID: id, To: to})
	}
	return list, nil
}
