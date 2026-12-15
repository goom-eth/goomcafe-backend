// Package liveboard is the staff pages' Live board (docs/WEB-LIVE-REPORTS.md,
// stage A): the tables of a branch and what each needs, today's orders, the
// money of today, every try at paying, the waiters on the line, an open line
// that brings each change whole, and the actions a manager takes there.
//
// It reads the tables the other features keep and answers in the pages'
// shapes. It changes nothing by itself: each action goes through the feature
// that owns it (live service, paying, shifts), so the waiter app and the
// guests see it at once, with the same rules, audit entries and events.
//
// Every route is under /manage/branches/{branch_id}/live, for a manager of
// that branch or the owner.
package liveboard

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/liveboard/liveboarddb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/service"
)

// Money is what paying says of a visit's bill. app gives it package
// payments.
type Money interface {
	Bill(ctx context.Context, tx db.Tx, visit uuid.UUID) (Bill, error)
	// Bills is Bill of many visits at once, for the lists of days and
	// weeks; a visit that does not exist is left out.
	Bills(ctx context.Context, tx db.Tx, visits []uuid.UUID) (map[uuid.UUID]Bill, error)
}

// Bill is a visit's bill, as paying works it out.
type Bill struct {
	// Items is what its confirmed items cost; Discount what was taken off.
	Items, Discount int64
	// Due is what the visit still owes of its own bill, after its payments
	// and, when it pays together, its share of the group's.
	Due int64
	// Payments are those toward it (its group's when it pays together),
	// oldest first, the rows of moves included.
	Payments []Paid
}

// Paid is a payment toward a bill.
type Paid struct {
	ID            uuid.UUID
	Kind          string // bank_checked, cash or not_checked
	Amount, Sales int64
	Bank          *string
	At            time.Time
	// Moved is the payment a move's row moves: below 0 off this bill.
	Moved *uuid.UUID
}

// Orders is what live service does for the board.
type Orders interface {
	AddForTable(ctx context.Context, by, table, client uuid.UUID, lines []service.NewLine) error
	MoveItems(ctx context.Context, by, from, to uuid.UUID, moves []service.Moved) error
}

// Rota gives a table to a waiter in the open shift. app gives it package
// shifts.
type Rota interface {
	GiveTable(ctx context.Context, branch, table, waiter uuid.UUID) error
}

// Forward runs one of the API's own endpoints for the caller of r, as if
// the caller had called it: the same login, the same rules. body is sent as
// JSON (nil: none). A refusal comes back as the *apierr.Error it answered.
// app gives it its own router.
type Forward func(r *http.Request, method, path string, body any) error

// Recheck checks again, on an open line, that the caller may still hold it.
type Recheck func(r *http.Request) error

// Board serves the routes of the Live board.
type Board struct {
	db      *db.DB
	hub     *events.Hub
	clock   clock.Clock
	money   Money
	orders  Orders
	rota    Rota
	forward Forward
	recheck Recheck
	days    Calendar
	stock   NightStocks
}

// New returns the board. A nil clock means the real one.
func New(database *db.DB, hub *events.Hub, c clock.Clock, money Money, orders Orders, rota Rota, forward Forward, recheck Recheck, days Calendar) *Board {
	if c == nil {
		c = clock.System()
	}
	return &Board{db: database, hub: hub, clock: c, money: money, orders: orders, rota: rota, forward: forward, recheck: recheck, days: days}
}

// WithStock gives the night reports their stock part.
func (b *Board) WithStock(s NightStocks) *Board {
	b.stock = s
	return b
}

// Register adds the board's routes. stream is the group with no time limit,
// for the open line.
func (b *Board) Register(api, stream *access.Router) {
	const live = "/manage/branches/{branch_id}/live"
	api.Get(access.Manager, live, b.getTables)
	api.Get(access.Manager, live+"/orders", b.getOrders)
	api.Get(access.Manager, live+"/money", b.getMoney)
	api.Get(access.Manager, live+"/waiters", b.getWaiters)
	stream.Get(access.Manager, live+"/events", b.line)
	api.Get(access.Manager, live+"/events/last", b.last)
	api.Get(access.Manager, live+"/events/missed", b.missed)
	api.Post(access.Manager, live+"/{table_id}/clear", b.clear)
	api.Put(access.Manager, live+"/{table_id}/waiter", b.giveWaiter)
	api.Post(access.Manager, live+"/{table_id}/orders", b.addOrder)
	api.Post(access.Manager, live+"/{table_id}/join", b.join)
	api.Delete(access.Manager, live+"/{table_id}/join", b.separate)
	api.Post(access.Manager, live+"/{table_id}/move-items", b.moveItems)
	api.Post(access.Manager, live+"/payments/{payment_id}/move", b.movePayment)
	api.Post(access.Manager, live+"/{table_id}/close-unpaid", b.closeUnpaid)
	api.Get(access.Manager, "/manage/orders", b.listOrders)
	api.Get(access.Manager, "/manage/night-reports", b.nightReports)
	api.Get(access.Owner, "/manage/audit-log", b.auditLog)
}

// branch reads the path's branch: one the caller reaches, or not_found.
func (b *Board) branch(r *http.Request) (uuid.UUID, error) {
	id, err := access.PathID(r, "branch_id")
	if err != nil {
		return uuid.Nil, err
	}
	if err := access.RequireBranch(r.Context(), id); err != nil {
		return uuid.Nil, err
	}
	exists, err := liveboarddb.New(b.db).BranchExists(r.Context(), id)
	if err != nil {
		return uuid.Nil, err
	}
	if !exists {
		return uuid.Nil, apierr.NotFound("There is no such branch.")
	}
	return id, nil
}

// table reads the path's table: one of the branch, or not_found.
func (b *Board) table(r *http.Request, branch uuid.UUID) (uuid.UUID, error) {
	id, err := access.PathID(r, "table_id")
	if err != nil {
		return uuid.Nil, noTable()
	}
	t, err := liveboarddb.New(b.db).TableBranch(r.Context(), id)
	if db.IsNoRows(err) || err == nil && (t.BranchID != branch || !t.Active) {
		return uuid.Nil, noTable()
	}
	return id, err
}

func noTable() error { return apierr.NotFound("There is no such table in this branch.") }

// today is the Addis day now, as UTC times.
func (b *Board) today() (time.Time, time.Time) {
	return clock.Day(b.clock.Now(), 0)
}
