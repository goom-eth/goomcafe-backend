package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/service/servicedb"
)

// A table's shared basket (the website's handoff of 16 December 2026, C3):
//
//	POST   /api/v1/guest/basket/lines             guest  pick a dish
//	PUT    /api/v1/guest/basket/lines/{line_id}   guest  how many of a line
//	DELETE /api/v1/guest/basket/lines/{line_id}   guest  take a line out
//	POST   /api/v1/guest/basket/send              guest  send the basket as an order
//
// Every phone at the table sees the same basket (in GET /guest/visit) and
// may change it; each change is told to them all (basket.changed), never to
// a waiter. Any phone sends it, once: it sends the version it saw, and a
// basket another phone changed or sent since is refused (basket_changed).
// A basket nobody changed for an hour is empty, and so are the lines picked
// before the table's visit closed.

// The error codes of the basket. They are in the API contract.
const (
	CodeBasketChanged apierr.Code = "basket_changed"
	CodeBasketEmpty   apierr.Code = "basket_empty"
)

const (
	eventBasketChanged = "basket.changed"

	// basketIdle is how long a basket nobody changes keeps its lines.
	basketIdle = time.Hour
	// maxBasketLines is the most lines a basket holds: an order's most.
	maxBasketLines = maxLines
	// What a phone may change in a minute: picking is tapping.
	basketPerMinute = 60
	basketBurst     = 30
)

// GuestBasket is the table's shared basket.
type GuestBasket struct {
	// Version goes up with every change; a phone sends it back to send.
	Version    int64             `json:"version"`
	Lines      []GuestBasketLine `json:"lines"`
	TotalCents int64             `json:"total_cents"`
}

// GuestBasketLine is a dish picked and not sent yet. Its names and price
// are as they were when it was picked; sending prices it again.
type GuestBasketLine struct {
	ID             uuid.UUID          `json:"id"`
	ItemID         uuid.UUID          `json:"item_id"`
	SizeID         *uuid.UUID         `json:"size_id"`
	OptionIDs      []uuid.UUID        `json:"option_ids"`
	Name           string             `json:"name"`
	NameAm         *string            `json:"name_am"`
	SizeName       *string            `json:"size_name"`
	SizeNameAm     *string            `json:"size_name_am"`
	Options        []GuestOrderOption `json:"options"`
	Quantity       int32              `json:"quantity"`
	UnitPriceCents int64              `json:"unit_price_cents"`
	LineCents      int64              `json:"line_cents"`
	Note           *string            `json:"note"`
	// Mine: this phone picked it first.
	Mine bool `json:"mine"`
}

type basketQuantity struct {
	Quantity int64 `json:"quantity"`
}

type basketSend struct {
	ClientID string `json:"client_id"`
	Version  int64  `json:"version"`
}

func (s *Service) registerBasket(api *access.Router) {
	api.Post(access.Guest, "/guest/basket/lines", s.pick)
	api.Put(access.Guest, "/guest/basket/lines/{line_id}", s.setPicked)
	api.Delete(access.Guest, "/guest/basket/lines/{line_id}", s.unpick)
	api.Post(access.Guest, "/guest/basket/send", s.sendBasket)
}

// readBasket reads the table's basket as the phone sees it.
func readBasket(ctx context.Context, q *servicedb.Queries, table, phone uuid.UUID, now time.Time) (GuestBasket, error) {
	out := GuestBasket{Lines: []GuestBasketLine{}}
	v, err := q.BasketVersion(ctx, table)
	switch {
	case db.IsNoRows(err):
		return out, nil
	case err != nil:
		return out, err
	}
	out.Version = v
	rows, err := q.BasketLines(ctx, servicedb.BasketLinesParams{TableID: table, IdleBefore: now.Add(-basketIdle)})
	if err != nil {
		return out, err
	}
	for _, l := range rows {
		var options []ItemOption
		if err := json.Unmarshal(l.Options, &options); err != nil {
			return out, fmt.Errorf("service: the options of basket line %s: %w", l.ID, err)
		}
		shown := make([]GuestOrderOption, len(options))
		for i, o := range options {
			shown[i] = GuestOrderOption{Name: o.Name, NameAm: o.NameAm, ExtraPriceCents: o.ExtraPriceCents}
		}
		ids := l.OptionIds
		if ids == nil {
			ids = []uuid.UUID{}
		}
		line := GuestBasketLine{
			ID: l.ID, ItemID: l.ItemID, SizeID: l.SizeID, OptionIDs: ids, Name: l.Name, NameAm: l.NameAm,
			SizeName: l.SizeName, SizeNameAm: l.SizeNameAm, Options: shown, Quantity: l.Quantity,
			UnitPriceCents: l.UnitPriceCents, LineCents: l.UnitPriceCents * int64(l.Quantity), Note: l.Note,
			Mine: l.AddedBy == phone,
		}
		out.TotalCents += line.LineCents
		out.Lines = append(out.Lines, line)
	}
	return out, nil
}

// changeBasket runs change on the table's basket, locked and with its old
// lines gone, then tells every phone at the table, and answers the basket.
func (s *Service) changeBasket(w http.ResponseWriter, r *http.Request, change func(q *servicedb.Queries, g actor.Guest, now time.Time) error) error {
	ctx := r.Context()
	g := actor.MustGuest(ctx)
	if wait, ok := s.perBasket.Allow(g.PhoneID.String()); !ok {
		return apierr.RateLimited(wait)
	}
	var out GuestBasket
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		if _, err := q.LockTable(ctx, g.TableID); err != nil {
			return err
		}
		now := s.now()
		if err := q.ForgetOldBasketLines(ctx, servicedb.ForgetOldBasketLinesParams{TableID: g.TableID, IdleBefore: now.Add(-basketIdle)}); err != nil {
			return err
		}
		// The basket exists, at its next version, before its lines change.
		if _, err := q.TouchBasket(ctx, servicedb.TouchBasketParams{TableID: g.TableID, BranchID: g.BranchID, Now: now}); err != nil {
			return err
		}
		if err := change(q, g, now); err != nil {
			return err
		}
		e, err := s.basketEvent(ctx, q, g)
		if err != nil {
			return err
		}
		if err := s.record(ctx, tx, e); err != nil {
			return err
		}
		out, err = readBasket(ctx, q, g.TableID, g.PhoneID, now)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// basketEvent tells every phone at the table that its basket changed. The
// waiters, the managers and the owner never see it (events.GuestsOnly).
func (s *Service) basketEvent(ctx context.Context, q *servicedb.Queries, g actor.Guest) (events.Event, error) {
	phones, err := q.TablePhones(ctx, servicedb.TablePhonesParams{TableID: g.TableID, Since: s.now().Add(-codeLasts)})
	if err != nil {
		return events.Event{}, err
	}
	if !slices.Contains(phones, g.PhoneID) {
		phones = append(phones, g.PhoneID)
	}
	return events.Event{Kind: eventBasketChanged, BranchID: g.BranchID, TableID: g.TableID, To: events.Audience{Guests: phones}}, nil
}

// pick adds a dish to the basket. The same dish, size, options and note as
// a line already there adds to that line.
func (s *Service) pick(w http.ResponseWriter, r *http.Request) error {
	var body lineBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	_, lines, err := orderBody{ClientID: uuid.NewString(), Items: []lineBody{body}}.read()
	if err != nil {
		return renameFields(err)
	}
	l := lines[0]
	slices.SortFunc(l.options, func(a, b uuid.UUID) int { return compareIDs(a, b) })
	return s.changeBasket(w, r, func(q *servicedb.Queries, g actor.Guest, now time.Time) error {
		ctx := r.Context()
		// Checked against the menu now, as an order is: an item sold out
		// cannot be picked.
		items, err := price(ctx, q, g.BranchID, []line{l})
		if err != nil {
			return renameFields(err)
		}
		it := items[0]
		same, err := q.SameBasketLine(ctx, servicedb.SameBasketLineParams{
			TableID: g.TableID, ItemID: l.item, SizeID: l.size, OptionIds: orEmptyIDs(l.options), Note: l.note,
		})
		switch {
		case err == nil:
			_, err = q.SetBasketQuantity(ctx, servicedb.SetBasketQuantityParams{
				Quantity: min(same.Quantity+l.quantity, maxQuantity), ID: same.ID, TableID: g.TableID,
			})
			return err
		case !db.IsNoRows(err):
			return err
		}
		lines, err := q.BasketLines(ctx, servicedb.BasketLinesParams{TableID: g.TableID, IdleBefore: now.Add(-basketIdle)})
		if err != nil {
			return err
		}
		if len(lines) >= maxBasketLines {
			var v valid.Fields
			v.Add("item_id", "too_long", fmt.Sprintf("A basket holds at most %d lines.", maxBasketLines))
			return v.Err()
		}
		return q.AddBasketLine(ctx, servicedb.AddBasketLineParams{
			TableID: g.TableID, ItemID: it.ItemID, SizeID: it.SizeID, OptionIds: orEmptyIDs(l.options), Note: it.Note,
			Quantity: l.quantity, Name: it.Name, NameAm: it.NameAm, SizeName: it.SizeName, SizeNameAm: it.SizeNameAm,
			Options: it.Options, UnitPriceCents: it.UnitPriceCents, AddedBy: g.PhoneID, AddedAt: now,
		})
	})
}

// setPicked changes how many of a line the basket holds.
func (s *Service) setPicked(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "line_id")
	if err != nil {
		return err
	}
	var body basketQuantity
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	v.Range("quantity", body.Quantity, 1, maxQuantity)
	if err := v.Err(); err != nil {
		return err
	}
	return s.changeBasket(w, r, func(q *servicedb.Queries, g actor.Guest, _ time.Time) error {
		n, err := q.SetBasketQuantity(r.Context(), servicedb.SetBasketQuantityParams{Quantity: int32(body.Quantity), ID: id, TableID: g.TableID})
		if err == nil && n == 0 {
			return noSuchLine()
		}
		return err
	})
}

// unpick takes a line out of the basket.
func (s *Service) unpick(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "line_id")
	if err != nil {
		return err
	}
	return s.changeBasket(w, r, func(q *servicedb.Queries, g actor.Guest, _ time.Time) error {
		n, err := q.RemoveBasketLine(r.Context(), servicedb.RemoveBasketLineParams{ID: id, TableID: g.TableID})
		if err == nil && n == 0 {
			return noSuchLine()
		}
		return err
	})
}

// sendBasket sends the whole basket as one order of the phone's, and
// empties it for every phone. The phone sends the version it saw: a basket
// changed or sent since is refused, so that it is ordered once. The same
// client ID again answers the order it made.
func (s *Service) sendBasket(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	g := actor.MustGuest(ctx)
	var body basketSend
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	client := v.ID("client_id", body.ClientID, "an order, made by the phone")
	if err := v.Err(); err != nil {
		return err
	}

	status := http.StatusCreated
	var out GuestOrder
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		if _, err := q.LockTable(ctx, g.TableID); err != nil {
			return err
		}
		if found, err := s.sentBefore(ctx, q, g, client, &out); found || err != nil {
			status = http.StatusOK
			return err
		}
		now := s.now()
		basket, err := readBasket(ctx, q, g.TableID, g.PhoneID, now)
		if err != nil {
			return err
		}
		if basket.Version != body.Version {
			return apierr.Conflict(CodeBasketChanged, "Another phone changed or sent the basket. Look at it again.").
				WithDetails(map[string]any{"version": basket.Version})
		}
		if len(basket.Lines) == 0 {
			return apierr.Conflict(CodeBasketEmpty, "The basket is empty.")
		}
		lines := make([]line, len(basket.Lines))
		for i, l := range basket.Lines {
			lines[i] = line{item: l.ItemID, size: l.SizeID, options: l.OptionIDs, quantity: l.Quantity, note: l.Note}
		}
		if status, err = s.placeGuestOrder(ctx, tx, q, g, client, lines, &out); err != nil {
			return err
		}
		if err := q.EmptyBasket(ctx, g.TableID); err != nil {
			return err
		}
		if _, err := q.TouchBasket(ctx, servicedb.TouchBasketParams{TableID: g.TableID, BranchID: g.BranchID, Now: now}); err != nil {
			return err
		}
		e, err := s.basketEvent(ctx, q, g)
		if err != nil {
			return err
		}
		return s.record(ctx, tx, e)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, status, out)
}

func noSuchLine() error {
	return apierr.NotFound("The basket has no such line: another phone may have taken it out.")
}

// renameFields gives an order's field errors ("items.0.size_id") the names
// of a basket line's body ("size_id").
func renameFields(err error) error {
	var e *apierr.Error
	if !errors.As(err, &e) || len(e.Fields) == 0 {
		return err
	}
	fields := make([]apierr.Field, len(e.Fields))
	for i, f := range e.Fields {
		f.Field = trimPrefix(f.Field, "items.0.")
		fields[i] = f
	}
	return apierr.Validation(fields...)
}

func trimPrefix(s, prefix string) string {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):]
	}
	return s
}

func compareIDs(a, b uuid.UUID) int {
	for i := range a {
		if a[i] != b[i] {
			return int(a[i]) - int(b[i])
		}
	}
	return 0
}

func orEmptyIDs(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}
