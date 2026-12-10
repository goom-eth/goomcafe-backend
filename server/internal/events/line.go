package events

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events/eventsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
)

// maxCatchUp is the most events a line catches up at once. A screen that
// missed more reads everything again: that is quicker for it than the events.
const maxCatchUp = 10_000

// retry tells EventSource how long to wait before it opens a dropped line
// again, in milliseconds.
const retry = 2000

// CodeTooOld refuses a waiter app's line that missed events no longer kept:
// the app reads everything again, and opens a new line without
// Last-Event-ID.
const CodeTooOld apierr.Code = "too_old"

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
// GET /events. A waiter's line is in the waiter app's words.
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

	var missed []sent
	reload := false
	if catchUp {
		missed, reload, err = h.missed(ctx, after, upto)
		if err != nil {
			return err
		}
	}
	out := &writer{w: bufio.NewWriter(w), rc: http.NewResponseController(w), viewer: v}
	if reload && out.forWaiter() {
		return apierr.Conflict(CodeTooOld, "This line missed events that are no longer kept. Read everything again.")
	}

	head := w.Header()
	head.Set("Content-Type", "text/event-stream")
	head.Set("Cache-Control", "no-store")
	// Caddy and other proxies pass the line through as it is written.
	head.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	out.text(fmt.Sprintf("retry: %d\n\n", retry))
	if reload {
		out.text("event: reload\ndata: {}\n\n")
		out.flush()
		return nil
	}
	for _, e := range missed {
		if v.sees(e) {
			out.event(e)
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
			out.text(": ping\n\n")
		}
		if out.flush() != nil {
			return nil
		}
	}
}

// missed reads the events after `after`, up to `upto`, for a line to catch
// up. It reports reload when they are no longer all kept.
func (h *Hub) missed(ctx context.Context, after, upto int64) (rows []sent, reload bool, err error) {
	if after == upto {
		return nil, false, nil
	}
	if after > upto {
		// A number this server never gave: a database restored, or reset.
		return nil, true, nil
	}
	oldest, err := h.q.Oldest(ctx)
	if err != nil {
		return nil, false, err
	}
	if oldest == 0 || after < oldest-1 {
		// The events right after `after` were deleted.
		return nil, true, nil
	}
	rows, err = h.q.Between(ctx, eventsdb.BetweenParams{After: after, Upto: upto, MaxRows: maxCatchUp + 1})
	if err != nil {
		return nil, false, err
	}
	if len(rows) > maxCatchUp {
		return nil, true, nil
	}
	return rows, false, nil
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
	w      *bufio.Writer
	rc     *http.ResponseController
	viewer Viewer
	err    error
}

// forWaiter reports whether the line is the waiter app's.
func (o *writer) forWaiter() bool {
	return o.viewer.GuestID == uuid.Nil && o.viewer.Role == actor.RoleWaiter
}

func (o *writer) text(s string) {
	if o.err == nil {
		_, o.err = o.w.WriteString(s)
	}
}

// event writes one event, with the data its screen may read.
func (o *writer) event(e sent) {
	kind := e.Kind
	var data any
	switch {
	case o.viewer.GuestID != uuid.Nil:
		data = guestData{ID: e.ID, Kind: e.Kind, At: e.At, OrderID: e.OrderID, RequestID: e.RequestID}
	case o.forWaiter():
		kind = e.WaiterKind
		d := waiterData{Kind: e.WaiterKind, TableName: e.TableName, At: e.At, Mine: o.viewer.mine(e)}
		if e.TableID != nil {
			d.TableID = e.TableID.String()
		}
		data = d
	default:
		data = staffData{
			ID: e.ID, Kind: e.Kind, At: e.At, BranchID: e.BranchID,
			TableID: e.TableID, VisitID: e.VisitID, OrderID: e.OrderID, RequestID: e.RequestID,
		}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		o.err = err
		return
	}
	o.text(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", e.ID, kind, raw))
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

// waiterData matches the WaiterEvent schema in the contract, which is the
// waiter app's. An event of the whole branch has no table: "" for both.
type waiterData struct {
	Kind      string    `json:"kind"`
	TableID   string    `json:"table_id"`
	TableName string    `json:"table_name"`
	At        time.Time `json:"at"`
	Mine      bool      `json:"mine"`
}

// guestData matches the GuestEvent schema in the contract.
type guestData struct {
	ID        int64      `json:"id"`
	Kind      string     `json:"kind"`
	At        time.Time  `json:"at"`
	OrderID   *uuid.UUID `json:"order_id"`
	RequestID *uuid.UUID `json:"request_id"`
}
