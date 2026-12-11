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

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

// This file is the stock's movements: those of the order lines, which live
// service asks for, and how an ingredient's are read.

// The kinds of movement (StockMovementKind).
const (
	KindSold      = "sold"
	KindCancelled = "cancelled"
)

// move is one movement of an order line to write.
type move struct {
	ingredient uuid.UUID
	line       uuid.UUID
	amount     int64
}

// write writes the movements in the order of their ingredients' IDs: each
// locks its ingredient, whose stock it changes, so two transactions that
// lock several wait for each other in the same order and never deadlock.
func write(ctx context.Context, q *stockdb.Queries, kind string, moves []move, by uuid.UUID, at time.Time) error {
	slices.SortFunc(moves, func(a, b move) int {
		if c := strings.Compare(a.ingredient.String(), b.ingredient.String()); c != 0 {
			return c
		}
		return strings.Compare(a.line.String(), b.line.String())
	})
	for _, m := range moves {
		err := q.AddLineMovement(ctx, stockdb.AddLineMovementParams{
			Kind: kind, Amount: m.amount, OrderItemID: m.line, StaffID: by, At: at, IngredientID: m.ingredient,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Sell takes what the lines use off the stock, in the caller's transaction:
// for each line that is confirmed, what one of it uses by its recipe now,
// with its size and options, times its quantity. by confirmed them. A line
// with no recipe takes nothing. Call it once per transaction, with every
// line it confirmed.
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
		for _, u := range uses {
			moves = append(moves, move{ingredient: u.IngredientID, line: l.ID, amount: -u.Amount * int64(l.Quantity)})
		}
	}
	return write(ctx, q, KindSold, moves, by, at)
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
	for _, t := range took {
		// t.Amount is what `from` of the line took: a whole multiple of
		// from, since each part put back was the same share of it.
		back := -t.Amount * int64(from-to) / int64(from)
		if back > 0 {
			moves = append(moves, move{ingredient: t.IngredientID, line: line, amount: back})
		}
	}
	return write(ctx, q, KindCancelled, moves, by, at)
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
