package stock

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

// This file is the stock's movements: how they are written, those of the
// order lines, which live service asks for, and how an ingredient's are
// read.

// The kinds of movement (StockMovementKind).
const (
	KindSold      = "sold"
	KindCancelled = "cancelled"
	KindDelivered = "delivered"
	KindCounted   = "counted"
	KindWaste     = "waste"
	// The staff pages' (migration 00039): a use written down by hand, and
	// the three steps of a transfer to another branch.
	KindUsed     = "used"
	KindSent     = "sent"
	KindReceived = "received"
	KindReturned = "returned"
)

// eventLow is the event when a movement brings an ingredient to its warning
// level or below. It goes to the branch's managers and the owner.
const eventLow = "stock.low"

// move is one movement to write.
type move struct {
	kind       string
	ingredient uuid.UUID
	amount     int64
	line       *uuid.UUID // sold and cancelled
	entry      *uuid.UUID // delivered, counted, waste and used
	transfer   *uuid.UUID // sent, received and returned
	portions   *int32     // sold and cancelled: how many of the item
	counted    *int64
	note       *string
}

// locked is ingredients, locked, as they were before the transaction's
// movements.
type locked map[uuid.UUID]stockdb.LockIngredientsRow

// lock locks the ingredients, in the order of their IDs. Every transaction
// that writes movements locks them so, before it writes any, and before it
// records an event: two at once wait for each other in the same order, and
// never deadlock.
func lock(ctx context.Context, q *stockdb.Queries, ids []uuid.UUID) (locked, error) {
	rows, err := q.LockIngredients(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := locked{}
	for _, g := range rows {
		out[g.ID] = g
	}
	return out, nil
}

// ingredientsOf is the ingredients the movements change, each once.
func ingredientsOf(moves []move) []uuid.UUID {
	var ids []uuid.UUID
	for _, m := range moves {
		if !slices.Contains(ids, m.ingredient) {
			ids = append(ids, m.ingredient)
		}
	}
	return ids
}

// write writes the movements, in their order, of ingredients the caller
// locked. When they bring an ingredient that is switched on from above its
// warning level to it or below, the branch's managers are told (stock.low):
// once for the branch, as the last step, since the screens read every
// warning again.
func (s *Stock) write(ctx context.Context, tx db.Tx, before locked, moves []move, by uuid.UUID, at time.Time) ([]StockMovement, error) {
	q := stockdb.New(tx)
	out := make([]StockMovement, 0, len(moves))
	after := map[uuid.UUID]int64{}
	for _, m := range moves {
		row, err := q.AddMovement(ctx, stockdb.AddMovementParams{
			Kind: m.kind, Amount: m.amount, Counted: m.counted, OrderItemID: m.line, EntryID: m.entry, Note: m.note,
			StaffID: by, At: at, IngredientID: m.ingredient, TransferID: m.transfer, Portions: m.portions,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, StockMovement(row))
		if _, ok := after[m.ingredient]; !ok {
			after[m.ingredient] = before[m.ingredient].Stock
		}
		after[m.ingredient] += m.amount
	}
	var low []uuid.UUID
	for id, stock := range after {
		g := before[id]
		if g.Active && g.Stock > g.WarnAt && stock <= g.WarnAt && !slices.Contains(low, g.BranchID) {
			low = append(low, g.BranchID)
		}
	}
	slices.SortFunc(low, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	for _, branch := range low {
		if err := s.events.Record(ctx, tx, events.Event{Kind: eventLow, BranchID: branch}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// sold and cancelled write the movements of order lines: they lock the
// ingredients first.
func (s *Stock) lines(ctx context.Context, tx db.Tx, moves []move, by uuid.UUID, at time.Time) error {
	if len(moves) == 0 {
		return nil
	}
	before, err := lock(ctx, stockdb.New(tx), ingredientsOf(moves))
	if err != nil {
		return err
	}
	_, err = s.write(ctx, tx, before, moves, by, at)
	return err
}

// Sell takes what the lines use off the stock, in the caller's transaction:
// for each line that is confirmed, what one of it uses by its recipe now,
// with its size and options, times its quantity. by confirmed them. A line
// with no recipe takes nothing. Call it once per transaction, with every
// line it confirmed, and before the transaction records any event.
func (s *Stock) Sell(ctx context.Context, tx db.Tx, lines []uuid.UUID, by uuid.UUID, at time.Time) error {
	if len(lines) == 0 {
		return nil
	}
	q := stockdb.New(tx)
	rows, err := q.ConfirmedLines(ctx, lines)
	if err != nil {
		return err
	}
	var moves []move
	for _, l := range rows {
		options, err := optionsOf(l.Options)
		if err != nil {
			return fmt.Errorf("stock: the options of line %s: %w", l.ID, err)
		}
		uses, err := s.Uses(ctx, tx, l.ItemID, l.SizeID, options)
		if err != nil {
			return err
		}
		portions := l.Quantity
		for _, u := range uses {
			moves = append(moves, move{kind: KindSold, ingredient: u.IngredientID, line: &l.ID, amount: -u.Amount * int64(l.Quantity),
				portions: &portions})
		}
	}
	return s.lines(ctx, tx, moves, by, at)
}

// optionsOf reads the option IDs from an order line's options, as live
// service keeps them: [{"option_id": …, "name": …}, …].
func optionsOf(raw []byte) ([]uuid.UUID, error) {
	var chosen []struct {
		OptionID uuid.UUID `json:"option_id"`
	}
	if err := json.Unmarshal(raw, &chosen); err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(chosen))
	for _, o := range chosen {
		ids = append(ids, o.OptionID)
	}
	return ids, nil
}

// PutBack puts back, in the caller's transaction, what the part of a line
// that is cancelled took: the line goes from quantity from to quantity to
// (0 when it is cancelled whole). It puts back exactly what was taken for
// it, whatever the recipe says by then: of what the line took and has not
// put back yet, the share of from that is no longer sold. by cancelled it.
// Call it before the transaction records any event.
func (s *Stock) PutBack(ctx context.Context, tx db.Tx, line uuid.UUID, from, to int32, by uuid.UUID, at time.Time) error {
	if from <= 0 || to < 0 || to >= from {
		return nil
	}
	q := stockdb.New(tx)
	took, err := q.LineTook(ctx, &line)
	if err != nil {
		return err
	}
	moves := make([]move, 0, len(took))
	portions := from - to
	for _, t := range took {
		// t.Amount is what `from` of the line took: a whole multiple of
		// from, since each part put back was the same share of it.
		back := -t.Amount * int64(from-to) / int64(from)
		if back > 0 {
			moves = append(moves, move{kind: KindCancelled, ingredient: t.IngredientID, line: &line, amount: back, portions: &portions})
		}
	}
	return s.lines(ctx, tx, moves, by, at)
}

// --- Reading an ingredient's movements ---------------------------------------------

// The pages of movements, as the audit log's (AuditLimit).
const (
	defaultPage = 50
	maxPage     = 200
)

// StockMovement matches the StockMovement schema in contract/openapi.yaml.
type StockMovement struct {
	ID           uuid.UUID  `json:"id"`
	IngredientID uuid.UUID  `json:"ingredient_id"`
	Kind         string     `json:"kind"`
	Amount       int64      `json:"amount"`
	Counted      *int64     `json:"counted"`
	OrderItemID  *uuid.UUID `json:"order_item_id"`
	EntryID      *uuid.UUID `json:"entry_id"`
	Note         *string    `json:"note"`
	StaffID      uuid.UUID  `json:"staff_id"`
	At           time.Time  `json:"at"`
}

// StockMovementList matches the StockMovementList schema in the contract.
type StockMovementList struct {
	Movements []StockMovement `json:"movements"`
	Next      *string         `json:"next"`
}

// listMovements answers one page of an ingredient's movements, newest
// first.
func (s *Stock) listMovements(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "ingredient_id")
	if err != nil {
		return err
	}
	before, limit, err := pageOf(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	branch, err := s.q.IngredientBranch(ctx, id)
	if db.IsNoRows(err) {
		return apierr.NotFound("There is no such ingredient.")
	}
	if err != nil {
		return err
	}
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	rows, err := s.q.IngredientMovements(ctx, stockdb.IngredientMovementsParams{IngredientID: id, Before: before, MaxRows: limit + 1})
	if err != nil {
		return err
	}
	page := StockMovementList{Movements: make([]StockMovement, 0, min(len(rows), int(limit)))}
	for i, m := range rows {
		if i == int(limit) {
			next := cursor(*rows[i-1].Seq)
			page.Next = &next
			break
		}
		page.Movements = append(page.Movements, StockMovement{
			ID: m.ID, IngredientID: m.IngredientID, Kind: m.Kind, Amount: m.Amount, Counted: m.Counted,
			OrderItemID: m.OrderItemID, EntryID: m.EntryID, Note: m.Note, StaffID: m.StaffID, At: m.At,
		})
	}
	return httpx.JSON(w, http.StatusOK, page)
}

// pageOf reads "before" and "limit" from the query. Left out, they mean the
// newest movements and defaultPage of them.
func pageOf(r *http.Request) (before int64, limit int32, err error) {
	var v valid.Fields
	query := r.URL.Query()
	limit = defaultPage
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || n < 1 || n > maxPage {
			v.Add("limit", "out_of_range", "Must be a whole number from 1 to 200.")
		}
		limit = int32(n)
	}
	before = math.MaxInt64
	if raw := query.Get("before"); raw != "" {
		seq, ok := parseCursor(raw)
		if !ok {
			v.Add("before", "invalid", `Send back the "next" of the page before, as it came.`)
		}
		before = seq
	}
	return before, limit, v.Err()
}

// A cursor is the number of the last movement of a page, wrapped so that
// screens treat it as the opaque text the contract says it is.
const cursorPrefix = "m1."

func cursor(seq int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(cursorPrefix + strconv.FormatInt(seq, 10)))
}

func parseCursor(s string) (int64, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(raw) <= len(cursorPrefix) || string(raw[:len(cursorPrefix)]) != cursorPrefix {
		return 0, false
	}
	seq, err := strconv.ParseInt(string(raw[len(cursorPrefix):]), 10, 64)
	if err != nil || seq < 1 {
		return 0, false
	}
	return seq, true
}
