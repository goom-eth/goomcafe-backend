package service

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/service/servicedb"
)

// The part of live service that package payments uses, through its
// interface: who is told about a visit, and closing and reopening a visit.
// Payments decides what is owed; service owns the visit and its requests.

// Audience is who is told of a change of a visit: the table's waiter and
// helpers, or every waiter, and the visit's phones.
func (s *Service) Audience(ctx context.Context, tx db.Tx, table, visit uuid.UUID) (events.Audience, error) {
	_, to, err := s.audience(ctx, servicedb.New(tx), table, &visit, uuid.Nil)
	return to, err
}

// Answered ends the open calls of a table where a waiter took a payment, and
// returns their events, for the caller to record last. The caller holds the
// table's lock.
func (s *Service) Answered(ctx context.Context, tx db.Tx, table uuid.UUID) ([]events.Event, error) {
	return s.answered(ctx, servicedb.New(tx), table)
}

// Settle closes a visit that owes nothing, paid by the payment of by: it is
// settled, and its call and "bill please" end. The caller holds the table's
// lock, and records the events returned last, after its own.
func (s *Service) Settle(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error) {
	q := servicedb.New(tx)
	now := s.now()
	v, err := q.SettleVisit(ctx, servicedb.SettleVisitParams{Now: now, By: by, ID: visit})
	if db.IsNoRows(err) {
		return nil, fmt.Errorf("service: settle visit %s: it is not open", visit)
	}
	if err != nil {
		return nil, err
	}
	return s.closed(ctx, q, v, eventVisitSettled, endSettled, by, now)
}

// CloseUnpaid closes a visit whose guests left without paying, by a
// manager: its call and "bill please" end, cleared by them. The caller
// holds the table's lock, and records the events returned last.
func (s *Service) CloseUnpaid(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error) {
	q := servicedb.New(tx)
	now := s.now()
	v, err := q.CloseVisitUnpaid(ctx, servicedb.CloseVisitUnpaidParams{Now: now, By: by, ID: visit})
	if db.IsNoRows(err) {
		return nil, fmt.Errorf("service: close visit %s unpaid: it is not open", visit)
	}
	if err != nil {
		return nil, err
	}
	return s.closed(ctx, q, v, eventVisitUnpaid, endCleared, by, now)
}

// closed ends the call and "bill please" of a visit that just closed, and
// returns the events: the visit's, then each request's.
func (s *Service) closed(ctx context.Context, q *servicedb.Queries, v servicedb.TableVisit, kind, reason string, by uuid.UUID, now time.Time) ([]events.Event, error) {
	ended, err := q.EndVisitRequests(ctx, servicedb.EndVisitRequestsParams{Now: now, Reason: reason, EndedBy: by, VisitID: v.ID})
	if err != nil {
		return nil, err
	}
	_, to, err := s.audience(ctx, q, v.TableID, &v.ID, uuid.Nil)
	if err != nil {
		return nil, err
	}
	list := []events.Event{{Kind: kind, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}}
	for _, id := range ended {
		list = append(list, events.Event{Kind: eventRequestEnded, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, RequestID: id, To: to})
	}
	return list, nil
}

// Reopen opens a settled visit again, at the bill stage, when a payment
// moved off it leaves it owing. The caller holds the table's lock, has
// made sure the table opened no other visit since, and records the events
// returned last.
func (s *Service) Reopen(ctx context.Context, tx db.Tx, visit uuid.UUID) ([]events.Event, error) {
	q := servicedb.New(tx)
	v, err := q.ReopenVisit(ctx, servicedb.ReopenVisitParams{Now: s.now(), ID: visit})
	if db.IsNoRows(err) {
		return nil, fmt.Errorf("service: reopen visit %s: it is not settled", visit)
	}
	if err != nil {
		return nil, err
	}
	_, to, err := s.audience(ctx, q, v.TableID, &v.ID, uuid.Nil)
	if err != nil {
		return nil, err
	}
	return []events.Event{{Kind: eventVisitReopened, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}}, nil
}
