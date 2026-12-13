package service

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/idem"
	"goomcafe.et/server/internal/service/servicedb"
	"goomcafe.et/server/internal/waiterapp"
)

// The waiter app's orders and menu, in its words (its contract draft;
// GOO-166):
//
//	POST /api/v1/tables/{table_id}/orders/{order_id}/confirm         staff  confirm a waiting order; the lines named are sold out
//	PUT  /api/v1/tables/{table_id}/orders/{order_id}/lines/{line_id} staff  how many of a line the guest gets; 0 takes it off
//	POST /api/v1/tables/{table_id}/by-mouth                          staff  what the guest said aloud, confirmed at once
//	PUT  /api/v1/menu/items/{item_id}/sold-out                       staff  mark an item sold out, or back
//
// Confirming and by mouth take the app's Idempotency-Key: a retry is
// answered as the first time was, and does nothing twice.

// The waiter app's codes for orders, in its contract.
const (
	CodeNoOrder          apierr.Code = "no_order"
	CodeAlreadyConfirmed apierr.Code = "already_confirmed"
	CodeAlreadyPaid      apierr.Code = "already_paid"
	CodeNoItem           apierr.Code = "no_item"
	CodeSoldOut          apierr.Code = "sold_out"
)

// CodeVisitAlreadySettled is paying's code, for a manager's cancel of an
// item of a visit that is paid or closed unpaid: its bill no longer changes.
const CodeVisitAlreadySettled apierr.Code = "visit_already_settled"

// maxAppQuantity is the most of a line the waiter app takes.
const maxAppQuantity = 99

// notAvailable is why a confirmed line the waiter app took off is cancelled:
// the waiter app calls such a line sold out, and one a manager cancelled
// cancelled (package waiterapp).
const notAvailable = waiterapp.NotAvailable

func noOrder() error {
	return apierr.New(http.StatusNotFound, CodeNoOrder, "There is no such order at this table.")
}

func noItem() error {
	return apierr.New(http.StatusNotFound, CodeNoItem, "There is no such item on your branch's menu.")
}

// Bills is what live service asks paying of an open visit's bill: what it
// still owes, or its group's when it pays together; and, once live service
// changed it, the events that follow (bill.changed, and the settling of a
// bill paid in part that now owes nothing). Paying is made after live
// service, so app gives it with UseBills.
type Bills interface {
	Left(ctx context.Context, tx db.Tx, visit uuid.UUID) (int64, error)
	Changed(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error)
}

// UseBills gives live service what paying says a visit owes.
func (s *Service) UseBills(b Bills) { s.bills = b }

// appTableOrder reads the path's table and order IDs, in the app's codes.
func appTableOrder(r *http.Request) (table, order uuid.UUID, err error) {
	if table, err = access.PathID(r, "table_id"); err != nil {
		return table, order, noTable()
	}
	if order, err = access.PathID(r, "order_id"); err != nil {
		return table, order, noOrder()
	}
	return table, order, nil
}

// orderAt is an order of the table, locked. The table's lock is held.
func orderAt(ctx context.Context, q *servicedb.Queries, table servicedb.LockTableRow, id uuid.UUID) (servicedb.Order, error) {
	found, err := q.GetOrder(ctx, id)
	if db.IsNoRows(err) || err == nil && found.TableID != table.ID {
		return found, noOrder()
	}
	if err != nil {
		return found, err
	}
	return q.LockOrder(ctx, id)
}

// --- Confirming -----------------------------------------------------------------

type appConfirmBody struct {
	SoldOut []string `json:"sold_out"`
}

// appConfirm confirms a waiting order, refusing the lines named as sold out
// (they are marked sold out on the menu, point 13). The body may be left
// out. An order handled already is already_confirmed, unless the caller
// handled it with the same Idempotency-Key: then it answers as it did.
func (s *Service) appConfirm(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	key, err := idem.Key(r)
	if err != nil {
		return err
	}
	tableID, orderID, err := appTableOrder(r)
	if err != nil {
		return err
	}
	var body appConfirmBody
	if r.ContentLength != 0 {
		if err := httpx.DecodeApp(w, r, &body); err != nil {
			return err
		}
	}
	refused := make(map[uuid.UUID]string, len(body.SoldOut))
	for _, raw := range body.SoldOut {
		id, err := uuid.Parse(raw)
		if err != nil {
			return apierr.BadRequest("A line named sold out is not a line of this order.")
		}
		refused[id] = reasonSoldOut
	}

	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		order, err := orderAt(ctx, q, table, orderID)
		if err != nil {
			return err
		}
		if order.State != stateWaiting {
			if key != "" && order.HandledRequest != nil && *order.HandledRequest == idem.ID(a.StaffID, key) {
				return nil
			}
			return apierr.Conflict(CodeAlreadyConfirmed, "Somebody confirmed this order first.")
		}
		if err := checkRefusals(ctx, q, []servicedb.Order{order}, refused); err != nil {
			return apierr.BadRequest("A line named sold out is not a line of this order.")
		}
		c := &confirming{s: s, q: q, tx: tx, table: table, by: a.StaffID, now: s.now()}
		if err := c.confirm(ctx, order, refused); err != nil {
			return err
		}
		if key != "" {
			err := q.KeepHandledRequest(ctx, servicedb.KeepHandledRequestParams{Request: idem.ID(a.StaffID, key), ID: order.ID})
			if err != nil {
				return err
			}
		}
		return c.finish(ctx)
	})
	if err != nil {
		return appTable(err)
	}
	return httpx.NoContent(w)
}

// --- Changing a line ------------------------------------------------------------

type appLineBody struct {
	Qty *int64 `json:"qty"`
}

// changeLine is how many of a line the guest gets, as the waiter helps them
// at the table (decided by Bisrat Beriso, 10 Dec 2026).
//
//   - A line that waits takes any number from 1 to 99. 0 takes it off: it is
//     refused, as "removed", and the waiter app no longer shows it. An order
//     with no line left is refused, as when every line is refused.
//   - A confirmed line only goes down, and the bill follows: more of it is
//     already_confirmed, since that is a new order. 0 cancels it as "not
//     available". A change that would take the bill below what is paid is
//     already_paid; one that brings a bill paid in part to 0 settles it, as
//     a discount does.
//
// A line refused or cancelled, or of an order the table's screen no longer
// shows, is no_order.
func (s *Service) changeLine(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	tableID, orderID, err := appTableOrder(r)
	if err != nil {
		return err
	}
	lineID, err := access.PathID(r, "line_id")
	if err != nil {
		return noOrder()
	}
	var body appLineBody
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	if body.Qty == nil || *body.Qty < 0 || *body.Qty > maxAppQuantity {
		return apierr.BadRequest("qty must be a number from 0 to 99.")
	}
	qty := int32(*body.Qty)

	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		order, err := orderAt(ctx, q, table, orderID)
		if err != nil {
			return err
		}
		line, err := q.LockLine(ctx, lineID)
		if db.IsNoRows(err) || err == nil && line.OrderID != order.ID {
			return noOrder()
		}
		if err != nil {
			return err
		}
		var details audit.Details
		var billed []events.Event // what paying says follows
		switch {
		case order.State == stateWaiting && line.State == stateWaiting:
			details, err = changeWaiting(ctx, q, line, qty)
		case order.State == stateConfirmed && line.State == stateConfirmed:
			details, err = s.lessOfConfirmed(ctx, tx, q, table, order, line, qty, a.StaffID)
			if err == nil && details != nil {
				billed, err = s.bills.Changed(ctx, tx, *order.VisitID, a.StaffID)
			}
		default:
			return noOrder()
		}
		if err != nil || details == nil {
			return err
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action: actionLineChanged, ThingType: thingOrderItem, ThingID: line.ID, BranchID: table.BranchID, Details: details,
		})
		if err != nil {
			return err
		}

		// An order that waits with no line left is refused.
		if order.State == stateWaiting && qty == 0 {
			items, err := q.OrderItems(ctx, []uuid.UUID{order.ID})
			if err != nil {
				return err
			}
			if !anyWaiting(items) {
				c := &confirming{s: s, q: q, tx: tx, table: table, by: a.StaffID, now: s.now()}
				if err := c.confirm(ctx, order, nil); err != nil {
					return err
				}
				return c.finish(ctx)
			}
		}
		_, to, err := s.audience(ctx, q, table.ID, order.VisitID, deref(order.GuestDeviceID))
		if err != nil {
			return err
		}
		changed := events.Event{
			Kind: eventOrderChanged, BranchID: table.BranchID, TableID: table.ID,
			VisitID: deref(order.VisitID), OrderID: order.ID, To: to,
		}
		return s.record(ctx, tx, append([]events.Event{changed}, billed...)...)
	})
	if err != nil {
		return appTable(err)
	}
	return httpx.NoContent(w)
}

// changeWaiting changes a line that waits, and says what changed for the
// record: nil when nothing did.
func changeWaiting(ctx context.Context, q *servicedb.Queries, line servicedb.OrderItem, qty int32) (audit.Details, error) {
	if qty == line.Quantity {
		return nil, nil
	}
	details := audit.Details{}.Change("quantity", line.Quantity, qty)
	if qty > 0 {
		return details, q.SetQuantity(ctx, servicedb.SetQuantityParams{Quantity: qty, ID: line.ID})
	}
	return details.Change("state", stateWaiting, stateRefused), q.TakeLineOff(ctx, line.ID)
}

// lessOfConfirmed takes some or all of a confirmed line off the bill of the
// table's open visit, and says what changed for the record: nil when
// nothing did.
func (s *Service) lessOfConfirmed(ctx context.Context, tx db.Tx, q *servicedb.Queries, table servicedb.LockTableRow,
	order servicedb.Order, line servicedb.OrderItem, qty int32, by uuid.UUID) (audit.Details, error) {
	visit, err := q.OpenVisit(ctx, table.ID)
	if db.IsNoRows(err) || err == nil && deref(order.VisitID) != visit.ID {
		return nil, noOrder()
	}
	if err != nil {
		return nil, err
	}
	switch {
	case qty == line.Quantity:
		return nil, nil
	case qty > line.Quantity:
		return nil, apierr.Conflict(CodeAlreadyConfirmed, "A confirmed line only goes down: more of it is a new order.")
	}
	left, err := s.bills.Left(ctx, tx, visit.ID)
	if err != nil {
		return nil, err
	}
	if int64(line.Quantity-qty)*line.UnitPriceCents > left {
		return nil, apierr.Conflict(CodeAlreadyPaid, "The bill would be less than what is paid already.")
	}
	// What the part no longer sold took comes back.
	now := s.now()
	if err := s.stock.PutBack(ctx, tx, line.ID, line.Quantity, qty, by, now); err != nil {
		return nil, err
	}
	details := audit.Details{}.Change("quantity", line.Quantity, qty)
	if qty > 0 {
		return details, q.SetQuantity(ctx, servicedb.SetQuantityParams{Quantity: qty, ID: line.ID})
	}
	details = details.Change("state", stateConfirmed, stateCancelled).Change("reason", nil, notAvailable)
	return details, q.CancelItem(ctx, servicedb.CancelItemParams{CancelledBy: by, Now: now, Reason: notAvailable, ID: line.ID})
}

func anyWaiting(items []servicedb.OrderItem) bool {
	for _, it := range items {
		if it.State == stateWaiting {
			return true
		}
	}
	return false
}

// --- By mouth --------------------------------------------------------------------

type byMouthBody struct {
	Lines []byMouthLine `json:"lines"`
}

type byMouthLine struct {
	ItemID string  `json:"item_id"`
	SizeID *string `json:"size_id"`
	Qty    int64   `json:"qty"`
}

// byMouth adds what the guest said aloud, confirmed at once by the caller,
// as POST /tables/{table_id}/orders does. The Idempotency-Key stands for
// the order's client ID.
func (s *Service) byMouth(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	key, err := idem.Key(r)
	if err != nil {
		return err
	}
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return noTable()
	}
	var body byMouthBody
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	if len(body.Lines) == 0 || len(body.Lines) > maxLines {
		return apierr.BadRequest("An order has from 1 to 50 lines.")
	}
	lines := make([]line, len(body.Lines))
	var items []uuid.UUID
	for i, l := range body.Lines {
		item, err := uuid.Parse(l.ItemID)
		if err != nil {
			return noItem()
		}
		if l.Qty < 1 || l.Qty > maxAppQuantity {
			return apierr.BadRequest("qty must be a number from 1 to 99.")
		}
		lines[i] = line{item: item, quantity: int32(l.Qty)}
		if l.SizeID != nil {
			size, err := uuid.Parse(*l.SizeID)
			if err != nil {
				return apierr.BadRequest("There is no such size of the item.")
			}
			lines[i].size = &size
		}
		items = append(items, item)
	}
	// Every item must be on the menu before anything else is said of it.
	found, err := servicedb.New(s.db).MenuItems(ctx, servicedb.MenuItemsParams{BranchID: a.BranchID, Ids: items})
	if err != nil {
		return err
	}
	for _, item := range items {
		if !onMenu(found, item) {
			return noItem()
		}
	}

	client := uuid.New()
	if key != "" {
		client = idem.ID(a.StaffID, key)
	}
	_, _, err = s.takeByMouth(ctx, a.StaffID, tableID, client, lines)
	var e *apierr.Error
	switch {
	case errors.As(err, &e) && e.Code == CodeItemSoldOut:
		return apierr.Conflict(CodeSoldOut, "An item is sold out.")
	case errors.As(err, &e) && e.Code == apierr.CodeValidationFailed:
		return apierr.BadRequest("A size is missing, or is not a size of its item.")
	case err != nil:
		return appTable(err)
	}
	return httpx.NoContent(w)
}

func onMenu(found []servicedb.MenuItemsRow, id uuid.UUID) bool {
	for _, f := range found {
		if f.ID == id {
			return true
		}
	}
	return false
}

// --- Sold out ------------------------------------------------------------------------

type soldOutBody struct {
	SoldOut *bool `json:"sold_out"`
}

// setSoldOut marks an item of the caller's branch's menu sold out, or back
// on it. Any waiter of the branch does (decided by Bisrat Beriso, 10 Dec
// 2026). Every waiter's screen and every guest's page read the menu again.
func (s *Service) setSoldOut(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	if a.BranchID == uuid.Nil {
		return apierr.Forbidden("Only a person of a branch marks its menu.")
	}
	itemID, err := access.PathID(r, "item_id")
	if err != nil {
		return noItem()
	}
	var body soldOutBody
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	if body.SoldOut == nil {
		return apierr.BadRequest("sold_out is required.")
	}
	soldOut := *body.SoldOut

	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		found, err := q.MenuItems(ctx, servicedb.MenuItemsParams{BranchID: a.BranchID, Ids: []uuid.UUID{itemID}})
		if err != nil {
			return err
		}
		if len(found) == 0 {
			return noItem()
		}
		mark := q.MarkBackOnMenu
		if soldOut {
			mark = q.MarkSoldOut
		}
		id, err := mark(ctx, itemID)
		if db.IsNoRows(err) {
			return nil // it is so already
		}
		if err != nil {
			return err
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action: actionSoldOut, ThingType: thingMenuItem, ThingID: id, BranchID: a.BranchID,
			Details: audit.Details{}.Change("sold_out", !soldOut, soldOut),
		})
		if err != nil {
			return err
		}
		return s.record(ctx, tx, events.Event{Kind: eventMenuChanged, BranchID: a.BranchID, To: events.Audience{AllWaiters: true, AllGuests: true}})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
