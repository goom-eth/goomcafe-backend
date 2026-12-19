package stock

// The stock part of the staff pages' night report: only what went wrong in
// a day, from what people entered (counts, waste, sold-out marks) and the
// stock levels. Quantities only. Package liveboard asks for it through
// package app.

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock/stockdb"
)

// NightIngredient matches the ManageNightStockItem schema.
type NightIngredient struct {
	IngredientID uuid.UUID `json:"ingredient_id"`
	Name         string    `json:"name"`
	NameAm       string    `json:"name_am"`
	Unit         string    `json:"unit"`
	Kind         string    `json:"kind"`
	// Its own measures, as ManageIngredient has them.
	UnitName   *string `json:"unit_name"`
	UnitNameAm *string `json:"unit_name_am"`
	Packs      []Pack  `json:"packs"`
}

// NightMissing is a count that found less than there should have been.
type NightMissing struct {
	NightIngredient
	Amount int64 `json:"amount"`
}

// NightWaste is what was thrown away, with its reason.
type NightWaste struct {
	NightIngredient
	Amount int64   `json:"amount"`
	Reason string  `json:"reason"`
	Note   *string `json:"note"`
}

// NightSoldOutDish is the dish of a sold-out mark.
type NightSoldOutDish struct {
	Name   string `json:"name"`
	NameAm string `json:"name_am"`
}

// NightSoldOut is a dish a person marked sold out while one of the
// ingredients its recipe takes was out or low.
type NightSoldOut struct {
	At         time.Time        `json:"at"`
	Item       NightSoldOutDish `json:"item"`
	Ingredient NightIngredient  `json:"ingredient"`
	Level      string           `json:"level"`
}

// NightBuy is an ingredient low or out when the day ended (now, today).
type NightBuy struct {
	NightIngredient
	Level    string   `json:"level"`
	Left     int64    `json:"left"`
	DaysLeft *float64 `json:"days_left"`
}

// NightStock matches the ManageNightStock schema.
type NightStock struct {
	Counted bool           `json:"counted"`
	Missing []NightMissing `json:"missing"`
	Waste   []NightWaste   `json:"waste"`
	SoldOut []NightSoldOut `json:"sold_out"`
	Buy     []NightBuy     `json:"buy"`
}

// standing is a cafe ingredient as a branch stood at a time: its stock then
// and the use of the useDays before.
type standing struct {
	stock    int64
	recorded bool
	use      int64
	warnAt   int64
}

// levelsAt is each cafe ingredient as the branch stood at a time.
func levelsAt(ctx context.Context, q *stockdb.Queries, branch uuid.UUID, at time.Time) (map[uuid.UUID]standing, error) {
	rows, err := q.StockLines(ctx, stockdb.StockLinesParams{
		BranchID: branch, DayFrom: at, DayTo: at, UseFrom: at.AddDate(0, 0, -useDays), UseTo: at,
	})
	if err != nil {
		return nil, err
	}
	after, err := q.StockAfter(ctx, stockdb.StockAfterParams{BranchID: branch, After: at})
	if err != nil {
		return nil, err
	}
	since := map[uuid.UUID]int64{}
	for _, a := range after {
		since[a.CafeIngredientID] = a.Amount
	}
	out := make(map[uuid.UUID]standing, len(rows))
	for _, g := range rows {
		// Recorded then: it had a movement by then.
		recorded := !g.FirstAt.After(at)
		out[g.ID] = standing{stock: g.Stock - since[g.ID], recorded: recorded, use: g.Use7, warnAt: g.WarnAt}
	}
	return out, nil
}

// NightStockOf is the stock part of a branch's night report for the day
// [from, to); until is when the day ended, or now when it has not.
func (s *Stock) NightStockOf(ctx context.Context, tx db.Tx, branch uuid.UUID, from, until time.Time) (NightStock, error) {
	q := stockdb.New(tx)
	out := NightStock{Missing: []NightMissing{}, Waste: []NightWaste{}, SoldOut: []NightSoldOut{}, Buy: []NightBuy{}}
	rows, err := q.CafeIngredients(ctx)
	if err != nil {
		return out, err
	}
	names := make(map[uuid.UUID]NightIngredient, len(rows))
	for _, r := range rows {
		nameAm := ""
		if r.NameAm != nil {
			nameAm = *r.NameAm
		}
		packs, err := packsOf(r.Packs)
		if err != nil {
			return out, err
		}
		names[r.ID] = NightIngredient{IngredientID: r.ID, Name: r.Name, NameAm: nameAm, Unit: r.Unit, Kind: r.Kind,
			UnitName: r.UnitName, UnitNameAm: r.UnitNameAm, Packs: packs}
	}
	if out.Counted, err = q.NightCounted(ctx, stockdb.NightCountedParams{BranchID: branch, FromAt: from, ToAt: until}); err != nil {
		return out, err
	}
	missing, err := q.NightMissing(ctx, stockdb.NightMissingParams{BranchID: branch, FromAt: from, ToAt: until})
	if err != nil {
		return out, err
	}
	for _, m := range missing {
		if g, ok := names[m.IngredientID]; ok {
			out.Missing = append(out.Missing, NightMissing{NightIngredient: g, Amount: m.Amount})
		}
	}
	waste, err := q.NightWaste(ctx, stockdb.NightWasteParams{BranchID: branch, FromAt: from, ToAt: until})
	if err != nil {
		return out, err
	}
	for _, w := range waste {
		g, ok := names[w.IngredientID]
		if !ok {
			continue
		}
		reason := "other"
		if w.Reason != nil {
			reason = *w.Reason
		}
		out.Waste = append(out.Waste, NightWaste{NightIngredient: g, Amount: w.Amount, Reason: reason, Note: w.Note})
	}
	marks, err := q.NightSoldOut(ctx, stockdb.NightSoldOutParams{BranchID: &branch, FromAt: from, ToAt: until})
	if err != nil {
		return out, err
	}
	for _, m := range marks {
		if len(m.Ingredients) == 0 {
			continue
		}
		then, err := levelsAt(ctx, q, branch, m.At)
		if err != nil {
			return out, err
		}
		var lines []NightSoldOut
		for _, id := range m.Ingredients {
			st, g := then[id], names[id]
			level := pageLevel(st.stock, st.recorded, st.use, st.warnAt)
			if g.Name == "" || level == nil || *level == "ok" {
				continue
			}
			lines = append(lines, NightSoldOut{At: m.At, Item: NightSoldOutDish{Name: m.Name, NameAm: m.NameAm}, Ingredient: g, Level: *level})
		}
		// Out first, then by name.
		slices.SortFunc(lines, func(a, b NightSoldOut) int {
			if a.Level != b.Level {
				if a.Level == "out" {
					return -1
				}
				return 1
			}
			return compareNames(a.Ingredient.Name, b.Ingredient.Name)
		})
		out.SoldOut = append(out.SoldOut, lines...)
	}
	closing, err := levelsAt(ctx, q, branch, until)
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		st := closing[r.ID]
		level := pageLevel(st.stock, st.recorded, st.use, st.warnAt)
		if level == nil || *level == "ok" {
			continue
		}
		out.Buy = append(out.Buy, NightBuy{NightIngredient: names[r.ID], Level: *level, Left: st.stock, DaysLeft: daysLeft(st.stock, st.use)})
	}
	slices.SortStableFunc(out.Buy, func(a, b NightBuy) int {
		if a.Level != b.Level {
			if a.Level == "out" {
				return -1
			}
			return 1
		}
		return 0
	})
	return out, nil
}

func compareNames(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
