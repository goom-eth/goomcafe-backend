// Package events is the record of what changes during service, and the open
// lines that tell every screen about it as it happens (GOO-6).
//
// Every change of service writes an event, inside the transaction of the
// change itself, after everything else it writes:
//
//	err := database.InTx(ctx, func(tx db.Tx) error {
//	    …the change, its audit entry…
//	    return h.events.Record(ctx, tx, events.Event{
//	        Kind:     "order.sent",
//	        BranchID: table.BranchID,
//	        TableID:  table.ID,
//	        OrderID:  order.ID,
//	        To:       events.Audience{Waiters: []uuid.UUID{waiter}},
//	    })
//	})
//
// An event names what changed by ID, never with a person's name, an amount
// or a receipt reference: the screen reads what it shows again. (The waiter
// app's line adds the table's name, as on its sticker.)
//
// The rules of the open lines (docs/BACKEND-PLAN.md, section 6):
//
//   - Events become visible in the order of their numbers. Record takes a
//     turn that it holds until the transaction ends, so event 12 cannot be
//     seen before event 11 (section 3.3, rule 4). Record it last, so that
//     the turn is held only for the commit.
//   - The hub sends what the database holds (hub.go). After a commit,
//     PostgreSQL tells the hub, which reads the new events by number and
//     sends each to the lines that may see it. What a screen receives live
//     and what it receives when it catches up are the same rows.
//   - Each screen receives its own part (Viewer.sees). Who a waiter or a
//     guest is, is decided by the feature that writes the event, in its
//     Audience; managers and the owner see every event of their branches.
//   - A waiter's line is in the waiter app's words (its contract,
//     WaiterEvent): the feature that writes the event says which, in its
//     WaiterKind.
//
// Every feature of service imports this package, like package audit
// (ARCHITECTURE.md, section 2.1). It must therefore never import a feature,
// nor hold any feature's rules.
package events

import (
	"context"
	"fmt"
	"regexp"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events/eventsdb"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
)

// Event is one change of service.
type Event struct {
	// Kind is what happened, as "thing.verb": "order.sent". The kinds are
	// listed in the API contract (EventKind); a new one is added there
	// first, because screens act on it.
	Kind string
	// BranchID is the branch it happened in. Every event has one.
	BranchID uuid.UUID
	// What it is about. uuid.Nil means none.
	TableID   uuid.UUID
	VisitID   uuid.UUID
	OrderID   uuid.UUID
	RequestID uuid.UUID
	// To is who receives it, besides the branch's managers and the owner.
	To Audience
	// WaiterKind is what the waiter app is told. Empty means Changed.
	WaiterKind WaiterKind
}

// WaiterKind is what the waiter app is told of an event: whether the phone
// buzzes, and how (the waiter app's contract, EventKind).
type WaiterKind string

const (
	// Changed: something the screens show changed. They read it again, and
	// nothing buzzes.
	Changed WaiterKind = "changed"
	// NewOrder: a guest ordered at a table with no open visit.
	NewOrder WaiterKind = "new_order"
	// ExtraOrder: a guest ordered at a table whose visit is open.
	ExtraOrder WaiterKind = "extra_order"
	// Called: a guest called the waiter, or tapped again.
	Called WaiterKind = "called"
	// BillPlease: a guest asked for the bill.
	BillPlease WaiterKind = "bill_please"
	// ThirdCall: the third tap, which reaches every waiter of the branch.
	ThirdCall WaiterKind = "all_waiters"
)

// Audience is who receives an event, besides the managers of its branch and
// the owner, who receive every event.
type Audience struct {
	// Waiters receive it: the table's waiter, those who help at it.
	Waiters []uuid.UUID
	// AllWaiters: every waiter of the branch, as for a table with no
	// waiter.
	AllWaiters bool
	// Guests are guest phones, by their ID (never their code).
	Guests []uuid.UUID
	// AllGuests: every guest phone of the branch, as when the menu changes.
	AllGuests bool
}

// turn is the number of the advisory lock that puts events in order. Any
// number works, as long as nothing else in the database uses it.
const turn = 0x676f6f6d_6576 // "goomev"

var kindPattern = regexp.MustCompile(`^[a-z][a-z_]*\.[a-z][a-z_]*$`)

// Log writes events. One Log serves the whole server.
type Log struct {
	clock clock.Clock
}

// New returns the Log. A nil clock means the real one.
func New(c clock.Clock) *Log {
	if c == nil {
		c = clock.System()
	}
	return &Log{clock: c}
}

// Record writes one event, inside tx, and tells the hub once tx commits.
// Call it last in the transaction: from here until the commit, every other
// transaction that records an event waits for this one.
//
// Every error it returns is a mistake in the program or a database that
// fails; the change it belongs to must then be undone, which returning the
// error from InTx does.
func (l *Log) Record(ctx context.Context, tx db.Tx, e Event) error {
	if !kindPattern.MatchString(e.Kind) {
		return fmt.Errorf("events: the kind %q is not \"thing.verb\"", e.Kind)
	}
	if e.BranchID == uuid.Nil {
		return fmt.Errorf("events: %s: an event needs its branch", e.Kind)
	}
	if e.WaiterKind == "" {
		e.WaiterKind = Changed
	}
	q := eventsdb.New(tx)
	if err := q.TakeTurn(ctx, turn); err != nil {
		return fmt.Errorf("events: %s: take the turn: %w", e.Kind, err)
	}
	err := q.Insert(ctx, eventsdb.InsertParams{
		At:         l.clock.Now(),
		Kind:       e.Kind,
		BranchID:   e.BranchID,
		TableID:    orNull(e.TableID),
		VisitID:    orNull(e.VisitID),
		OrderID:    orNull(e.OrderID),
		RequestID:  orNull(e.RequestID),
		Waiters:    orEmpty(e.To.Waiters),
		AllWaiters: e.To.AllWaiters,
		Guests:     orEmpty(e.To.Guests),
		AllGuests:  e.To.AllGuests,
		WaiterKind: string(e.WaiterKind),
	})
	if err != nil {
		return fmt.Errorf("events: %s: %w", e.Kind, err)
	}
	if err := q.Notify(ctx); err != nil {
		return fmt.Errorf("events: %s: notify: %w", e.Kind, err)
	}
	return nil
}

func orNull(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}

func orEmpty(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}
