package events

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events/eventsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/logx"
)

// maxCatchUp is the most events a line catches up at once. A screen that
// missed more reads everything again: that is quicker for it than the events.
const maxCatchUp = 10_000

// retry tells EventSource how long to wait before it opens a dropped line
// again, in milliseconds.
const retry = 2000

// Recheck asks again whether the caller of a request may still hold its
// line: their login may have ended since it opened (switched off, moved, a
// new PIN). The hub calls it at each beat, and closes the line when it
// fails. The login feature provides it.
type Recheck func(r *http.Request) error

// Register adds GET /events, the open line of the staff screens. r must be a
// Router whose group has no time limit: the line stays open for hours.
func (h *Hub) Register(r *access.Router, recheck Recheck) {
	r.Get(access.Staff, "/events", func(w http.ResponseWriter, req *http.Request) error {
		return h.Serve(w, req, Staff(actor.Must(req.Context())), recheck)
	})
}

// Serve holds one open line for v until the screen leaves, the server
// stops, the line falls behind, or recheck fails. See the contract,
// GET /events.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, v Viewer, recheck Recheck) error {
	ctx := r.Context()
	after, catchUp := lastEventID(r)
	if catchUp {
		// The hub may not have sent the newest events yet. It sends them
		// now, so that a screen that saw them is not told to reload.
		if err := h.send(ctx); err != nil {
			return err
		}
	}
	l, upto, err := h.join(ctx, v)
	if errors.Is(err, errStopping) {
		return apierr.Unavailable("The server is stopping. Open the line again in a moment.")
	}
	if err != nil {
		return err
	}
	defer h.leave(l)

	head := w.Header()
	head.Set("Content-Type", "text/event-stream")
	head.Set("Cache-Control", "no-store")
	// Caddy and other proxies pass the line through as it is written.
	head.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	out := &writer{w: bufio.NewWriter(w), rc: http.NewResponseController(w), guest: v.GuestID != uuid.Nil}
	out.text(fmt.Sprintf("retry: %d\n\n", retry))
	if catchUp {
		reload, err := h.catchUp(ctx, out, v, after, upto)
		if err != nil {
			logx.From(ctx).LogAttrs(ctx, slog.LevelWarn, "events: catching up failed", slog.String("error", err.Error()))
			return nil
		}
		if reload {
			out.text("event: reload\ndata: {}\n\n")
			out.flush()
			return nil
		}
	}
	out.text(fmt.Sprintf("id: %d\nevent: ready\ndata: {\"last_event_id\":%d}\n\n", upto, upto))
	if out.flush() != nil {
		return nil
	}

	beat := time.NewTicker(h.beat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, open := <-l.ch:
			if !open {
				return nil
			}
			out.event(e)
			// Whatever else is waiting goes in the same write.
			for more := true; more; {
				select {
				case e, open := <-l.ch:
					if !open {
						out.flush()
						return nil
					}
					out.event(e)
				default:
					more = false
				}
			}
		case <-beat.C:
			if recheck != nil && recheck(r) != nil {
				return nil
			}
			out.text(": still here\n\n")
		}
		if out.flush() != nil {
			return nil
		}
	}
}

// catchUp writes the events after `after`, up to `upto`, that v sees. It
// reports reload when they are no longer all kept.
func (h *Hub) catchUp(ctx context.Context, out *writer, v Viewer, after, upto int64) (reload bool, err error) {
	if after == upto {
		return false, nil
	}
	if after > upto {
		// A number this server never gave: a database restored, or reset.
		return true, nil
	}
	oldest, err := h.q.Oldest(ctx)
	if err != nil {
		return false, err
	}
	if oldest == 0 || after < oldest-1 {
		// The events right after `after` were deleted.
		return true, nil
	}
	rows, err := h.q.Between(ctx, eventsdb.BetweenParams{After: after, Upto: upto, MaxRows: maxCatchUp + 1})
	if err != nil {
		return false, err
	}
	if len(rows) > maxCatchUp {
		return true, nil
	}
	for _, e := range rows {
		if v.sees(e) {
			out.event(e)
		}
	}
	return false, nil
}

// lastEventID reads Last-Event-ID. A value that is not an event's number
// counts as none: the line starts from now.
func lastEventID(r *http.Request) (int64, bool) {
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// writer writes the lines of the event stream. After its first failure it
// writes nothing more, and flush reports it.
type writer struct {
	w     *bufio.Writer
	rc    *http.ResponseController
	guest bool
	err   error
}

func (o *writer) text(s string) {
	if o.err == nil {
		_, o.err = o.w.WriteString(s)
	}
}

// event writes one event, with the data its screen may read.
func (o *writer) event(e sent) {
	var data any = staffData{
		ID: e.ID, Kind: e.Kind, At: e.At, BranchID: e.BranchID,
		TableID: e.TableID, VisitID: e.VisitID, OrderID: e.OrderID, RequestID: e.RequestID,
	}
	if o.guest {
		data = guestData{ID: e.ID, Kind: e.Kind, At: e.At, OrderID: e.OrderID, RequestID: e.RequestID}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		o.err = err
		return
	}
	o.text(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", e.ID, e.Kind, raw))
}

func (o *writer) flush() error {
	if o.err == nil {
		o.err = o.w.Flush()
	}
	if o.err == nil {
		o.err = o.rc.Flush()
	}
	return o.err
}

// staffData matches the Event schema in the contract.
type staffData struct {
	ID        int64      `json:"id"`
	Kind      string     `json:"kind"`
	At        time.Time  `json:"at"`
	BranchID  uuid.UUID  `json:"branch_id"`
	TableID   *uuid.UUID `json:"table_id"`
	VisitID   *uuid.UUID `json:"visit_id"`
	OrderID   *uuid.UUID `json:"order_id"`
	RequestID *uuid.UUID `json:"request_id"`
}

// guestData matches the GuestEvent schema in the contract.
type guestData struct {
	ID        int64      `json:"id"`
	Kind      string     `json:"kind"`
	At        time.Time  `json:"at"`
	OrderID   *uuid.UUID `json:"order_id"`
	RequestID *uuid.UUID `json:"request_id"`
}
