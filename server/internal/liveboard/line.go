package liveboard

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/httpx"
)

// The open line of the Live board.
//
// It follows the server's numbered events (the same that feed the waiter
// app's line) and sends, for each event of the branch, the whole things it
// touched: "table", "table_gone", "order", "order_gone", "payment",
// "record", "try" and "waiter", each read again as it is now. One event may
// touch several things, so each thing sent is numbered from the event's:
// event N sends N×1000, N×1000+1, …; and N×1000+999 means "all of event N".
// The numbers only grow; a page that saw up to some number asks for what
// came after it, and gets the rest of that event again, then the later ones.

const (
	// per is how many things one event may send.
	per = 1000
	// maxMissed is how many events a page may catch up; more, and it reads
	// everything again.
	maxMissed = 2000
)

// CodeTooOld: the events after that number are no longer kept.
const CodeTooOld apierr.Code = "too_old"

// sent is one thing sent on the line.
type sent struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	Data any    `json:"data"`
}

// position reads a number the page has: the event, and the things of it seen
// (per-1: all of them).
func position(n int64) (event int64, seen int64) { return n / per, n % per }

// last is GET /live/events/last: the number of everything so far.
func (b *Board) last(w http.ResponseWriter, r *http.Request) error {
	if _, err := b.branch(r); err != nil {
		return err
	}
	newest, err := b.hub.Newest(r.Context())
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]int64{"id": newest*per + per - 1})
}

// missed is GET /live/events/missed?after=N.
func (b *Board) missed(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil || after < 0 {
		return apierr.BadRequest("after must be the number of an event.")
	}
	list, err := b.catchUp(r.Context(), branch, after)
	if errors.Is(err, events.ErrTooOld) {
		return tooOld()
	}
	if err != nil {
		return err
	}
	if list == nil {
		list = []sent{}
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"events": list})
}

func tooOld() error {
	return apierr.Conflict(CodeTooOld, "Some events after this one are no longer kept. Read everything again.")
}

func viewer(r *http.Request, branch uuid.UUID) events.Viewer {
	a := actor.Must(r.Context())
	// The branch's events, as a manager of it sees them.
	return events.Viewer{Role: actor.RoleManager, StaffID: a.StaffID, BranchID: branch, Pages: true}
}

// catchUp is what came after `after`, as things to send.
func (b *Board) catchUp(ctx context.Context, branch uuid.UUID, after int64) ([]sent, error) {
	event, seen := position(after)
	from := event
	if seen != per-1 {
		from = event - 1
	}
	v := events.Viewer{Role: actor.RoleManager, BranchID: branch, Pages: true}
	rows, err := b.hub.Since(ctx, v, max(from, 0), maxMissed+1)
	if err != nil {
		return nil, err
	}
	if len(rows) > maxMissed {
		return nil, events.ErrTooOld
	}
	var out []sent
	for _, e := range rows {
		things, err := b.expand(ctx, branch, e)
		if err != nil {
			return nil, err
		}
		for _, t := range things {
			if t.ID > after {
				out = append(out, t)
			}
		}
	}
	return out, nil
}

// line is GET /live/events: Server-Sent Events, from Last-Event-ID (or
// ?after=), else from now.
func (b *Board) line(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	raw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if raw == "" {
		raw = r.URL.Query().Get("after")
	}
	after, err := strconv.ParseInt(raw, 10, 64)
	catchUp := err == nil && after >= 0

	// What is new is sent to the lines first, so that the catch-up below and
	// the line meet.
	if err := b.hub.Send(ctx); err != nil {
		return err
	}
	f, err := b.hub.Follow(ctx, viewer(r, branch))
	if errors.Is(err, events.ErrStopping) {
		return apierr.Unavailable("The server is stopping. Open the line again in a moment.")
	}
	if err != nil {
		return err
	}
	defer f.Leave()

	var first []sent
	upto := f.Upto
	if catchUp {
		if first, err = b.catchUp(ctx, branch, after); errors.Is(err, events.ErrTooOld) {
			return tooOld()
		} else if err != nil {
			return err
		}
		for _, t := range first {
			upto = max(upto, t.ID/per)
		}
	}

	head := w.Header()
	head.Set("Content-Type", "text/event-stream")
	head.Set("Cache-Control", "no-store")
	head.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	out := &writer{w: bufio.NewWriter(w), rc: http.NewResponseController(w)}
	out.text("retry: 3000\n\n")
	for _, t := range first {
		out.thing(t)
	}
	out.text(": ready\n\n")
	if out.flush() != nil {
		return nil
	}

	beat := time.NewTicker(f.Beat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, open := <-f.Events:
			if !open {
				return nil
			}
			for more := true; more; {
				if e.ID > upto {
					things, err := b.expand(ctx, branch, e)
					if err != nil {
						return nil
					}
					for _, t := range things {
						out.thing(t)
					}
					upto = e.ID
				}
				select {
				case e, open = <-f.Events:
					if !open {
						out.flush()
						return nil
					}
				default:
					more = false
				}
			}
		case <-beat.C:
			if b.recheck != nil && b.recheck(r) != nil {
				return nil
			}
			out.text(": ping\n\n")
		}
		if out.flush() != nil {
			return nil
		}
	}
}

type writer struct {
	w   *bufio.Writer
	rc  *http.ResponseController
	err error
}

func (o *writer) text(s string) {
	if o.err == nil {
		_, o.err = o.w.WriteString(s)
	}
}

func (o *writer) thing(t sent) {
	data, err := json.Marshal(t.Data)
	if err != nil {
		o.err = err
		return
	}
	o.text(fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", t.ID, t.Kind, data))
}

func (o *writer) flush() error {
	if o.err != nil {
		return o.err
	}
	if o.err = o.w.Flush(); o.err != nil {
		return o.err
	}
	o.err = o.rc.Flush()
	return o.err
}

// expand turns one event into the whole things it touched, read now.
func (b *Board) expand(ctx context.Context, branch uuid.UUID, e events.Raw) ([]sent, error) {
	var things []sent
	add := func(kind string, data any) { things = append(things, sent{Kind: kind, Data: data}) }
	err := b.read(ctx, branch, func(rd *reader) error {
		switch {
		case events.IsPresence(e):
			ws, err := rd.waiters(ctx, []uuid.UUID{events.WaiterOf(e)})
			if err != nil {
				return err
			}
			for _, w := range ws {
				add("waiter", w)
			}
			return nil
		case e.TableID == nil && e.VisitID == nil:
			// A change of the branch (who serves which tables, a table
			// added): every table.
			if !strings.HasPrefix(e.Kind, "tables.") && !strings.HasPrefix(e.Kind, "shift") && !strings.HasPrefix(e.Kind, "table.") {
				return nil
			}
			tables, _, err := rd.tables(ctx, nil)
			if err != nil {
				return err
			}
			for _, t := range tables {
				add("table", t)
			}
			return nil
		}

		// The table, and those it pays with.
		var tableIDs []uuid.UUID
		if e.TableID != nil {
			tableIDs = append(tableIDs, *e.TableID)
		}
		var visits []uuid.UUID
		if e.VisitID != nil {
			visits = append(visits, *e.VisitID)
			groups, err := rd.q.GroupOfVisits(ctx, visits)
			if err != nil {
				return err
			}
			var gids []uuid.UUID
			for _, g := range groups {
				gids = append(gids, g.PayGroupID)
			}
			members, err := rd.q.VisitsOfGroups(ctx, orEmpty(gids))
			if err != nil {
				return err
			}
			for _, m := range members {
				if !slices.Contains(visits, m.VisitID) {
					visits = append(visits, m.VisitID)
				}
			}
			tables, err := rd.q.VisitTables(ctx, visits)
			if err != nil {
				return err
			}
			for _, t := range tables {
				if !slices.Contains(tableIDs, t.TableID) {
					tableIDs = append(tableIDs, t.TableID)
				}
			}
		}
		if len(tableIDs) > 0 {
			tables, gone, err := rd.tables(ctx, tableIDs)
			if err != nil {
				return err
			}
			for _, t := range tables {
				add("table", t)
			}
			for _, id := range gone {
				add("table_gone", map[string]uuid.UUID{"id": id})
			}
		}

		// The orders: all of the visits' (what each was paid may change), and
		// the event's own, which may wait with no visit or have been refused.
		var ids []uuid.UUID
		if e.OrderID != nil {
			ids = append(ids, *e.OrderID)
		}
		if len(visits) > 0 || len(ids) > 0 {
			orders, err := rd.orders(ctx, false, visits, ids)
			if err != nil {
				return err
			}
			for _, o := range orders {
				add("order", o)
			}
			if e.OrderID != nil && !slices.ContainsFunc(orders, func(o Order) bool { return o.ID == *e.OrderID }) {
				add("order_gone", map[string]uuid.UUID{"id": *e.OrderID})
			}
		}

		// The money of the visits.
		if len(visits) > 0 {
			moneyKind := e.Kind == "payment.moved" || e.Kind == "visit.closed_unpaid"
			m, err := rd.money(ctx, visits, moneyKind)
			if err != nil {
				return err
			}
			for _, p := range m.Payments {
				add("payment", p)
			}
			for _, t := range m.Tries {
				add("try", t)
			}
			for _, rec := range m.Records {
				add("record", rec)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(things) > per-1 {
		things = things[:per-1]
	}
	for i := range things {
		things[i].ID = e.ID*per + int64(i)
	}
	return things, nil
}
