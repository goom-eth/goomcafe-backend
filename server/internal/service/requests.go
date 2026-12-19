package service

import (
	"context"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/service/servicedb"
)

// --- A guest calls, or asks for the bill -------------------------------------

type callBody struct {
	Kind string `json:"kind"`
}

// call is "call the waiter" or "bill please". The first tap makes a request
// for the table's waiter; while it is open, the next tap of the same button
// is a tap on it, after the button's rest.
func (s *Service) call(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	g := actor.MustGuest(ctx)
	var body callBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	if body.Kind != kindCall && body.Kind != kindBill {
		var v valid.Fields
		v.Add("kind", "invalid", `Must be "call" or "bill".`)
		return v.Err()
	}

	var out GuestRequest
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		if _, err := q.LockTable(ctx, g.TableID); err != nil {
			return err
		}
		// A call needs no visit; "bill please" needs an open one.
		visit, err := phoneVisit(ctx, q, g, s.now())
		if err != nil {
			return err
		}
		if body.Kind == kindBill && visit == nil {
			return apierr.Conflict(CodeVisitNotOpen, "The table has no open visit: nothing is on the bill yet.")
		}

		now := s.now()
		req, err := q.OpenRequest(ctx, servicedb.OpenRequestParams{TableID: g.TableID, Kind: body.Kind})
		var list []events.Event
		switch {
		case err == nil:
			if err := resting(req, now); err != nil {
				return err
			}
			if err := s.limit(g.PhoneID, g.TableID); err != nil {
				return err
			}
			if req, err = q.Tap(ctx, servicedb.TapParams{Now: now, ID: req.ID}); err != nil {
				return err
			}
			e, err := s.tapEvent(ctx, q, req)
			if err != nil {
				return err
			}
			list = append(list, e)
		case db.IsNoRows(err):
			if err := s.limit(g.PhoneID, g.TableID); err != nil {
				return err
			}
			var visitID *uuid.UUID
			if visit != nil {
				visitID = &visit.ID
			}
			waiter, _, err := s.audience(ctx, q, g.TableID, visitID, uuid.Nil)
			if err != nil {
				return err
			}
			req, err = q.AddRequest(ctx, servicedb.AddRequestParams{
				BranchID: g.BranchID, TableID: g.TableID, VisitID: visitID, Kind: body.Kind, WaiterID: waiter, Now: now,
			})
			if err != nil {
				return err
			}
			e, err := s.requestEvent(ctx, q, eventRequestOpened, req)
			if err != nil {
				return err
			}
			list = append(list, e)
		default:
			return err
		}

		if body.Kind == kindBill {
			e, err := s.askForBill(ctx, q, *visit, now)
			if err != nil {
				return err
			}
			if e != nil {
				list = append(list, *e)
			}
		}
		out = guestRequest(req)
		return s.record(ctx, tx, list...)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func isOpen(visitState string) bool { return visitState == visitOpen || visitState == visitBill }

func visitNotOpen() error {
	return apierr.Conflict(CodeVisitNotOpen, "This visit is over. Open the table's sticker again.")
}

// resting refuses a tap while the button rests, with the seconds left.
func resting(req servicedb.Request, now time.Time) error {
	until := req.LastTapAt.Add(restOf(req.Kind))
	if !now.Before(until) {
		return nil
	}
	seconds := int(math.Ceil(until.Sub(now).Seconds()))
	return apierr.Conflict(CodeRequestResting, "The button rests after a tap.").
		WithDetails(map[string]any{"seconds_left": seconds}).
		WithHeader("Retry-After", strconv.Itoa(seconds))
}

// tapEvent is the event of a tap: the second reminds the table's waiter;
// the third, and every one after it, reaches every waiter of the branch.
func (s *Service) tapEvent(ctx context.Context, q *servicedb.Queries, req servicedb.Request) (events.Event, error) {
	if req.State != stateAlert {
		return s.requestEvent(ctx, q, eventRequestTapped, req)
	}
	e, err := s.requestEvent(ctx, q, eventRequestAlert, req)
	e.To.AllWaiters = true
	return e, err
}

// requestEvent is an event of a request, for those who see it: the
// table's waiter and helpers, or every waiter; and the phones of its visit.
// Before the table has a visit, its requests are shared by every phone at
// the table in none.
func (s *Service) requestEvent(ctx context.Context, q *servicedb.Queries, kind string, req servicedb.Request) (events.Event, error) {
	_, to, err := s.audience(ctx, q, req.TableID, req.VisitID, uuid.Nil)
	if err != nil {
		return events.Event{}, err
	}
	// Before the table has a visit, audience gives every phone there: they
	// share its calls, "bill please" and the requests of its orders (C5).
	if req.VisitID == nil && req.OrderID != nil {
		o, err := q.GetOrder(ctx, *req.OrderID)
		if err != nil {
			return events.Event{}, err
		}
		if o.GuestDeviceID != nil && !slices.Contains(to.Guests, *o.GuestDeviceID) {
			to.Guests = append(to.Guests, *o.GuestDeviceID)
		}
	}
	return events.Event{
		Kind: kind, BranchID: req.BranchID, TableID: req.TableID, VisitID: deref(req.VisitID),
		OrderID: deref(req.OrderID), RequestID: req.ID, To: to, WaiterKind: waiterKind(kind, req.Kind),
	}, nil
}

// waiterKind is what the waiter app is told of a request's event. An
// order's request says nothing more than its order.sent; a tap again is a
// call again.
func waiterKind(event, request string) events.WaiterKind {
	switch {
	case event == eventRequestAlert:
		return events.ThirdCall
	case event == eventRequestTapped:
		return events.Called
	case event == eventRequestOpened && request == kindCall:
		return events.Called
	case event == eventRequestOpened && request == kindBill:
		return events.BillPlease
	}
	return events.Changed
}

// remind is a tap again on an order that waits: the second reminds the
// table's waiter, the third reaches every waiter. A phone reminds an order
// it sees (point 15).
func (s *Service) remind(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	g := actor.MustGuest(ctx)
	orderID, err := access.PathID(r, "order_id")
	if err != nil {
		return err
	}
	var out GuestRequest
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		if _, err := q.LockTable(ctx, g.TableID); err != nil {
			return err
		}
		phone, err := q.GetPhone(ctx, g.PhoneID)
		if err != nil {
			return err
		}
		order, err := q.GetOrder(ctx, orderID)
		if db.IsNoRows(err) {
			return noSuchOrder()
		}
		if err != nil {
			return err
		}
		sees := order.TableID == g.TableID && (order.VisitID != nil && phone.VisitID != nil && *order.VisitID == *phone.VisitID ||
			order.VisitID == nil && order.GuestDeviceID != nil && *order.GuestDeviceID == g.PhoneID)
		if !sees {
			return noSuchOrder()
		}
		req, err := q.LockOrderRequest(ctx, order.ID)
		if err != nil {
			return err
		}
		if order.State != stateWaiting || req.State == stateEnded {
			return apierr.Conflict(CodeOrderAlreadyHandled, "The order was confirmed or refused meanwhile.")
		}
		now := s.now()
		if err := resting(req, now); err != nil {
			return err
		}
		if err := s.limit(g.PhoneID, g.TableID); err != nil {
			return err
		}
		if req, err = q.Tap(ctx, servicedb.TapParams{Now: now, ID: req.ID}); err != nil {
			return err
		}
		e, err := s.tapEvent(ctx, q, req)
		if err != nil {
			return err
		}
		out = guestRequest(req)
		return s.record(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// askForBill moves the visit to the bill stage. It returns the event, or
// nil when the visit was already there.
func (s *Service) askForBill(ctx context.Context, q *servicedb.Queries, v servicedb.TableVisit, now time.Time) (*events.Event, error) {
	if v.State == visitBill {
		return nil, nil
	}
	if _, err := q.AskForBill(ctx, servicedb.AskForBillParams{Now: now, ID: v.ID}); err != nil {
		return nil, err
	}
	_, to, err := s.audience(ctx, q, v.TableID, &v.ID, uuid.Nil)
	if err != nil {
		return nil, err
	}
	return &events.Event{Kind: eventVisitBill, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}, nil
}

// bill is "bill please" said aloud: the visit moves to the bill stage.
func (s *Service) bill(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return err
	}
	var out TableService
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		v, err := q.OpenVisit(ctx, table.ID)
		if db.IsNoRows(err) {
			return apierr.Conflict(CodeVisitNotOpen, "The table has no open visit.")
		}
		if err != nil {
			return err
		}
		e, err := s.askForBill(ctx, q, v, s.now())
		if err != nil {
			return err
		}
		t, err := q.GetTable(ctx, table.ID)
		if err != nil {
			return err
		}
		if out, err = readTable(ctx, q, t); err != nil {
			return err
		}
		if e == nil {
			return nil
		}
		return s.record(ctx, tx, *e)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// --- Ending a request ----------------------------------------------------------

// lockRequest locks the request of the path, if the caller works in its
// branch.
func lockRequest(ctx context.Context, q *servicedb.Queries, r *http.Request) (servicedb.Request, error) {
	id, err := access.PathID(r, "request_id")
	if err != nil {
		return servicedb.Request{}, err
	}
	req, err := q.LockRequest(ctx, id)
	if db.IsNoRows(err) {
		return req, noSuchRequest()
	}
	if err != nil {
		return req, err
	}
	if err := access.RequireBranch(ctx, req.BranchID); err != nil {
		return req, noSuchRequest()
	}
	return req, nil
}

func noSuchRequest() error { return apierr.NotFound("There is no such request in your branch.") }

// handled is "I handled it": a waiter went to the table. An order's request
// ends with its order, not here.
func (s *Service) handled(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	var out Request
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		req, err := lockRequest(ctx, q, r)
		if err != nil {
			return err
		}
		if req.Kind == kindOrder {
			return apierr.Conflict(apierr.CodeConflict, "An order's request ends when the order is confirmed or refused.")
		}
		if req.State == stateEnded {
			out = request(req)
			return nil
		}
		if req, err = q.EndRequest(ctx, servicedb.EndRequestParams{Now: s.now(), EndReason: endHandled, EndedBy: &a.StaffID, ID: req.ID}); err != nil {
			return err
		}
		out = request(req)
		e, err := s.requestEvent(ctx, q, eventRequestEnded, req)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// endCalls ends the table's open calls, handled by by, and returns their
// events for the caller to record last. The table's lock is held.
func (s *Service) endCalls(ctx context.Context, q *servicedb.Queries, table, by uuid.UUID) ([]events.Event, error) {
	ended, err := q.EndCalls(ctx, servicedb.EndCallsParams{Now: s.now(), EndedBy: by, TableID: table})
	if err != nil {
		return nil, err
	}
	list := make([]events.Event, len(ended))
	for i, req := range ended {
		if list[i], err = s.requestEvent(ctx, q, eventRequestEnded, req); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// answered ends the table's open calls when a waiter does something at it:
// confirms or adds an order, or takes a payment (19 December 2026). What a
// manager does from the staff pages answers nobody at the table.
func (s *Service) answered(ctx context.Context, q *servicedb.Queries, table uuid.UUID) ([]events.Event, error) {
	a, ok := actor.From(ctx)
	if !ok || a.Role != actor.RoleWaiter {
		return nil, nil
	}
	return s.endCalls(ctx, q, table, a.StaffID)
}

// clear is a manager clearing a request from the branch's page. An order's
// request stays open while its order waits: only its alert ends.
func (s *Service) clear(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	var out Request
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		req, err := lockRequest(ctx, q, r)
		if err != nil {
			return err
		}
		out = request(req)
		before := req.State
		switch {
		case req.State == stateEnded:
			return nil
		case req.Kind == kindOrder && req.State != stateAlert:
			return nil
		case req.Kind == kindOrder:
			req, err = q.EndAlert(ctx, req.ID)
		default:
			req, err = q.EndRequest(ctx, servicedb.EndRequestParams{Now: s.now(), EndReason: endCleared, EndedBy: &a.StaffID, ID: req.ID})
		}
		if err != nil {
			return err
		}
		out = request(req)
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action: actionRequestCleared, ThingType: thingRequest, ThingID: req.ID, BranchID: req.BranchID,
			Details: audit.Details{}.Change("state", before, req.State),
		})
		if err != nil {
			return err
		}
		e, err := s.requestEvent(ctx, q, eventRequestEnded, req)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// EndQuiet ends what nobody tapped again for the button's rest and three
// minutes more (five minutes, seven for "bill please") (point 14): a call or "bill please" counts as
// handled; an order's request stays while its order waits, and only its
// alert ends. A job runs it; each ending is a request.ended event.
func (s *Service) EndQuiet(ctx context.Context) error {
	return s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		now := s.now()
		before := now.Add(-(rest + calmer))
		ended, err := q.EndQuietRequests(ctx, servicedb.EndQuietRequestsParams{
			Now: now, Before: before, BillBefore: now.Add(-(billRest + calmer)),
		})
		if err != nil {
			return err
		}
		calmed, err := q.EndQuietAlerts(ctx, before)
		if err != nil {
			return err
		}
		list := make([]events.Event, 0, len(ended)+len(calmed))
		for _, req := range append(ended, calmed...) {
			e, err := s.requestEvent(ctx, q, eventRequestEnded, req)
			if err != nil {
				return err
			}
			list = append(list, e)
		}
		return s.record(ctx, tx, list...)
	})
}

// --- Helping at a table --------------------------------------------------------

// help adds a table the caller helps at, for the open shift.
func (s *Service) help(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	if a.Role != actor.RoleWaiter {
		return apierr.Forbidden("Only a waiter helps at a table.")
	}
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return err
	}
	out, err := s.addHelper(ctx, a, tableID)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// addHelper adds a table the waiter helps at, for the open shift, and
// returns it.
func (s *Service) addHelper(ctx context.Context, a actor.Actor, tableID uuid.UUID) (ServiceTable, error) {
	var out ServiceTable
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		shift, err := q.OpenShift(ctx, table.BranchID)
		if db.IsNoRows(err) {
			return apierr.Conflict(CodeNoOpenShift, "The branch has no open shift.")
		}
		if err != nil {
			return err
		}
		added, err := q.AddHelper(ctx, servicedb.AddHelperParams{ShiftID: shift, BranchID: table.BranchID, TableID: table.ID, StaffID: a.StaffID})
		if err != nil {
			return err
		}
		tables, err := serviceTables(ctx, q, table.BranchID)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(tables, func(t ServiceTable) bool { return t.TableID == table.ID })
		if i < 0 {
			return noSuchTable() // switched off
		}
		out = tables[i]
		if added == 0 {
			return nil
		}
		return s.recordTablesChanged(ctx, tx, table.BranchID, []uuid.UUID{a.StaffID})
	})
	return out, err
}

// stopHelping takes the table off the caller's screen.
func (s *Service) stopHelping(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return err
	}
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		n, err := q.RemoveHelper(ctx, servicedb.RemoveHelperParams{TableID: table.ID, StaffID: a.StaffID})
		if err != nil || n == 0 {
			return err
		}
		return s.recordTablesChanged(ctx, tx, table.BranchID, []uuid.UUID{a.StaffID})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// recordTablesChanged records tables.changed: for the waiters given, or for
// every waiter when there are none.
func (s *Service) recordTablesChanged(ctx context.Context, tx db.Tx, branch uuid.UUID, waiters []uuid.UUID) error {
	to := events.Audience{Waiters: waiters, AllWaiters: len(waiters) == 0}
	return s.record(ctx, tx, events.Event{Kind: eventTablesChanged, BranchID: branch, To: to})
}

// TablesChanged follows a change of who serves which tables, in the
// transaction of that change: a shift opened, closed or given other
// assignments; a table or a waiter taken off. Package shifts calls it last.
// The branch's open requests go to their tables' waiters now (when a manager
// moves a table, its requests go with it), and every waiter of the branch is
// told.
func (s *Service) TablesChanged(ctx context.Context, tx db.Tx, branch uuid.UUID) error {
	if _, err := servicedb.New(tx).RouteRequests(ctx, branch); err != nil {
		return err
	}
	return s.recordTablesChanged(ctx, tx, branch, nil)
}

// --- The tables, listed ----------------------------------------------------------

// ServiceTable is a table in a list, with what a screen shows at a glance.
type ServiceTable struct {
	TableID       uuid.UUID   `json:"table_id"`
	Number        int32       `json:"number"`
	AreaID        uuid.UUID   `json:"area_id"`
	WaiterID      *uuid.UUID  `json:"waiter_id"`
	HelperIDs     []uuid.UUID `json:"helper_ids"`
	VisitID       *uuid.UUID  `json:"visit_id"`
	VisitState    *string     `json:"visit_state"`
	WaitingOrders int32       `json:"waiting_orders"`
	OpenRequests  int32       `json:"open_requests"`
	Alert         bool        `json:"alert"`
}

// MyTables is the waiter app's main screen.
type MyTables struct {
	ShiftID *uuid.UUID     `json:"shift_id"`
	Tables  []ServiceTable `json:"tables"`
}

// ServiceWaiter is a waiter on the manager's live page.
type ServiceWaiter struct {
	StaffID      uuid.UUID `json:"staff_id"`
	Name         string    `json:"name"`
	Tables       int       `json:"tables"`
	Helping      int       `json:"helping"`
	OpenRequests int       `json:"open_requests"`
}

// BranchService is the manager's live page.
type BranchService struct {
	ShiftID  *uuid.UUID      `json:"shift_id"`
	Tables   []ServiceTable  `json:"tables"`
	Waiters  []ServiceWaiter `json:"waiters"`
	Requests []Request       `json:"requests"`
}

// serviceTables is every table of the branch that is switched on.
func serviceTables(ctx context.Context, q *servicedb.Queries, branch uuid.UUID) ([]ServiceTable, error) {
	rows, err := q.BranchTables(ctx, branch)
	if err != nil {
		return nil, err
	}
	helpers, err := q.BranchHelpers(ctx, branch)
	if err != nil {
		return nil, err
	}
	byTable := map[uuid.UUID][]uuid.UUID{}
	for _, h := range helpers {
		byTable[h.TableID] = append(byTable[h.TableID], h.StaffID)
	}
	out := make([]ServiceTable, len(rows))
	for i, t := range rows {
		out[i] = ServiceTable{
			TableID: t.ID, Number: t.Number, AreaID: t.AreaID, WaiterID: t.WaiterID, HelperIDs: byTable[t.ID],
			VisitID: t.VisitID, VisitState: t.VisitState, WaitingOrders: t.WaitingOrders,
			OpenRequests: t.OpenRequests, Alert: t.Alert,
		}
		if out[i].HelperIDs == nil {
			out[i].HelperIDs = []uuid.UUID{}
		}
	}
	return out, nil
}

// myTables is the caller's tables in the open shift: a waiter's own, those
// they help at and those with no waiter; a manager's, those with no waiter.
// The owner serves no table.
func (s *Service) myTables(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	out := MyTables{Tables: []ServiceTable{}}
	if a.IsOwner() {
		return httpx.JSON(w, http.StatusOK, out)
	}
	err := s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		shift, err := q.OpenShift(ctx, a.BranchID)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		out.ShiftID = &shift
		tables, err := serviceTables(ctx, q, a.BranchID)
		if err != nil {
			return err
		}
		for _, t := range tables {
			mine := t.WaiterID == nil ||
				a.Role == actor.RoleWaiter && (*t.WaiterID == a.StaffID || slices.Contains(t.HelperIDs, a.StaffID))
			if mine {
				out.Tables = append(out.Tables, t)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// branchService is the manager's live page: every table, every waiter, and
// every open request of the branch.
func (s *Service) branchService(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	var out BranchService
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		exists, err := q.BranchExists(ctx, branch)
		if err != nil {
			return err
		}
		if !exists {
			return apierr.NotFound("There is no such branch.")
		}
		switch shift, err := q.OpenShift(ctx, branch); {
		case err == nil:
			out.ShiftID = &shift
		case !db.IsNoRows(err):
			return err
		}
		if out.Tables, err = serviceTables(ctx, q, branch); err != nil {
			return err
		}
		requests, err := q.BranchRequests(ctx, branch)
		if err != nil {
			return err
		}
		out.Requests = make([]Request, len(requests))
		for i, req := range requests {
			out.Requests[i] = request(req)
		}
		waiters, err := q.BranchWaiters(ctx, branch)
		if err != nil {
			return err
		}
		out.Waiters = make([]ServiceWaiter, len(waiters))
		for i, wt := range waiters {
			sw := ServiceWaiter{StaffID: wt.ID, Name: wt.Name}
			for _, t := range out.Tables {
				if t.WaiterID != nil && *t.WaiterID == wt.ID {
					sw.Tables++
				}
				if slices.Contains(t.HelperIDs, wt.ID) {
					sw.Helping++
				}
			}
			for _, req := range requests {
				if req.WaiterID != nil && *req.WaiterID == wt.ID {
					sw.OpenRequests++
				}
			}
			out.Waiters[i] = sw
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
