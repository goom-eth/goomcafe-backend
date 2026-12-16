package events

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events/eventsdb"
	"goomcafe.et/server/internal/platform/actor"
)

// The staff pages' side of the hub (docs/WEB-LIVE-REPORTS.md, stage A).
//
// The pages follow the same numbered events as every screen, through Follow,
// and turn each into the whole things it touched. Some events are theirs
// alone: no other line sends them, so the waiter app's line stays as it was.

// The pages' own events.
const (
	// KindTry: a receipt was checked, whatever the bank said. Written by the
	// database (migration 00038), with the try's visit and table.
	KindTry = "try.recorded"
	// KindOnline and KindOffline: a waiter's phone opened its first line, or
	// closed its last. Waiters holds the waiter.
	KindOnline  = "waiter.online"
	KindOffline = "waiter.offline"
)

// GuestsOnly reports whether a kind of event goes to guest phones only:
// a table's shared basket is the guests' own until they send it.
func GuestsOnly(kind string) bool { return kind == KindBasket }

// KindBasket is the kind of a change to a table's shared basket.
const KindBasket = "basket.changed"

// PagesOnly reports whether an event of that kind is for the staff pages'
// line only.
func PagesOnly(kind string) bool {
	return kind == KindTry || kind == KindOnline || kind == KindOffline
}

// Raw is an event as the database keeps it.
type Raw = eventsdb.BetweenRow

// Presence is told when a waiter's phone comes onto the line or leaves it
// (the first line opened, the last closed). The app records it as an event.
// It is called in its own goroutine.
type Presence func(ctx context.Context, staffID, branchID uuid.UUID, online bool)

// OnPresence sets who is told of waiters coming and going. Nil: nobody.
func (h *Hub) OnPresence(p Presence) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.presence = p
}

// here is a waiter on the line: how many lines their phones hold, since when.
type here struct {
	branch uuid.UUID
	lines  int
	since  time.Time
}

// arrive counts a line opened. The caller holds h.mu.
func (h *Hub) arrive(v Viewer) {
	if v.Role != actor.RoleWaiter || v.StaffID == uuid.Nil {
		return
	}
	w := h.present[v.StaffID]
	if w == nil {
		w = &here{branch: v.BranchID, since: h.clock.Now()}
		h.present[v.StaffID] = w
		h.tell(v.StaffID, v.BranchID, true)
	}
	w.lines++
}

// depart counts a line closed. The caller holds h.mu.
func (h *Hub) depart(v Viewer) {
	w := h.present[v.StaffID]
	if v.Role != actor.RoleWaiter || w == nil {
		return
	}
	if w.lines--; w.lines > 0 {
		return
	}
	delete(h.present, v.StaffID)
	if !h.stopped {
		h.tell(v.StaffID, w.branch, false)
	}
}

func (h *Hub) tell(staff, branch uuid.UUID, online bool) {
	if h.presence == nil {
		return
	}
	p := h.presence
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		p(ctx, staff, branch, online)
	}()
}

// Online is the waiters of the branch whose phone holds a line now, with
// when it came onto the line.
func (h *Hub) Online(branch uuid.UUID) map[uuid.UUID]time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[uuid.UUID]time.Time{}
	for id, w := range h.present {
		if w.branch == branch {
			out[id] = w.since
		}
	}
	return out
}

// Newest is the number of the newest event.
func (h *Hub) Newest(ctx context.Context) (int64, error) {
	return h.q.Newest(ctx)
}

// ErrTooOld: the events after the number asked for are no longer kept.
var ErrTooOld = errors.New("events: no longer kept")

// Since reads the events v sees after `after`, oldest first, at most max of
// them. ErrTooOld when some were deleted, or when `after` is a number this
// server never gave.
func (h *Hub) Since(ctx context.Context, v Viewer, after int64, max int) ([]Raw, error) {
	newest, err := h.q.Newest(ctx)
	if err != nil {
		return nil, err
	}
	if after > newest {
		return nil, ErrTooOld
	}
	if after == newest {
		return nil, nil
	}
	oldest, err := h.q.Oldest(ctx)
	if err != nil {
		return nil, err
	}
	if oldest == 0 || after < oldest-1 {
		return nil, ErrTooOld
	}
	var out []Raw
	for len(out) < max {
		rows, err := h.q.Between(ctx, eventsdb.BetweenParams{After: after, Upto: newest, MaxRows: batch})
		if err != nil {
			return nil, err
		}
		for _, e := range rows {
			if v.sees(e) && len(out) < max {
				out = append(out, e)
			}
		}
		if len(rows) < batch {
			break
		}
		after = rows[len(rows)-1].ID
	}
	return out, nil
}

// Following is an open line of the staff pages, as Follow gives it.
type Following struct {
	// Events brings each new event v sees, after Upto, in order. It is
	// closed when the line falls behind or the server stops: the page
	// opens the line again and catches up.
	Events <-chan Raw
	// Upto is the newest event the hub had sent when the line opened: the
	// line brings every later one, and the caller catches up to it with
	// Since.
	Upto int64
	// Beat is how often a quiet line gets a ping.
	Beat time.Duration

	h *Hub
	l *line
}

// Follow opens a line for the staff pages. Close it with Leave.
func (h *Hub) Follow(ctx context.Context, v Viewer) (*Following, error) {
	v.Pages = true
	l, upto, err := h.join(ctx, v)
	if errors.Is(err, errStopping) {
		return nil, ErrStopping
	}
	if err != nil {
		return nil, err
	}
	return &Following{Events: l.ch, Upto: upto, Beat: h.beat, h: h, l: l}, nil
}

// ErrStopping: the server is stopping; the line opens again in a moment.
var ErrStopping = errStopping

// Leave closes the line.
func (f *Following) Leave() { f.h.leave(f.l) }

// Send has the hub read and send what is new now, so that a line about to
// catch up does not wait for the next notice.
func (h *Hub) Send(ctx context.Context) error { return h.send(ctx) }

// WaiterOf is the waiter a presence event is about.
func WaiterOf(e Raw) uuid.UUID {
	if (e.Kind == KindOnline || e.Kind == KindOffline) && len(e.Waiters) == 1 {
		return e.Waiters[0]
	}
	return uuid.Nil
}

// IsPresence reports whether e says a waiter came or went.
func IsPresence(e Raw) bool { return slices.Contains([]string{KindOnline, KindOffline}, e.Kind) }
