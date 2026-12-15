package stock

// The stock as the staff pages show it (docs/WEB-MENU-STOCK.md, stages 3
// and 4). Quantities only: there is no money in stock.
//
//	GET    /api/v1/manage/stock                                                   owner    every branch's stock
//	GET    /api/v1/manage/branches/{branch_id}/stock                              manager  a branch's stock, a day's use and history
//	POST   /api/v1/manage/branches/{branch_id}/stock/moves                        manager  a delivery, a count, a use or waste of one ingredient
//	POST   /api/v1/manage/branches/{branch_id}/stock/deliveries                   manager  a delivery of several, with its day and supplier
//	POST   /api/v1/manage/branches/{branch_id}/stock/counts                       manager  what is really there, for several
//	POST   /api/v1/manage/branches/{branch_id}/stock/transfers                    manager  send some to another branch
//	POST   /api/v1/manage/branches/{branch_id}/stock/transfers/{transfer_id}/receive  manager  it arrived
//	DELETE /api/v1/manage/branches/{branch_id}/stock/transfers/{transfer_id}      manager  take back what was sent and not received
//
// Every ingredient of the cafe is listed for every branch: one the branch
// never recorded has no quantity (unknown, not zero). Out is at zero or
// below; low is when what is left lasts less than 2 days of the last 7
// days' use (orders and uses written down by hand). Days are the cafe's,
// midnight to midnight.

import (
	"context"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

// The error code of a transfer already received or taken back.
const (
	CodeTransferDone apierr.Code = "transfer_done"
	// CodeNotEnough refuses taking off more than a branch has: what is
	// there is counted first.
	CodeNotEnough apierr.Code = "not_enough"
)

func notEnough() error {
	return apierr.Conflict(CodeNotEnough, "There is not that much in stock. Count it first.")
}

const (
	actionTransferSent     = "stock_transfer.sent"
	actionTransferReceived = "stock_transfer.received"
	actionTransferReturned = "stock_transfer.returned"
	thingTransfer          = "stock_transfer"
)

// The limits of the contract.
const (
	maxStockAmount = 100_000_000
	maxStockLines  = 100
	historyDays    = 30 // the moves sent with a day: the 30 days that end with it
	useDays        = 7  // the use Low is worked out from
	lowDays        = 2
	daysBack       = 400 // the oldest day the stock page asks for
	deliveryBack   = 30  // a delivery is of today or up to 30 days back
)

var wasteReasons = map[string]bool{"spoiled": true, "expired": true, "dropped": true, "other": true}

// ManageStockLine matches the ManageStockLine schema.
type ManageStockLine struct {
	IngredientID uuid.UUID `json:"ingredient_id"`
	Quantity     *int64    `json:"quantity"`
	Level        *string   `json:"level"`
	Used         int64     `json:"used"`
}

// ManageDishUse matches the ManageDishUse schema.
type ManageDishUse struct {
	IngredientID uuid.UUID `json:"ingredient_id"`
	DishID       uuid.UUID `json:"dish_id"`
	Name         string    `json:"name"`
	NameAm       string    `json:"name_am"`
	Portions     int64     `json:"portions"`
	Amount       int64     `json:"amount"`
	OrderCodes   []string  `json:"order_codes"`
}

// ManageStockMoveOrder and ManageStockMoveDish are a sold or cancelled
// move's order and dish.
type ManageStockMoveOrder struct {
	ID   uuid.UUID `json:"id"`
	Code string    `json:"code"`
}

type ManageStockMoveDish struct {
	ID       uuid.UUID `json:"id"`
	Name     string    `json:"name"`
	NameAm   string    `json:"name_am"`
	Portions int32     `json:"portions"`
}

// ManageStockMove matches the ManageStockMove schema.
type ManageStockMove struct {
	ID           uuid.UUID             `json:"id"`
	IngredientID uuid.UUID             `json:"ingredient_id"`
	Kind         string                `json:"kind"`
	Amount       int64                 `json:"amount"`
	First        bool                  `json:"first"`
	At           time.Time             `json:"at"`
	By           string                `json:"by"`
	OtherBranch  *uuid.UUID            `json:"other_branch"`
	Supplier     *string               `json:"supplier"`
	Day          *string               `json:"day"`
	Reason       *string               `json:"reason"`
	Note         *string               `json:"note"`
	Order        *ManageStockMoveOrder `json:"order"`
	Dish         *ManageStockMoveDish  `json:"dish"`
}

// ManageTransfer matches the ManageTransfer schema.
type ManageTransfer struct {
	ID           uuid.UUID `json:"id"`
	From         uuid.UUID `json:"from"`
	To           uuid.UUID `json:"to"`
	IngredientID uuid.UUID `json:"ingredient_id"`
	Amount       int64     `json:"amount"`
	At           time.Time `json:"at"`
}

// ManageBranchStock matches the ManageBranchStock schema.
type ManageBranchStock struct {
	Day        string            `json:"day"`
	Items      []ManageStockLine `json:"items"`
	UsedByDish []ManageDishUse   `json:"used_by_dish"`
	Moves      []ManageStockMove `json:"moves"`
	Incoming   []ManageTransfer  `json:"incoming"`
	Outgoing   []ManageTransfer  `json:"outgoing"`
}

// ManageBranchStockLines matches one entry of GET /manage/stock.
type ManageBranchStockLines struct {
	BranchID uuid.UUID         `json:"branch_id"`
	Items    []ManageStockLine `json:"items"`
}

// pageLevel is how an ingredient stands: nil when the branch never recorded
// it, out at zero or below, low at its warning level (set in the waiter
// app) or when it lasts less than lowDays of the last useDays' use.
func pageLevel(stock int64, recorded bool, use, warnAt int64) *string {
	if !recorded {
		return nil
	}
	l := "ok"
	switch {
	case stock <= 0:
		l = "out"
	case (warnAt > 0 && stock <= warnAt) || (use > 0 && stock*useDays < lowDays*use):
		l = "low"
	}
	return &l
}

// daysLeft is how many days what is left lasts at the last useDays' use, to
// a tenth; nil with no use.
func daysLeft(stock, use int64) *float64 {
	if use <= 0 {
		return nil
	}
	d := math.Floor(float64(max(stock, 0))*useDays/float64(use)*10) / 10
	return &d
}

// dayParam reads ?day=, the cafe's day: today without it.
func (s *Stock) dayParam(r *http.Request) (from, to time.Time, day string, err error) {
	now := s.clock.Now()
	from, to = clock.Day(now, 0)
	raw := r.URL.Query().Get("day")
	if raw == "" {
		return from, to, from.In(clock.CafeZone).Format(time.DateOnly), nil
	}
	d, perr := time.ParseInLocation(time.DateOnly, raw, clock.CafeZone)
	var v valid.Fields
	switch {
	case perr != nil:
		v.Add("day", "invalid", "Must be a date, YYYY-MM-DD.")
	case d.After(from) || d.Before(from.AddDate(0, 0, -daysBack)):
		v.Add("day", "out_of_range", "Must be today or up to "+strconv.Itoa(daysBack)+" days back.")
	}
	if err := v.Err(); err != nil {
		return time.Time{}, time.Time{}, "", err
	}
	return d.UTC(), d.AddDate(0, 0, 1).UTC(), raw, nil
}

// stockLines is every cafe ingredient as the branch stands now, with what
// orders took of it in [dayFrom, dayTo).
func stockLines(ctx context.Context, q *stockdb.Queries, branch uuid.UUID, dayFrom, dayTo, now time.Time) ([]ManageStockLine, error) {
	rows, err := q.StockLines(ctx, stockdb.StockLinesParams{
		BranchID: branch, DayFrom: dayFrom, DayTo: dayTo, UseFrom: now.AddDate(0, 0, -useDays), UseTo: now,
	})
	if err != nil {
		return nil, err
	}
	out := make([]ManageStockLine, len(rows))
	for i, g := range rows {
		line := ManageStockLine{IngredientID: g.ID, Level: pageLevel(g.Stock, g.Recorded, g.Use7, g.WarnAt), Used: g.Used}
		if g.Recorded {
			stock := g.Stock
			line.Quantity = &stock
		}
		out[i] = line
	}
	return out, nil
}

// readStock is a branch's stock as the pages show it, of a day.
func (s *Stock) readStock(ctx context.Context, q *stockdb.Queries, branch uuid.UUID, from, to time.Time, day string) (ManageBranchStock, error) {
	out := ManageBranchStock{Day: day, UsedByDish: []ManageDishUse{}, Moves: []ManageStockMove{},
		Incoming: []ManageTransfer{}, Outgoing: []ManageTransfer{}}
	var err error
	if out.Items, err = stockLines(ctx, q, branch, from, to, s.clock.Now()); err != nil {
		return out, err
	}
	uses, err := q.UsedByDish(ctx, stockdb.UsedByDishParams{BranchID: branch, FromAt: from, ToAt: to})
	if err != nil {
		return out, err
	}
	for _, u := range uses {
		codes := u.Codes
		if codes == nil {
			codes = []string{}
		}
		slices.Sort(codes)
		out.UsedByDish = append(out.UsedByDish, ManageDishUse{IngredientID: u.IngredientID, DishID: u.ItemID, Name: u.Name,
			NameAm: u.NameAm, Portions: u.Portions, Amount: u.Amount, OrderCodes: codes})
	}
	moves, err := q.StockMoves(ctx, stockdb.StockMovesParams{BranchID: branch, FromAt: to.AddDate(0, 0, -historyDays), ToAt: to})
	if err != nil {
		return out, err
	}
	for _, m := range moves {
		mv := ManageStockMove{ID: m.ID, IngredientID: m.IngredientID, Kind: m.Kind, Amount: m.Amount, First: m.First,
			At: m.At, By: m.ByName, Supplier: m.Supplier, Reason: m.Reason, Note: m.Note}
		switch {
		case m.TransferFrom != nil && *m.TransferFrom == branch:
			mv.OtherBranch = m.TransferTo
		case m.TransferFrom != nil:
			mv.OtherBranch = m.TransferFrom
		}
		if m.Day.Valid {
			d := m.Day.Time.Format(time.DateOnly)
			mv.Day = &d
		}
		if m.Kind == KindWaste && mv.Reason == nil {
			// Waste entered by the waiter app says why in words only.
			other := "other"
			mv.Reason = &other
		}
		if m.OrderID != nil {
			code := ""
			if m.OrderCode != nil {
				code = *m.OrderCode
			}
			mv.Order = &ManageStockMoveOrder{ID: *m.OrderID, Code: code}
		}
		if m.DishID != nil {
			nameAm := ""
			if m.DishNameAm != nil {
				nameAm = *m.DishNameAm
			}
			mv.Dish = &ManageStockMoveDish{ID: *m.DishID, Name: *m.DishName, NameAm: nameAm, Portions: m.Portions}
		}
		out.Moves = append(out.Moves, mv)
	}
	transfers, err := q.OpenTransfers(ctx, branch)
	if err != nil {
		return out, err
	}
	for _, t := range transfers {
		mt := ManageTransfer{ID: t.ID, From: t.FromBranch, To: t.ToBranch, IngredientID: t.IngredientID, Amount: t.Amount, At: t.SentAt}
		if t.ToBranch == branch {
			out.Incoming = append(out.Incoming, mt)
		} else {
			out.Outgoing = append(out.Outgoing, mt)
		}
	}
	return out, nil
}

// stockBranch is the branch of the address, which must exist and be reached.
func stockBranch(ctx context.Context, q *stockdb.Queries, r *http.Request) (uuid.UUID, error) {
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return uuid.Nil, err
	}
	if err := access.RequireBranch(ctx, branch); err != nil {
		return uuid.Nil, err
	}
	active, err := q.ActiveBranch(ctx, branch)
	if err != nil {
		return uuid.Nil, err
	}
	if !active {
		return uuid.Nil, apierr.NotFound("There is no such branch.")
	}
	return branch, nil
}

func (s *Stock) branchStock(w http.ResponseWriter, r *http.Request) error {
	from, to, day, err := s.dayParam(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	var out ManageBranchStock
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		branch, err := stockBranch(ctx, q, r)
		if err != nil {
			return err
		}
		out, err = s.readStock(ctx, q, branch, from, to, day)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Stock) allStock(w http.ResponseWriter, r *http.Request) error {
	from, to, _, err := s.dayParam(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	out := []ManageBranchStockLines{}
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		branches, err := q.ActiveBranches(ctx)
		if err != nil {
			return err
		}
		now := s.clock.Now()
		for _, b := range branches {
			items, err := stockLines(ctx, q, b, from, to, now)
			if err != nil {
				return err
			}
			out = append(out, ManageBranchStockLines{BranchID: b, Items: items})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// --- Entering stock -----------------------------------------------------------------------

// pageEntry is what a manager enters: one kind, its lines (cafe
// ingredients), and what goes with it.
type pageEntry struct {
	kind     string
	lines    []pageLine
	reason   *string
	note     *string
	supplier *string
	day      pgtype.Date
}

type pageLine struct {
	ingredient uuid.UUID
	amount     int64
}

type stockLineIn struct {
	IngredientID string `json:"ingredient_id"`
	Amount       *int64 `json:"amount"`
}

// readLines checks the lines of an entry: known ingredients, each once,
// amounts from low.
func readLines(v *valid.Fields, field string, lines []stockLineIn, ingredients map[uuid.UUID]stockdb.CafeIngredientsRow, low int64) []pageLine {
	switch {
	case len(lines) == 0:
		v.Add(field, "required", "Give at least one line.")
		return nil
	case len(lines) > maxStockLines:
		v.Add(field, "too_many", "At most "+strconv.Itoa(maxStockLines)+" lines.")
		return nil
	}
	out := make([]pageLine, 0, len(lines))
	seen := map[uuid.UUID]bool{}
	for i, l := range lines {
		at := field + "." + strconv.Itoa(i)
		id := v.ID(at+".ingredient_id", l.IngredientID, "an ingredient")
		if _, ok := ingredients[id]; id != uuid.Nil && !ok {
			v.Add(at+".ingredient_id", "not_found", "There is no such ingredient.")
		} else if seen[id] {
			v.Add(at+".ingredient_id", "duplicate", "An ingredient appears once.")
		}
		seen[id] = true
		if l.Amount == nil {
			v.Add(at+".amount", "required", "This field is required.")
			continue
		}
		v.Range(at+".amount", *l.Amount, low, maxStockAmount)
		out = append(out, pageLine{ingredient: id, amount: *l.Amount})
	}
	return out
}

// enter writes an entry of a branch, in the caller's transaction: the
// branch's rows of its ingredients (made when missing), the entry, its
// audit entry and its movements.
func (s *Stock) enter(ctx context.Context, tx db.Tx, branch uuid.UUID, e pageEntry) error {
	q := stockdb.New(tx)
	by := actor.Must(ctx).StaffID
	at := s.clock.Now().Truncate(time.Microsecond)
	rows := make([]uuid.UUID, len(e.lines))
	for i, l := range e.lines {
		id, err := branchRow(ctx, q, branch, l.ingredient)
		if err != nil {
			return err
		}
		rows[i] = id
	}
	ids := slices.Clone(rows)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return compareIDs(a, b) })
	before, err := lock(ctx, q, slices.Compact(ids))
	if err != nil {
		return err
	}
	entry, err := q.AddManageEntry(ctx, stockdb.AddManageEntryParams{
		BranchID: branch, Kind: e.kind, Note: e.note, StaffID: by, At: at, Reason: e.reason, Supplier: e.supplier, Day: e.day,
	})
	if err != nil {
		return err
	}
	moves := make([]move, len(e.lines))
	lines := make([]map[string]any, len(e.lines))
	for i, l := range e.lines {
		m := move{kind: e.kind, ingredient: rows[i], entry: &entry, amount: l.amount}
		switch e.kind {
		case KindWaste, KindUsed:
			if l.amount > before[rows[i]].Stock {
				return notEnough()
			}
			m.amount = -l.amount
		case KindCounted:
			counted := l.amount
			m.counted = &counted
			m.amount = l.amount - before[rows[i]].Stock
		}
		moves[i] = m
		lines[i] = map[string]any{"ingredient_id": l.ingredient, "name": before[rows[i]].Name, "amount": l.amount, "movement": m.amount}
	}
	details := audit.Details{}.Change("kind", nil, e.kind).Change("lines", nil, lines).Change("reason", nil, e.reason).
		Change("note", nil, e.note).Change("supplier", nil, e.supplier)
	if e.day.Valid {
		details.Change("day", nil, e.day.Time.Format(time.DateOnly))
	}
	if err := s.audit.Record(ctx, tx, audit.Entry{
		Action: actionStockEntered, ThingType: thingStockEntry, ThingID: entry, BranchID: branch, Details: details,
	}); err != nil {
		return err
	}
	// write records the event, the last step.
	_, err = s.write(ctx, tx, before, moves, by, at)
	return err
}

func compareIDs(a, b uuid.UUID) int {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// stockChange runs a change of a branch's stock, then answers with the
// branch's stock of today.
func (s *Stock) stockChange(w http.ResponseWriter, r *http.Request, status int,
	change func(ctx context.Context, tx db.Tx, q *stockdb.Queries, branch uuid.UUID, ingredients map[uuid.UUID]stockdb.CafeIngredientsRow) error) error {
	ctx := r.Context()
	from, to := clock.Day(s.clock.Now(), 0)
	var out ManageBranchStock
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := stockdb.New(tx)
		branch, err := stockBranch(ctx, q, r)
		if err != nil {
			return err
		}
		ingredients, err := activeCafeIngredients(ctx, q)
		if err != nil {
			return err
		}
		if err := change(ctx, tx, q, branch, ingredients); err != nil {
			return err
		}
		out, err = s.readStock(ctx, q, branch, from, to, from.In(clock.CafeZone).Format(time.DateOnly))
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, status, out)
}

type moveIn struct {
	IngredientID string  `json:"ingredient_id"`
	Kind         string  `json:"kind"`
	Amount       *int64  `json:"amount"`
	Reason       *string `json:"reason"`
	Note         *string `json:"note"`
}

func (s *Stock) addMove(w http.ResponseWriter, r *http.Request) error {
	var req moveIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	return s.stockChange(w, r, http.StatusCreated, func(ctx context.Context, tx db.Tx, q *stockdb.Queries, branch uuid.UUID, ingredients map[uuid.UUID]stockdb.CafeIngredientsRow) error {
		var v valid.Fields
		e := pageEntry{kind: req.Kind}
		low := int64(1)
		switch req.Kind {
		case KindDelivered, KindUsed, KindWaste:
		case KindCounted:
			low = 0
		case "":
			v.Add("kind", "required", "This field is required.")
		default:
			v.Add("kind", "invalid", `Must be "delivered", "counted", "used" or "waste".`)
		}
		e.lines = readLines(&v, "lines", []stockLineIn{{IngredientID: req.IngredientID, Amount: req.Amount}}, ingredients, low)
		if req.Note != nil {
			if note := v.Text("note", *req.Note, 140); note != "" {
				e.note = &note
			}
		}
		if req.Kind == KindWaste {
			switch {
			case req.Reason == nil:
				v.Add("reason", "required", "Say why it was thrown away.")
			case !wasteReasons[*req.Reason]:
				v.Add("reason", "invalid", `Must be "spoiled", "expired", "dropped" or "other".`)
			case *req.Reason == "other" && e.note == nil:
				v.Add("note", "required", "Say in a few words why it was thrown away.")
			}
			e.reason = req.Reason
		} else if req.Reason != nil {
			v.Add("reason", "invalid", "Only waste has a reason.")
		}
		if err := v.Err(); err != nil {
			return renameLineErrors(err)
		}
		return s.enter(ctx, tx, branch, e)
	})
}

// renameLineErrors names a one-line move's fields as the request does.
func renameLineErrors(err error) error {
	e := apierr.From(err)
	for i, f := range e.Fields {
		switch f.Field {
		case "lines.0.ingredient_id":
			e.Fields[i].Field = "ingredient_id"
		case "lines.0.amount":
			e.Fields[i].Field = "amount"
		}
	}
	return e
}

type deliveryIn struct {
	Day      string        `json:"day"`
	Supplier *string       `json:"supplier"`
	Lines    []stockLineIn `json:"lines"`
}

func (s *Stock) addDelivery(w http.ResponseWriter, r *http.Request) error {
	var req deliveryIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	return s.stockChange(w, r, http.StatusCreated, func(ctx context.Context, tx db.Tx, q *stockdb.Queries, branch uuid.UUID, ingredients map[uuid.UUID]stockdb.CafeIngredientsRow) error {
		var v valid.Fields
		e := pageEntry{kind: KindDelivered}
		today, _ := clock.Day(s.clock.Now(), 0)
		d, err := time.ParseInLocation(time.DateOnly, req.Day, clock.CafeZone)
		switch {
		case req.Day == "":
			v.Add("day", "required", "This field is required.")
		case err != nil:
			v.Add("day", "invalid", "Must be a date, YYYY-MM-DD.")
		case d.After(today) || d.Before(today.AddDate(0, 0, -deliveryBack)):
			v.Add("day", "out_of_range", "Must be today or up to "+strconv.Itoa(deliveryBack)+" days back.")
		default:
			e.day = pgtype.Date{Time: time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC), Valid: true}
		}
		if req.Supplier != nil {
			if sup := v.Text("supplier", *req.Supplier, valid.NameMax); sup != "" {
				e.supplier = &sup
			}
		}
		e.lines = readLines(&v, "lines", req.Lines, ingredients, 1)
		if err := v.Err(); err != nil {
			return err
		}
		return s.enter(ctx, tx, branch, e)
	})
}

type countIn struct {
	Lines []stockLineIn `json:"lines"`
}

func (s *Stock) addCount(w http.ResponseWriter, r *http.Request) error {
	var req countIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	return s.stockChange(w, r, http.StatusCreated, func(ctx context.Context, tx db.Tx, q *stockdb.Queries, branch uuid.UUID, ingredients map[uuid.UUID]stockdb.CafeIngredientsRow) error {
		var v valid.Fields
		e := pageEntry{kind: KindCounted, lines: readLines(&v, "lines", req.Lines, ingredients, 0)}
		if err := v.Err(); err != nil {
			return err
		}
		return s.enter(ctx, tx, branch, e)
	})
}

// --- Sending stock to another branch ------------------------------------------------------

type transferIn struct {
	IngredientID string `json:"ingredient_id"`
	Amount       *int64 `json:"amount"`
	To           string `json:"to"`
}

// transferMove writes one movement of a transfer on a branch's row of its
// ingredient (made when missing).
func (s *Stock) transferMove(ctx context.Context, tx db.Tx, q *stockdb.Queries, branch, ingredient, transfer uuid.UUID, kind string, amount int64) error {
	row, err := branchRow(ctx, q, branch, ingredient)
	if err != nil {
		return err
	}
	before, err := lock(ctx, q, []uuid.UUID{row})
	if err != nil {
		return err
	}
	_, err = s.write(ctx, tx, before, []move{{kind: kind, ingredient: row, transfer: &transfer, amount: amount}},
		actor.Must(ctx).StaffID, s.clock.Now().Truncate(time.Microsecond))
	return err
}

func (s *Stock) sendStock(w http.ResponseWriter, r *http.Request) error {
	var req transferIn
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	return s.stockChange(w, r, http.StatusCreated, func(ctx context.Context, tx db.Tx, q *stockdb.Queries, branch uuid.UUID, ingredients map[uuid.UUID]stockdb.CafeIngredientsRow) error {
		var v valid.Fields
		lines := readLines(&v, "lines", []stockLineIn{{IngredientID: req.IngredientID, Amount: req.Amount}}, ingredients, 1)
		to := v.ID("to", req.To, "a branch")
		if err := v.Err(); err != nil {
			return renameLineErrors(err)
		}
		if to == branch {
			v.Add("to", "invalid", "Send it to another branch.")
			return v.Err()
		}
		active, err := q.ActiveBranch(ctx, to)
		if err != nil {
			return err
		}
		if !active {
			v.Add("to", "not_found", "There is no such branch.")
			return v.Err()
		}
		l := lines[0]
		row, err := branchRow(ctx, q, branch, l.ingredient)
		if err != nil {
			return err
		}
		have, err := lock(ctx, q, []uuid.UUID{row})
		if err != nil {
			return err
		}
		if l.amount > have[row].Stock {
			return notEnough()
		}
		by := actor.Must(ctx).StaffID
		at := s.clock.Now().Truncate(time.Microsecond)
		id, err := q.AddTransfer(ctx, stockdb.AddTransferParams{
			FromBranch: branch, ToBranch: to, IngredientID: l.ingredient, Amount: l.amount, SentBy: by, SentAt: at,
		})
		if err != nil {
			return err
		}
		if err := s.audit.Record(ctx, tx, audit.Entry{
			Action: actionTransferSent, ThingType: thingTransfer, ThingID: id, BranchID: branch,
			Details: audit.Details{}.Change("ingredient_id", nil, l.ingredient).Change("name", nil, ingredients[l.ingredient].Name).
				Change("amount", nil, l.amount).Change("to", nil, to),
		}); err != nil {
			return err
		}
		return s.transferMove(ctx, tx, q, branch, l.ingredient, id, KindSent, -l.amount)
	})
}

// endTransfer receives a transfer (at its receiver) or takes it back (at
// its sender).
func (s *Stock) endTransfer(w http.ResponseWriter, r *http.Request, receive bool) error {
	id, err := access.PathID(r, "transfer_id")
	if err != nil {
		return err
	}
	return s.stockChange(w, r, http.StatusOK, func(ctx context.Context, tx db.Tx, q *stockdb.Queries, branch uuid.UUID, _ map[uuid.UUID]stockdb.CafeIngredientsRow) error {
		t, err := q.TransferForUpdate(ctx, id)
		if db.IsNoRows(err) || (err == nil && ((receive && t.ToBranch != branch) || (!receive && t.FromBranch != branch))) {
			return apierr.NotFound("There is no such transfer for this branch.")
		}
		if err != nil {
			return err
		}
		if t.State != "sent" {
			return apierr.Conflict(CodeTransferDone, "It was already received or taken back.")
		}
		state, kind, action := "returned", KindReturned, actionTransferReturned
		if receive {
			state, kind, action = "received", KindReceived, actionTransferReceived
		}
		by := actor.Must(ctx).StaffID
		if err := q.EndTransfer(ctx, stockdb.EndTransferParams{ID: id, State: state, DoneBy: &by, DoneAt: ptr(s.clock.Now().Truncate(time.Microsecond))}); err != nil {
			return err
		}
		if err := s.audit.Record(ctx, tx, audit.Entry{
			Action: action, ThingType: thingTransfer, ThingID: id, BranchID: branch,
			Details: audit.Details{}.Change("state", "sent", state).Change("amount", nil, t.Amount),
		}); err != nil {
			return err
		}
		return s.transferMove(ctx, tx, q, branch, t.IngredientID, id, kind, t.Amount)
	})
}

func ptr[T any](v T) *T { return &v }

func (s *Stock) receiveStock(w http.ResponseWriter, r *http.Request) error {
	return s.endTransfer(w, r, true)
}

func (s *Stock) takeBackStock(w http.ResponseWriter, r *http.Request) error {
	return s.endTransfer(w, r, false)
}
