package buzz

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/buzz/buzzdb"
	"goomcafe.et/server/internal/platform/db"
)

const (
	// RunEvery is how often a job runs Run: a buzz that is due goes out
	// within it.
	RunEvery = 2 * time.Second
	// readMax is the most events one run reads.
	readMax = 500
	// minute is the time in which a person gets one buzz at most.
	minute = time.Minute
	// tooOld is the age at which a buzz whose turn comes is no longer sent:
	// the relay or the server was down, and the moment has passed.
	tooOld = 2 * time.Minute
	// sendTimeout is how long the relay has to take one buzz.
	sendTimeout = 5 * time.Second
	// keep is how long a buzz is kept after it is made.
	keep = 24 * time.Hour
)

// Run reads the new events into buzzes, then sends those that are due.
func (b *Buzzes) Run(ctx context.Context) error {
	if err := b.read(ctx); err != nil {
		return fmt.Errorf("buzz: read the events: %w", err)
	}
	if err := b.send(ctx); err != nil {
		return fmt.Errorf("buzz: send: %w", err)
	}
	if err := b.clear(ctx); err != nil {
		return fmt.Errorf("buzz: take away what is done: %w", err)
	}
	return nil
}

// --- Deciding ---------------------------------------------------------------------

// read turns the events after the cursor into buzzes, and moves the cursor
// past them, in one transaction.
func (b *Buzzes) read(ctx context.Context) error {
	return b.db.InTx(ctx, func(tx db.Tx) error {
		q := buzzdb.New(tx)
		after, err := q.LockCursor(ctx)
		if err != nil {
			return err
		}
		list, err := q.EventsAfter(ctx, buzzdb.EventsAfterParams{After: after, Max: readMax})
		if err != nil || len(list) == 0 {
			return err
		}
		for _, e := range list {
			if err := decide(ctx, q, e); err != nil {
				return err
			}
		}
		return q.MoveCursor(ctx, list[len(list)-1].ID)
	})
}

// level is how much a buzz matters.
type level int

const (
	levelAll       level = iota // only for the setting all
	levelImportant              // for all and important
	levelEveryone               // every waiter, whatever the setting
)

// buzzes reports whether a person with the setting gets a buzz of the level.
func (l level) buzzes(setting string) bool {
	switch l {
	case levelEveryone:
		return true
	case levelImportant:
		return setting != settingSilent
	default:
		return setting == settingAll
	}
}

// buzzFor is the buzz an event makes, if it makes one: its text and level.
func buzzFor(e buzzdb.EventsAfterRow) (string, level, bool) {
	if e.TableNumber == nil {
		return "", 0, false
	}
	table := fmt.Sprintf("Table %d: ", *e.TableNumber)
	kind := ""
	if e.RequestKind != nil {
		kind = *e.RequestKind
	}
	switch {
	case e.Kind == "order.sent" && e.VisitID == nil:
		return table + "new order", levelImportant, true
	case e.Kind == "order.sent":
		return table + "new order", levelAll, true
	case e.Kind == "request.opened" && kind == "bill":
		return table + "bill please", levelImportant, true
	case e.Kind == "request.opened" && kind == "call":
		return table + "calling", levelAll, true
	case e.Kind == "request.tapped" && kind == "order":
		return table + "order waiting", levelAll, true
	case e.Kind == "request.tapped":
		return table + "calling again", levelAll, true
	case e.Kind == "request.alert":
		return table + "third call", levelEveryone, true
	}
	return "", 0, false
}

// person is someone a buzz may go to, with their setting.
type person struct {
	id      uuid.UUID
	setting string
}

// decide makes the buzzes of one event.
func decide(ctx context.Context, q *buzzdb.Queries, e buzzdb.EventsAfterRow) error {
	text, lvl, ok := buzzFor(e)
	if !ok {
		return nil
	}
	var to []person
	if lvl == levelEveryone || e.WaiterID == nil {
		rows, err := q.BranchWaiters(ctx, e.BranchID)
		if err != nil {
			return err
		}
		for _, r := range rows {
			to = append(to, person{r.ID, r.Setting})
		}
	} else {
		r, err := q.WaiterSetting(ctx, *e.WaiterID)
		if db.IsNoRows(err) {
			return nil // switched off since, or off shift
		}
		if err != nil {
			return err
		}
		to = append(to, person{r.ID, r.Setting})
	}
	for _, p := range to {
		if !lvl.buzzes(p.setting) {
			continue
		}
		if err := q.AddBuzz(ctx, buzzdb.AddBuzzParams{
			StaffID: p.id, EventID: e.ID, Text: text, At: e.At, RequestID: e.RequestID, TableID: e.TableID, Kind: &e.WaiterKind,
		}); err != nil {
			return err
		}
	}
	return nil
}

// --- Sending -----------------------------------------------------------------------

// send sends each person's buzzes that are due: all of a person's waiting
// buzzes, as one, once a minute has passed since their last.
func (b *Buzzes) send(ctx context.Context) error {
	now := b.clock.Now()
	return b.db.InTx(ctx, func(tx db.Tx) error {
		q := buzzdb.New(tx)
		waiting, err := q.WaitingBuzzes(ctx)
		if err != nil {
			return err
		}
		for start := 0; start < len(waiting); {
			end := start
			for end < len(waiting) && waiting[end].StaffID == waiting[start].StaffID {
				end++
			}
			if err := b.sendTo(ctx, q, waiting[start:end], now); err != nil {
				return err
			}
			start = end
		}
		_, err = q.DeleteOld(ctx, now.Add(-keep))
		return err
	})
}

// sendTo sends one person's waiting buzzes, if their minute is over.
func (b *Buzzes) sendTo(ctx context.Context, q *buzzdb.Queries, list []buzzdb.WaitingBuzzesRow, now time.Time) error {
	staff := list[0].StaffID
	if now.Before(list[0].LastSent.Add(minute)) {
		return nil
	}
	var late, done, due []int64
	var waiting []buzzdb.WaitingBuzzesRow
	for _, w := range list {
		if w.Done {
			done = append(done, w.ID)
			continue
		}
		if now.Sub(w.At) > tooOld {
			late = append(late, w.ID)
			continue
		}
		due = append(due, w.ID)
		waiting = append(waiting, w)
	}
	if len(done) > 0 {
		if err := q.Done(ctx, buzzdb.DoneParams{SentAt: now, Outcome: "done", Ids: done}); err != nil {
			return err
		}
	}
	if len(late) > 0 {
		b.log.LogAttrs(ctx, slog.LevelWarn, "buzzes too old to send",
			slog.String("staff_id", staff.String()), slog.Int("buzzes", len(late)))
		if err := q.Done(ctx, buzzdb.DoneParams{SentAt: now, Outcome: "late", Ids: late}); err != nil {
			return err
		}
	}
	if len(due) == 0 {
		return nil
	}
	outcome, err := b.deliver(ctx, q, staff, waiting)
	if err != nil {
		return err
	}
	return q.Done(ctx, buzzdb.DoneParams{SentAt: now, Outcome: outcome, Ids: due})
}

// Data is what a buzz tells the app, besides its text, so that the app shows
// it as it shows the same event from its open line (GOO-39, 13 Dec 2026):
// in the waiter's language, under the app's own sound, and opening the table
// when tapped. All of it is the event's that the open line sends too:
//
//	event_id    the event's number, as the open line's id: the app shows an
//	            event once, whichever way it came first
//	kind        new_order, extra_order, called, bill_please or all_waiters
//	table_id    the table, and its name ("T7")
//	table_name
//	count       how many buzzes this one is, after a minute's wait ("3 new
//	            things"); the rest are of the last one
//	quiet       "1" when it comes with another of the same minute, which made
//	            the sound
//
// An app that takes buzzes away gets one for each table, with count 1, so that
// each can go when its own table is done; and then:
//
//	kind        done: nothing the person was buzzed for at the table is left
//	left        what is left instead, when something is: the kind to show
//
// No names and no amounts. Nil when the event is no longer kept, or is one
// the open line does not buzz for: the app shows the text.
func Data(w buzzdb.WaitingBuzzesRow, count int) map[string]string {
	if w.WaiterKind == nil || *w.WaiterKind == "changed" || w.TableID == nil || w.TableName == nil {
		return nil
	}
	return map[string]string{
		"event_id":   strconv.FormatInt(w.EventID, 10),
		"kind":       *w.WaiterKind,
		"table_id":   w.TableID.String(),
		"table_name": *w.TableName,
		"count":      strconv.Itoa(count),
	}
}

// deliver sends a person's waiting buzzes to their phone, and returns the
// outcome: one for all of them, or, for an app that takes them away again, one
// for each table, the last one's. Only a database error is an error: a relay
// that fails is an outcome, logged.
func (b *Buzzes) deliver(ctx context.Context, q *buzzdb.Queries, staff uuid.UUID, list []buzzdb.WaitingBuzzesRow) (string, error) {
	phone, err := q.PushToken(ctx, staff)
	if db.IsNoRows(err) {
		return "no_phone", nil
	}
	if err != nil {
		return "", err
	}
	last := list[len(list)-1]
	if !phone.Clears {
		text := last.Text
		if len(list) > 1 {
			text = fmt.Sprintf("%d new things", len(list))
		}
		return b.push(ctx, q, staff, phone.Token, text, Data(last, len(list)), len(list))
	}
	outcome := "failed"
	for i, w := range eachTable(list) {
		data := Data(w, 1)
		if i > 0 && data != nil {
			data["quiet"] = "1"
		}
		got, err := b.push(ctx, q, staff, phone.Token, w.Text, data, 1)
		if err != nil {
			return "", err
		}
		if got != "sent" {
			return got, nil
		}
		outcome = got
	}
	return outcome, nil
}

// eachTable is the last buzz of each table, the latest table first: that one
// makes the sound.
func eachTable(list []buzzdb.WaitingBuzzesRow) []buzzdb.WaitingBuzzesRow {
	var out []buzzdb.WaitingBuzzesRow
	seen := map[uuid.UUID]bool{}
	for i := len(list) - 1; i >= 0; i-- {
		w := list[i]
		if w.TableID != nil {
			if seen[*w.TableID] {
				continue
			}
			seen[*w.TableID] = true
		}
		out = append(out, w)
	}
	return out
}

// push hands one message for a phone to the relay, and returns the outcome.
func (b *Buzzes) push(ctx context.Context, q *buzzdb.Queries, staff uuid.UUID, token, text string, data map[string]string, buzzes int) (string, error) {
	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	err := b.sender.Send(sendCtx, token, text, data)
	switch {
	case err == nil:
		return "sent", nil
	case errors.Is(err, ErrTokenGone):
		// Not sent again to a token Google has dropped: the phone has none
		// until the app gives a new one.
		if err := q.DropPushToken(ctx, token); err != nil {
			return "", err
		}
		b.log.LogAttrs(ctx, slog.LevelWarn, "a phone's token is no longer valid: dropped until the app gives a new one",
			slog.String("staff_id", staff.String()))
	default:
		b.log.LogAttrs(ctx, slog.LevelError, "a buzz failed",
			slog.String("staff_id", staff.String()), slog.Int("buzzes", buzzes), slog.String("error", err.Error()))
	}
	return "failed", nil
}

// --- Taking away ----------------------------------------------------------------------

// clear takes the buzzes whose request is over off the phones: one "done" for
// each person and table, with what is left there. It is told once, whatever
// the relay says: the app also looks for itself whenever it is open.
func (b *Buzzes) clear(ctx context.Context) error {
	now := b.clock.Now()
	return b.db.InTx(ctx, func(tx db.Tx) error {
		q := buzzdb.New(tx)
		list, err := q.DoneBuzzes(ctx)
		if err != nil || len(list) == 0 {
			return err
		}
		ids := make([]int64, len(list))
		for i, d := range list {
			ids[i] = d.ID
		}
		if err := q.Cleared(ctx, buzzdb.ClearedParams{At: now, Ids: ids}); err != nil {
			return err
		}
		for i, d := range list {
			if i > 0 && list[i-1].StaffID == d.StaffID && list[i-1].TableID == d.TableID {
				continue
			}
			phone, err := q.PushToken(ctx, d.StaffID)
			if db.IsNoRows(err) || err == nil && !phone.Clears {
				continue
			}
			if err != nil {
				return err
			}
			data := map[string]string{"kind": "done", "table_id": d.TableID.String(), "table_name": d.TableName}
			left, err := q.StillWaiting(ctx, buzzdb.StillWaitingParams{StaffID: d.StaffID, TableID: d.TableID})
			switch {
			case err == nil && left != "" && left != "changed":
				data["left"] = left
			case err != nil && !db.IsNoRows(err):
				return err
			}
			if _, err := b.push(ctx, q, d.StaffID, phone.Token, "done", data, 1); err != nil {
				return err
			}
		}
		return nil
	})
}
