// Package service is live service: guests' phones, tables' visits, orders,
// and the requests they make to the waiters.
//
//	POST   /api/v1/guest/tables/{sticker_code}/join     public   a phone opens a table's sticker
//	GET    /api/v1/guest/visit                          guest    what the phone shows
//	POST   /api/v1/guest/orders                         guest    send an order
//	POST   /api/v1/guest/orders/{order_id}/remind       guest    tap again on an order that waits
//	POST   /api/v1/guest/calls                          guest    call the waiter, or ask for the bill
//	GET    /api/v1/guest/events                         guest    the phone's open line
//	POST   /api/v1/guest/basket/…                       guest    the table's shared basket (basket.go)
//	GET    /api/v1/me/tables                            staff    the waiter's tables in the open shift
//	GET    /api/v1/tables/{table_id}/service            staff    a table now
//	POST   /api/v1/tables/{table_id}/orders             staff    add an order a guest gave aloud
//	POST   /api/v1/tables/{table_id}/orders/confirm     staff    confirm every waiting order of a table
//	POST   /api/v1/tables/{table_id}/bill               staff    the guests asked for the bill aloud
//	POST   /api/v1/tables/{table_id}/help               staff    a waiter helps at a table
//	DELETE /api/v1/tables/{table_id}/help               staff    and stops
//	POST   /api/v1/orders/{order_id}/confirm            staff    confirm an order, refusing items or none
//	POST   /api/v1/order-items/{order_item_id}/cancel   manager  cancel a confirmed item
//	POST   /api/v1/requests/{request_id}/handled        staff    "I handled it"
//	POST   /api/v1/requests/{request_id}/clear          manager  clear a request, or its alert
//	GET    /api/v1/branches/{branch_id}/service         manager  the branch now
//
// A guest's order waits until a person of the branch confirms it: nothing a
// guest sends is real by itself. The first confirmation at a table opens its
// visit. An order that waits, "call the waiter" and "bill please" are each
// a request to the table's waiter in the open shift, or to every waiter
// when the table has none. A waiter who helps at a table sees it and its
// events; its requests still go to its own waiter. When who serves which
// table changes, the open requests follow (TablesChanged).
//
// After a tap, a button rests two minutes ("bill please" four). The second tap reminds the
// waiter; the third reaches every waiter. What nobody tapped again for five
// minutes ends quietly (EndQuiet, point 14).
//
// What holds whatever the order of the requests:
//
//   - Every change of a table (an order sent, added or confirmed) locks the
//     table first, so that they follow each other. A table has at most one
//     open visit (a unique index).
//   - An order is handled once. Confirming changes a waiting order only; the
//     second of two at the same moment gets order_already_handled.
//   - An order is sent once: the phone's client ID is unique per phone, and
//     per waiter for an order by mouth (rule 6).
//   - What an item is and costs never changes once sent (point 12; a
//     trigger), and nothing of an order is deleted.
//
// Every change writes its events, last in its transaction (rule 4). A
// table's events go to its waiter, or to every waiter when it has none, and
// to the phones of its visit; the branch's managers and the owner receive
// every event.
package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/ratelimit"
)

// The error codes of this package. They are in the API contract.
const (
	CodeOrderAlreadyHandled apierr.Code = "order_already_handled"
	CodeItemSoldOut         apierr.Code = "item_sold_out"
	CodeVisitNotOpen        apierr.Code = "visit_not_open"
	CodeRequestResting      apierr.Code = "request_resting"
	CodeNoOpenShift         apierr.Code = "no_open_shift"
)

// The audit actions of this package, as the contract lists them.
const (
	actionSoldOut        = "menu_item.sold_out"
	actionItemCancelled  = "order_item.cancelled"
	actionLineChanged    = "order_item.changed"
	actionRequestCleared = "request.cleared"
	thingMenuItem        = "menu_item"
	thingOrderItem       = "order_item"
	thingRequest         = "request"
)

// The kinds of events of this package, as the contract lists them.
const (
	eventOrderSent      = "order.sent"
	eventOrderConfirmed = "order.confirmed"
	eventOrderRefused   = "order.refused"
	eventOrderAdded     = "order.added"
	eventItemCancelled  = "order_item.cancelled"
	eventOrderChanged   = "order.changed"
	eventVisitOpened    = "visit.opened"
	eventVisitBill      = "visit.bill"
	eventRequestOpened  = "request.opened"
	eventRequestTapped  = "request.tapped"
	eventRequestAlert   = "request.alert"
	eventRequestEnded   = "request.ended"
	eventTablesChanged  = "tables.changed"
	eventMenuChanged    = "menu.changed"
	eventVisitSettled   = "visit.settled"
	eventVisitUnpaid    = "visit.closed_unpaid"
	eventVisitReopened  = "visit.reopened"
)

// The states, as the database and the contract name them.
const (
	stateWaiting   = "waiting"
	stateConfirmed = "confirmed"
	stateRefused   = "refused"
	stateCancelled = "cancelled"

	sourceGuest  = "guest"
	sourceWaiter = "waiter"

	kindOrder = "order"
	kindCall  = "call"
	kindBill  = "bill"

	stateCalledAgain = "called_again"
	stateAlert       = "alert"
	stateEnded       = "ended"
	endHandled       = "handled"
	endCleared       = "cleared"
	endSettled       = "settled"

	visitOpen = "open"
	visitBill = "bill"

	reasonSoldOut = "sold_out"
	reasonOther   = "other"
)

// What a guest's phone may send: orders and taps, per phone and per table.
// A table of friends orders a few times an hour; a phone that sends more is
// a mistake or abuse.
const (
	phonePerMinute = 6
	phoneBurst     = 6
	tablePerMinute = 20
	tableBurst     = 20
)

// A guest's button rests after a tap: "call the waiter" and an order's
// reminder two minutes, "bill please" four (the website's handoff of 16
// December 2026, A2). What nobody tapped again ends by itself after the
// rest and three minutes more (point 14).
const (
	rest     = 2 * time.Minute
	billRest = 4 * time.Minute
	calmer   = 3 * time.Minute
)

// restOf is how long a request's button rests after a tap.
func restOf(kind string) time.Duration {
	if kind == kindBill {
		return billRest
	}
	return rest
}

// QuietEvery is how often the quiet end runs: an ending may be up to this
// late.
const QuietEvery = 30 * time.Second

// Service holds live service.
type Service struct {
	db     *db.DB
	audit  *audit.Log
	events *events.Log
	hub    *events.Hub
	clock  clock.Clock
	// bills is what paying says a visit owes (UseBills).
	bills Bills
	// stock follows the confirmed lines (UseStock).
	stock Stock
	// perPhone and perTable limit what guests' phones send.
	perPhone *ratelimit.Limiter
	perTable *ratelimit.Limiter
	// perBasket limits the changes a phone makes to its table's basket.
	perBasket *ratelimit.Limiter
}

// New returns live service. c may be nil for the system clock.
func New(database *db.DB, log *audit.Log, ev *events.Log, hub *events.Hub, c clock.Clock) *Service {
	if c == nil {
		c = clock.System()
	}
	return &Service{
		db: database, audit: log, events: ev, hub: hub, clock: c, stock: noStock{},
		perPhone:  ratelimit.NewLimiter(c, phonePerMinute, phoneBurst),
		perTable:  ratelimit.NewLimiter(c, tablePerMinute, tableBurst),
		perBasket: ratelimit.NewLimiter(c, basketPerMinute, basketBurst),
	}
}

// Stock is what live service asks package stock (GOO-48), in the
// transaction that confirms or cancels lines of orders, before it records
// its events (the stock records its own, stock.low, and an event is the
// last step): to take what confirmed lines use off the stock, and to put
// back what the part of a line that is cancelled took. Stock never refuses
// a sale.
type Stock interface {
	// Sell takes what the confirmed lines use. Called once per
	// transaction, with every line it confirmed.
	Sell(ctx context.Context, tx db.Tx, lines []uuid.UUID, by uuid.UUID, at time.Time) error
	// PutBack puts back what a line took for the part cancelled: it goes
	// from quantity from to quantity to (0: all of it).
	PutBack(ctx context.Context, tx db.Tx, line uuid.UUID, from, to int32, by uuid.UUID, at time.Time) error
}

// UseStock gives live service the stock to follow the orders. Until it is
// given, no stock is kept (live service's own tests).
func (s *Service) UseStock(st Stock) { s.stock = st }

// noStock keeps no stock.
type noStock struct{}

func (noStock) Sell(context.Context, db.Tx, []uuid.UUID, uuid.UUID, time.Time) error { return nil }
func (noStock) PutBack(context.Context, db.Tx, uuid.UUID, int32, int32, uuid.UUID, time.Time) error {
	return nil
}

// Register adds the routes. The guest phone's open line goes on stream,
// which has no time limit.
func (s *Service) Register(api, stream *access.Router) {
	api.Post(access.Public, "/guest/tables/{sticker_code}/join", s.join)
	api.Get(access.Guest, "/guest/visit", s.guestVisit)
	api.Post(access.Guest, "/guest/orders", s.sendOrder)
	api.Post(access.Guest, "/guest/orders/{order_id}/remind", s.remind)
	api.Post(access.Guest, "/guest/calls", s.call)
	stream.Get(access.Guest, "/guest/events", s.guestLine)
	s.registerBasket(api)

	api.Get(access.Staff, "/me/tables", s.myTables)
	api.Get(access.Staff, "/tables/{table_id}/service", s.tableService)
	api.Post(access.Staff, "/tables/{table_id}/orders", s.addOrder)
	api.Post(access.Staff, "/tables/{table_id}/orders/confirm", s.confirmTable)
	api.Post(access.Staff, "/tables/{table_id}/bill", s.bill)
	api.Post(access.Staff, "/tables/{table_id}/help", s.help)
	api.Delete(access.Staff, "/tables/{table_id}/help", s.stopHelping)
	api.Post(access.Staff, "/orders/{order_id}/confirm", s.confirmOrder)
	api.Post(access.Manager, "/order-items/{order_item_id}/cancel", s.cancelItem)
	api.Post(access.Staff, "/requests/{request_id}/handled", s.handled)
	api.Post(access.Manager, "/requests/{request_id}/clear", s.clear)
	api.Post(access.Staff, "/my-tables/{table_id}", s.addMyTable)
	api.Delete(access.Staff, "/my-tables/{table_id}", s.removeMyTable)
	api.Post(access.Staff, "/alerts/{table_id}/handled", s.alertHandled)
	api.Post(access.Staff, "/tables/{table_id}/orders/{order_id}/confirm", s.appConfirm)
	api.Put(access.Staff, "/tables/{table_id}/orders/{order_id}/lines/{line_id}", s.changeLine)
	api.Post(access.Staff, "/tables/{table_id}/by-mouth", s.byMouth)
	api.Post(access.Staff, "/tables/{table_id}/move", s.moveGuests)
	api.Put(access.Staff, "/menu/items/{item_id}/sold-out", s.setSoldOut)
	api.Get(access.Manager, "/branches/{branch_id}/service", s.branchService)
}

// limit takes one send from the phone's allowance and the table's.
func (s *Service) limit(phone, table uuid.UUID) error {
	if wait, ok := s.perPhone.Allow(phone.String()); !ok {
		return apierr.RateLimited(wait)
	}
	if wait, ok := s.perTable.Allow(table.String()); !ok {
		return apierr.RateLimited(wait)
	}
	return nil
}

// now is the clock's time, as the database keeps it: to the microsecond, so
// that what is answered and what is read back later are the same.
func (s *Service) now() time.Time { return s.clock.Now().Truncate(time.Microsecond) }

// noSuchTable is a table that does not exist, or is of another branch.
func noSuchTable() error { return apierr.NotFound("There is no such table in your branch.") }
