package stock

import (
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

// This file is what a manager enters (a delivery, a real count, waste) and
// the warnings of what runs low.

// The audit action and thing of an entry, as the contract lists them.
const (
	actionStockEntered = "stock.entered"
	thingStockEntry    = "stock_entry"
)

// The limits of the contract (StockEntryCreate).
const (
	maxEntryLines  = 200
	maxEntryAmount = 100_000_000
	maxNote        = 200
)

// StockEntry matches the StockEntry schema in contract/openapi.yaml.
type StockEntry struct {
	ID          uuid.UUID       `json:"id"`
	Kind        string          `json:"kind"`
	Note        *string         `json:"note"`
	StaffID     uuid.UUID       `json:"staff_id"`
	At          time.Time       `json:"at"`
	Movements   []StockMovement `json:"movements"`
	Ingredients []Ingredient    `json:"ingredients"`
}

type entryCreate struct {
	Kind  string       `json:"kind"`
	Lines *[]entryLine `json:"lines"`
	Note  *string      `json:"note"`
}

type entryLine struct {
	IngredientID string `json:"ingredient_id"`
	Amount       *int64 `json:"amount"`
}

// enterStock saves an entry and its movements together: a delivery adds
// what arrived, waste takes off what was thrown away, and a count writes the
// difference from the stock now, 130 counted against 136 being -6, "6
// missing". A count that matches writes 0. Each ingredient is one of the
// branch's, switched on, and appears once.
func (s *Stock) enterStock(w http.ResponseWriter, r *http.Request) error {
	branch, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	var req entryCreate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	ingredients, amounts, note, err := entryOf(req)
	if err != nil {
		return err
	}

	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	at := s.clock.Now().Truncate(time.Microsecond)
	var out StockEntry
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		before, err := lock(ctx, q, ingredients)
		if err != nil {
			return err
		}
		var v valid.Fields
		for i, id := range ingredients {
			if g, ok := before[id]; !ok || g.BranchID != branch || !g.Active {
				v.Add("lines."+strconv.Itoa(i)+".ingredient_id", "not_found",
					"There is no such ingredient in this branch, or it is switched off.")
			}
		}
		if err := v.Err(); err != nil {
			return err
		}

		entry, err := q.AddEntry(ctx, stockdb.AddEntryParams{BranchID: branch, Kind: req.Kind, Note: note, StaffID: by, At: at})
		if err != nil {
			return err
		}
		moves := make([]move, len(ingredients))
		for i, id := range ingredients {
			m := move{kind: req.Kind, ingredient: id, entry: &entry.ID, note: note, amount: amounts[i]}
			switch req.Kind {
			case KindWaste:
				m.amount = -amounts[i]
			case KindCounted:
				m.counted = &amounts[i]
				m.amount = amounts[i] - before[id].Stock
			}
			moves[i] = m
		}
		// The audit entry is written before the movements: write records the
		// event, which is the last step.
		lines := make([]map[string]any, len(moves))
		for i, m := range moves {
			lines[i] = map[string]any{"ingredient_id": m.ingredient, "name": before[m.ingredient].Name, "amount": amounts[i], "movement": m.amount}
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionStockEntered,
			ThingType: thingStockEntry,
			ThingID:   entry.ID,
			BranchID:  branch,
			Details:   audit.Details{}.Change("kind", nil, entry.Kind).Change("note", nil, entry.Note).Change("lines", nil, lines),
		})
		if err != nil {
			return err
		}
		written, err := s.write(ctx, tx, before, moves, by, at)
		if err != nil {
			return err
		}

		out = StockEntry{ID: entry.ID, Kind: entry.Kind, Note: entry.Note, StaffID: entry.StaffID, At: entry.At, Movements: written,
			Ingredients: make([]Ingredient, 0, len(ingredients))}
		for _, id := range ingredients {
			g, err := q.GetIngredient(ctx, id)
			if err != nil {
				return err
			}
			out.Ingredients = append(out.Ingredients, ingredientOf(ingredientRow(g)))
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

// entryOf checks a StockEntryCreate and returns its ingredients and
// amounts, in its order, and its note.
func entryOf(req entryCreate) ([]uuid.UUID, []int64, *string, error) {
	var v valid.Fields
	low := int64(1)
	switch req.Kind {
	case "":
		v.Add("kind", "required", "This field is required.")
	case KindDelivered, KindWaste:
	case KindCounted:
		low = 0
	default:
		v.Add("kind", "invalid", `Must be "delivered", "counted" or "waste".`)
	}
	var note *string
	if req.Note != nil {
		if n := v.Text("note", *req.Note, maxNote); n != "" {
			note = &n
		}
	}
	if note == nil && (req.Kind == KindWaste || req.Note != nil) {
		v.Add("note", "required", "Say why.")
	}

	var ingredients []uuid.UUID
	var amounts []int64
	switch {
	case req.Lines == nil || len(*req.Lines) == 0:
		v.Add("lines", "required", "At least one line.")
	case len(*req.Lines) > maxEntryLines:
		v.Add("lines", "too_long", "At most "+strconv.Itoa(maxEntryLines)+" lines.")
	default:
		seen := map[uuid.UUID]bool{}
		for i, l := range *req.Lines {
			at := "lines." + strconv.Itoa(i) + "."
			g := v.ID(at+"ingredient_id", l.IngredientID, "an ingredient")
			if g != uuid.Nil {
				if seen[g] {
					v.Add(at+"ingredient_id", "duplicate", "This ingredient is already in the list.")
				}
				seen[g] = true
			}
			var amount int64
			if l.Amount == nil {
				v.Add(at+"amount", "required", "This field is required.")
			} else {
				amount = *l.Amount
				v.Range(at+"amount", amount, low, maxEntryAmount)
			}
			ingredients = append(ingredients, g)
			amounts = append(amounts, amount)
		}
	}
	if err := v.Err(); err != nil {
		return nil, nil, nil, err
	}
	return ingredients, amounts, note, nil
}

// --- Warnings --------------------------------------------------------------------

// StockWarning matches the StockWarning schema in the contract.
type StockWarning struct {
	Ingredient Ingredient         `json:"ingredient"`
	Items      []StockWarningItem `json:"items"`
}

// StockWarningItem matches the StockWarningItem schema in the contract.
type StockWarningItem struct {
	ItemID uuid.UUID `json:"item_id"`
	Name   string    `json:"name"`
	NameAm *string   `json:"name_am"`
}

// StockWarningList matches the StockWarningList schema in the contract.
type StockWarningList struct {
	Warnings []StockWarning `json:"warnings"`
}

// stockWarnings answers the branch's ingredients that are switched on and
// low, by name, each with the items of the branch's menu that use it. It
// only warns: the items can still be ordered.
func (s *Stock) stockWarnings(w http.ResponseWriter, r *http.Request) error {
	branch, err := s.branchFromPath(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	out := StockWarningList{Warnings: []StockWarning{}}
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		low, err := q.LowIngredients(ctx, branch)
		if err != nil || len(low) == 0 {
			return err
		}
		ids := make([]uuid.UUID, len(low))
		for i, g := range low {
			ids[i] = g.ID
		}
		using, err := q.ItemsUsing(ctx, ids)
		if err != nil {
			return err
		}
		items := map[uuid.UUID][]StockWarningItem{}
		for _, it := range using {
			items[it.IngredientID] = append(items[it.IngredientID], StockWarningItem{ItemID: it.ItemID, Name: it.Name, NameAm: it.NameAm})
		}
		for _, g := range low {
			out.Warnings = append(out.Warnings, StockWarning{Ingredient: ingredientOf(ingredientRow(g)), Items: orNoItems(items[g.ID])})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func orNoItems(items []StockWarningItem) []StockWarningItem {
	if items == nil {
		return []StockWarningItem{}
	}
	return items
}
