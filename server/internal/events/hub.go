package events

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events/eventsdb"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
)

// Keep is how long events are kept. A screen away longer reads everything
// again (the contract, "The open line").
const Keep = 24 * time.Hour

// The hub's own numbers.
const (
	// batch is how many events the hub reads at once.
	batch = 500
	// lineBuffer is how many events wait for a line that is slow to write
	// them. When it is full the line is closed: the screen opens it again
	// and catches up from the database, and nobody else waits for it.
	lineBuffer = 256
	// safetyNet is how often the hub looks for new events by itself, in
	// case a notice from PostgreSQL was lost while it was reconnecting.
	safetyNet = 5 * time.Second
)

// Viewer is who holds an open line: a person of the cafe, or a guest phone.
type Viewer struct {
	// Role, StaffID and BranchID are the person's, as their login says.
	// The owner's BranchID is uuid.Nil.
	Role     actor.Role
	StaffID  uuid.UUID
	BranchID uuid.UUID
	// GuestID is a guest phone's ID; then BranchID is its table's branch.
	GuestID uuid.UUID
	// Pages is the staff pages' line (Follow): it also receives the pages'
	// own events, which no other line ever sends.
	Pages bool
}

// Staff is the Viewer of a logged-in person.
func Staff(a actor.Actor) Viewer {
	return Viewer{Role: a.Role, StaffID: a.StaffID, BranchID: a.BranchID}
}

// sees reports whether the event belongs on the viewer's line.
func (v Viewer) sees(e sent) bool {
	if PagesOnly(e.Kind) && !v.Pages {
		return false
	}
	if GuestsOnly(e.Kind) && v.GuestID == uuid.Nil {
		return false
	}
	if v.GuestID != uuid.Nil {
		return e.BranchID == v.BranchID && (e.AllGuests || slices.Contains(e.Guests, v.GuestID))
	}
	switch v.Role {
	case actor.RoleOwner:
		return true
	case actor.RoleManager:
		return e.BranchID == v.BranchID
	case actor.RoleWaiter:
		return e.BranchID == v.BranchID && (e.AllWaiters || slices.Contains(e.Waiters, v.StaffID))
	}
	return false
}

// mine reports whether a waiter's event is about one of their tables: one
// they serve or help at, or one with no waiter, which is everyone's.
func (v Viewer) mine(e sent) bool {
	return slices.Contains(e.Waiters, v.StaffID) || (e.AllWaiters && len(e.Waiters) == 0 && e.TableID != nil)
}

// sent is an event as the database holds it, with its table's name.
type sent = eventsdb.BetweenRow

// Hub sends the new events to the open lines. One Hub serves the server.
type Hub struct {
	db    *db.DB
	q     *eventsdb.Queries
	log   *slog.Logger
	clock clock.Clock
	// beat is how often a quiet line gets a comment, and its caller is
	// checked again.
	beat time.Duration

	// sending is held while the hub reads and sends, so that two reads never
	// send the same events twice.
	sending sync.Mutex

	mu      sync.Mutex
	loaded  bool  // last was read from the database
	last    int64 // the newest event sent
	lines   map[*line]struct{}
	stopped bool

	// The waiters whose phone holds a line, for the staff pages (pages.go).
	presence Presence
	present  map[uuid.UUID]*here
}

// Options are the hub's settings. The zero values are the real ones.
type Options struct {
	// Clock tells the time, for deleting old events. Nil: the real clock.
	Clock clock.Clock
	// Beat is how often a line gets a comment. Zero: 15 seconds, as the
	// waiter app's contract asks.
	Beat time.Duration
}

// NewHub returns the hub. It sends nothing until Run.
func NewHub(database *db.DB, log *slog.Logger, opts Options) *Hub {
	if opts.Clock == nil {
		opts.Clock = clock.System()
	}
	if opts.Beat <= 0 {
		opts.Beat = 15 * time.Second
	}
	return &Hub{
		db:      database,
		q:       eventsdb.New(database.Pool()),
		log:     log,
		clock:   opts.Clock,
		beat:    opts.Beat,
		lines:   map[*line]struct{}{},
		present: map[uuid.UUID]*here{},
	}
}

// Run sends new events as they are committed, until ctx ends. Then it
// closes every line.
//
// It listens for PostgreSQL's notices (events.Record sends one with each
// commit), and also looks by itself every few seconds. When listening
// fails, it tries again, and the lines still get their events meanwhile.
func (h *Hub) Run(ctx context.Context) error {
	defer h.Stop()
	go h.safetyNet(ctx)
	for ctx.Err() == nil {
		err := h.listen(ctx)
		if ctx.Err() != nil {
			break
		}
		h.log.LogAttrs(ctx, slog.LevelWarn, "events: listening for new events stopped; trying again",
			slog.String("error", err.Error()))
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	return nil
}

// listen sends the new events after each notice, until ctx ends or the
// connection fails.
func (h *Hub) listen(ctx context.Context) error {
	pooled, err := h.db.Pool().Acquire(ctx)
	if err != nil {
		return err
	}
	// The connection now listens: it no longer goes back to the pool.
	conn := pooled.Hijack()
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN goomcafe_events"); err != nil {
		return err
	}
	for {
		// Events committed before LISTEN started had no listener.
		if err := h.send(ctx); err != nil {
			return err
		}
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
	}
}

func (h *Hub) safetyNet(ctx context.Context) {
	tick := time.NewTicker(safetyNet)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := h.send(ctx); err != nil && ctx.Err() == nil {
				h.log.LogAttrs(ctx, slog.LevelWarn, "events: reading new events failed",
					slog.String("error", err.Error()))
			}
		}
	}
}

// send reads the events after the last one sent, and gives each to the lines
// that see it.
func (h *Hub) send(ctx context.Context) error {
	h.sending.Lock()
	defer h.sending.Unlock()
	if err := h.load(ctx); err != nil {
		return err
	}
	for {
		h.mu.Lock()
		after := h.last
		h.mu.Unlock()
		rows, err := h.q.Between(ctx, eventsdb.BetweenParams{After: after, Upto: math.MaxInt64, MaxRows: batch})
		if err != nil {
			return err
		}
		h.mu.Lock()
		for _, e := range rows {
			for l := range h.lines {
				if l.viewer.sees(e) {
					h.push(l, e)
				}
			}
			h.last = e.ID
		}
		h.mu.Unlock()
		if len(rows) < batch {
			return nil
		}
	}
}

// load reads the newest event's number once, before anything is sent: the
// lines start from there, and the events before it are caught up from the
// database instead.
func (h *Hub) load(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.loaded {
		return nil
	}
	newest, err := h.q.Newest(ctx)
	if err != nil {
		return fmt.Errorf("events: the newest event: %w", err)
	}
	h.last, h.loaded = newest, true
	return nil
}

// push gives a line one event. A line whose buffer is full is closed. The
// caller holds h.mu.
func (h *Hub) push(l *line, e sent) {
	select {
	case l.ch <- e:
	default:
		delete(h.lines, l)
		close(l.ch)
	}
}

// line is one open line, as the hub sees it.
type line struct {
	viewer Viewer
	ch     chan sent
}

// errStopping answers a line opened while the server stops.
var errStopping = errors.New("events: the server is stopping")

// join adds a line. It returns the number of the newest event the hub has
// sent: the line receives every later one, and must catch up to it by
// itself.
func (h *Hub) join(ctx context.Context, v Viewer) (*line, int64, error) {
	if err := h.load(ctx); err != nil {
		return nil, 0, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return nil, 0, errStopping
	}
	l := &line{viewer: v, ch: make(chan sent, lineBuffer)}
	h.lines[l] = struct{}{}
	h.arrive(v)
	return l, h.last, nil
}

// leave removes a line that ended by itself.
func (h *Hub) leave(l *line) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.lines[l]; ok {
		delete(h.lines, l)
		close(l.ch)
	}
	h.depart(l.viewer)
}

// Stop closes every line and refuses new ones. The server calls it first
// when it stops, so that stopping does not wait for the open lines.
func (h *Hub) Stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.stopped = true
	for l := range h.lines {
		delete(h.lines, l)
		close(l.ch)
	}
}

// Open is how many lines are open now.
func (h *Hub) Open() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.lines)
}

// DeleteOld deletes the events older than Keep. A job runs it.
func (h *Hub) DeleteOld(ctx context.Context) error {
	n, err := h.q.DeleteBefore(ctx, h.clock.Now().Add(-Keep))
	if err != nil {
		return fmt.Errorf("events: delete old events: %w", err)
	}
	if n > 0 {
		h.log.LogAttrs(ctx, slog.LevelInfo, "events: old events deleted", slog.Int64("count", n))
	}
	return nil
}
