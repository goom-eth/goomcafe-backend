package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/service/servicedb"
)

// Order is an order, as a person of staff sees it.
type Order struct {
	ID         uuid.UUID   `json:"id"`
	TableID    uuid.UUID   `json:"table_id"`
	VisitID    *uuid.UUID  `json:"visit_id"`
	Source     string      `json:"source"`
	State      string      `json:"state"`
	SentAt     time.Time   `json:"sent_at"`
	SentBy     *uuid.UUID  `json:"sent_by"`
	HandledBy  *uuid.UUID  `json:"handled_by"`
	HandledAt  *time.Time  `json:"handled_at"`
	TotalCents int64       `json:"total_cents"`
	Items      []OrderItem `json:"items"`
	// code is the order's short code, which guests see once it is
	// confirmed.
	code string
}

// OrderItem is one line of an order. Its names and prices are as they were
// when it was sent.
type OrderItem struct {
	ID             uuid.UUID    `json:"id"`
	ItemID         uuid.UUID    `json:"item_id"`
	SizeID         *uuid.UUID   `json:"size_id"`
	Name           string       `json:"name"`
	NameAm         *string      `json:"name_am"`
	SizeName       *string      `json:"size_name"`
	SizeNameAm     *string      `json:"size_name_am"`
	Options        []ItemOption `json:"options"`
	Quantity       int32        `json:"quantity"`
	UnitPriceCents int64        `json:"unit_price_cents"`
	LineCents      int64        `json:"line_cents"`
	Note           *string      `json:"note"`
	State          string       `json:"state"`
	RefusedReason  *string      `json:"refused_reason"`
	CancelledBy    *uuid.UUID   `json:"cancelled_by"`
	CancelledAt    *time.Time   `json:"cancelled_at"`
	CancelReason   *string      `json:"cancel_reason"`
}

// ItemOption is an option of an order's line. The database keeps a line's
// options in this form.
type ItemOption struct {
	OptionID        uuid.UUID `json:"option_id"`
	Name            string    `json:"name"`
	NameAm          *string   `json:"name_am"`
	ExtraPriceCents int64     `json:"extra_price_cents"`
}

// Visit is a table's visit.
type Visit struct {
	ID          uuid.UUID  `json:"id"`
	TableID     uuid.UUID  `json:"table_id"`
	State       string     `json:"state"`
	OpenedAt    time.Time  `json:"opened_at"`
	OpenedBy    uuid.UUID  `json:"opened_by"`
	BillAskedAt *time.Time `json:"bill_asked_at"`
	ClosedAt    *time.Time `json:"closed_at"`
	TotalCents  int64      `json:"total_cents"`
}

// Request is a request to the table's waiter.
type Request struct {
	ID           uuid.UUID  `json:"id"`
	Kind         string     `json:"kind"`
	TableID      uuid.UUID  `json:"table_id"`
	VisitID      *uuid.UUID `json:"visit_id"`
	OrderID      *uuid.UUID `json:"order_id"`
	WaiterID     *uuid.UUID `json:"waiter_id"`
	Taps         int32      `json:"taps"`
	State        string     `json:"state"`
	OpenedAt     time.Time  `json:"opened_at"`
	LastTapAt    time.Time  `json:"last_tap_at"`
	RestingUntil time.Time  `json:"resting_until"`
	AlertAt      *time.Time `json:"alert_at"`
	EndedAt      *time.Time `json:"ended_at"`
	EndReason    *string    `json:"end_reason"`
	EndedBy      *uuid.UUID `json:"ended_by"`
}

// TableService is a table now: what the waiter app shows when it is opened.
type TableService struct {
	TableID   uuid.UUID   `json:"table_id"`
	Number    int32       `json:"number"`
	AreaID    uuid.UUID   `json:"area_id"`
	WaiterID  *uuid.UUID  `json:"waiter_id"`
	HelperIDs []uuid.UUID `json:"helper_ids"`
	Visit     *Visit      `json:"visit"`
	Orders    []Order     `json:"orders"`
	Requests  []Request   `json:"requests"`
}

func request(r servicedb.Request) Request {
	return Request{
		ID: r.ID, Kind: r.Kind, TableID: r.TableID, VisitID: r.VisitID, OrderID: r.OrderID,
		WaiterID: r.WaiterID, Taps: r.Taps, State: r.State, OpenedAt: r.OpenedAt,
		LastTapAt: r.LastTapAt, RestingUntil: r.LastTapAt.Add(restOf(r.Kind)), AlertAt: r.AlertAt,
		EndedAt: r.EndedAt, EndReason: r.EndReason, EndedBy: r.EndedBy,
	}
}

func visit(v servicedb.TableVisit, total int64) *Visit {
	return &Visit{
		ID: v.ID, TableID: v.TableID, State: v.State, OpenedAt: v.OpenedAt, OpenedBy: v.OpenedBy,
		BillAskedAt: v.BillAskedAt, ClosedAt: v.ClosedAt, TotalCents: total,
	}
}

// counts reports whether an item counts in a total: confirmed, and not
// cancelled.
func counts(state string) bool { return state == stateConfirmed }

// withItems reads the items of the orders, and returns the orders whole.
func withItems(ctx context.Context, q *servicedb.Queries, rows []servicedb.Order) ([]Order, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, o := range rows {
		ids[i] = o.ID
	}
	items, err := q.OrderItems(ctx, ids)
	if err != nil {
		return nil, err
	}
	byOrder := make(map[uuid.UUID][]OrderItem, len(rows))
	for _, it := range items {
		var options []ItemOption
		if err := json.Unmarshal(it.Options, &options); err != nil {
			return nil, fmt.Errorf("service: the options of order item %s: %w", it.ID, err)
		}
		byOrder[it.OrderID] = append(byOrder[it.OrderID], OrderItem{
			ID: it.ID, ItemID: it.ItemID, SizeID: it.SizeID, Name: it.Name, NameAm: it.NameAm,
			SizeName: it.SizeName, SizeNameAm: it.SizeNameAm, Options: options,
			Quantity: it.Quantity, UnitPriceCents: it.UnitPriceCents,
			LineCents: it.UnitPriceCents * int64(it.Quantity), Note: it.Note, State: it.State,
			RefusedReason: it.RefusedReason, CancelledBy: it.CancelledBy, CancelledAt: it.CancelledAt,
			CancelReason: it.CancelReason,
		})
	}
	out := make([]Order, len(rows))
	for i, o := range rows {
		order := Order{
			ID: o.ID, TableID: o.TableID, VisitID: o.VisitID, Source: o.Source, State: o.State,
			SentAt: o.SentAt, SentBy: o.SentBy, HandledBy: o.HandledBy, HandledAt: o.HandledAt,
			Items: byOrder[o.ID], code: o.Code,
		}
		if order.Items == nil {
			order.Items = []OrderItem{}
		}
		for _, it := range order.Items {
			if counts(it.State) {
				order.TotalCents += it.LineCents
			}
		}
		out[i] = order
	}
	return out, nil
}

// oneOrder reads one order whole.
func oneOrder(ctx context.Context, q *servicedb.Queries, row servicedb.Order) (Order, error) {
	orders, err := withItems(ctx, q, []servicedb.Order{row})
	if err != nil {
		return Order{}, err
	}
	return orders[0], nil
}

// readTable reads a table now. The caller has checked its branch.
func readTable(ctx context.Context, q *servicedb.Queries, t servicedb.GetTableRow) (TableService, error) {
	out := TableService{TableID: t.ID, Number: t.Number, AreaID: t.AreaID}
	waiter, err := q.TableWaiter(ctx, t.ID)
	switch {
	case err == nil:
		out.WaiterID = &waiter.ID
	case !db.IsNoRows(err):
		return TableService{}, err
	}
	if out.HelperIDs, err = q.TableHelpers(ctx, t.ID); err != nil {
		return TableService{}, err
	}

	var visitID *uuid.UUID
	open, err := q.OpenVisit(ctx, t.ID)
	switch {
	case err == nil:
		visitID = &open.ID
	case !db.IsNoRows(err):
		return TableService{}, err
	}
	rows, err := q.TableOrders(ctx, servicedb.TableOrdersParams{TableID: t.ID, VisitID: visitID})
	if err != nil {
		return TableService{}, err
	}
	if out.Orders, err = withItems(ctx, q, rows); err != nil {
		return TableService{}, err
	}
	if visitID != nil {
		var total int64
		for _, o := range out.Orders {
			if o.VisitID != nil && *o.VisitID == open.ID {
				total += o.TotalCents
			}
		}
		out.Visit = visit(open, total)
	}

	requests, err := q.TableRequests(ctx, t.ID)
	if err != nil {
		return TableService{}, err
	}
	out.Requests = make([]Request, len(requests))
	for i, r := range requests {
		out.Requests[i] = request(r)
	}
	return out, nil
}

// --- What a guest's phone sees --------------------------------------------------

// GuestVisit is what a guest's phone shows.
type GuestVisit struct {
	Table      GuestTable     `json:"table"`
	WaiterName *string        `json:"waiter_name"`
	Visit      *GuestVisitAt  `json:"visit"`
	Orders     []GuestOrder   `json:"orders"`
	Requests   []GuestRequest `json:"requests"`
	TotalCents int64          `json:"total_cents"`
	// TogetherOrders are the other tables' orders, when the visit pays with
	// them: the bill is theirs too.
	TogetherOrders []GuestOrder `json:"together_orders"`
	// Basket is the table's shared basket: what its phones picked and have
	// not sent (the website's handoff, C3).
	Basket GuestBasket `json:"basket"`
}

// GuestTable is the table, as the sticker shows it.
type GuestTable struct {
	Number     int32   `json:"number"`
	AreaName   string  `json:"area_name"`
	AreaNameAm *string `json:"area_name_am"`
}

// GuestVisitAt is the phone's visit: its state, and since when.
type GuestVisitAt struct {
	State    string    `json:"state"`
	OpenedAt time.Time `json:"opened_at"`
}

// GuestOrder is an order, as a guest's phone sees it: no person, no ID of
// the table or the visit.
type GuestOrder struct {
	ID uuid.UUID `json:"id"`
	// Code is the order's short code, for the receipt: null until a waiter
	// confirms the order (the guest page shows no code before).
	Code       *string          `json:"code"`
	Mine       bool             `json:"mine"`
	Source     string           `json:"source"`
	State      string           `json:"state"`
	SentAt     time.Time        `json:"sent_at"`
	TotalCents int64            `json:"total_cents"`
	Items      []GuestOrderItem `json:"items"`
}

// GuestOrderItem is a line of an order, as a guest's phone sees it.
type GuestOrderItem struct {
	ID uuid.UUID `json:"id"`
	// ItemID is the dish of the menu, so that a sold-out line can offer
	// another.
	ItemID         uuid.UUID          `json:"item_id"`
	Name           string             `json:"name"`
	NameAm         *string            `json:"name_am"`
	SizeName       *string            `json:"size_name"`
	SizeNameAm     *string            `json:"size_name_am"`
	Options        []GuestOrderOption `json:"options"`
	Quantity       int32              `json:"quantity"`
	UnitPriceCents int64              `json:"unit_price_cents"`
	LineCents      int64              `json:"line_cents"`
	Note           *string            `json:"note"`
	State          string             `json:"state"`
	RefusedReason  *string            `json:"refused_reason"`
}

// GuestOrderOption is an option of a line, as a guest's phone sees it.
type GuestOrderOption struct {
	Name            string  `json:"name"`
	NameAm          *string `json:"name_am"`
	ExtraPriceCents int64   `json:"extra_price_cents"`
}

// GuestRequest is a request of the table, as a guest's phone sees it.
type GuestRequest struct {
	ID           uuid.UUID  `json:"id"`
	Kind         string     `json:"kind"`
	OrderID      *uuid.UUID `json:"order_id"`
	Taps         int32      `json:"taps"`
	State        string     `json:"state"`
	RestingUntil time.Time  `json:"resting_until"`
}

// guestOrder is o as a phone sees it; sender is the phone that sent it.
func guestOrder(o Order, phone uuid.UUID, sender *uuid.UUID) GuestOrder {
	out := GuestOrder{
		ID: o.ID, Mine: sender != nil && *sender == phone, Source: o.Source, State: o.State,
		SentAt: o.SentAt, TotalCents: o.TotalCents, Items: make([]GuestOrderItem, len(o.Items)),
	}
	if o.State == stateConfirmed && o.code != "" {
		code := o.code
		out.Code = &code
	}
	for i, it := range o.Items {
		options := make([]GuestOrderOption, len(it.Options))
		for j, op := range it.Options {
			options[j] = GuestOrderOption{Name: op.Name, NameAm: op.NameAm, ExtraPriceCents: op.ExtraPriceCents}
		}
		out.Items[i] = GuestOrderItem{
			ID: it.ID, ItemID: it.ItemID, Name: it.Name, NameAm: it.NameAm, SizeName: it.SizeName, SizeNameAm: it.SizeNameAm,
			Options: options, Quantity: it.Quantity, UnitPriceCents: it.UnitPriceCents,
			LineCents: it.LineCents, Note: it.Note, State: it.State, RefusedReason: it.RefusedReason,
		}
	}
	return out
}

func guestRequest(r servicedb.Request) GuestRequest {
	return GuestRequest{
		ID: r.ID, Kind: r.Kind, OrderID: r.OrderID, Taps: r.Taps, State: r.State,
		RestingUntil: r.LastTapAt.Add(restOf(r.Kind)),
	}
}

// firstName is the first word of a name: "Dawit" of "Dawit Bekele".
func firstName(name string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(name), " ")
	return first
}

// readPhone reads what a guest's phone shows.
func readPhone(ctx context.Context, q *servicedb.Queries, phoneID uuid.UUID, now time.Time) (GuestVisit, error) {
	phone, err := q.GetPhone(ctx, phoneID)
	if err != nil {
		return GuestVisit{}, err
	}
	out := GuestVisit{Table: GuestTable{Number: phone.Number, AreaName: phone.AreaName, AreaNameAm: phone.AreaNameAm}}
	waiter, err := q.TableWaiter(ctx, phone.TableID)
	switch {
	case err == nil:
		first := firstName(waiter.Name)
		out.WaiterName = &first
	case !db.IsNoRows(err):
		return GuestVisit{}, err
	}
	if phone.VisitID != nil {
		v, err := q.GetVisit(ctx, *phone.VisitID)
		if err != nil {
			return GuestVisit{}, err
		}
		out.Visit = &GuestVisitAt{State: v.State, OpenedAt: v.OpenedAt}
	}

	rows, err := q.PhoneOrders(ctx, servicedb.PhoneOrdersParams{
		VisitID: phone.VisitID, GuestDeviceID: phone.ID, TableID: phone.TableID, Since: now.Add(-idleEnds),
	})
	if err != nil {
		return GuestVisit{}, err
	}
	orders, err := withItems(ctx, q, rows)
	if err != nil {
		return GuestVisit{}, err
	}
	out.Orders = make([]GuestOrder, len(orders))
	for i, o := range orders {
		out.Orders[i] = guestOrder(o, phone.ID, rows[i].GuestDeviceID)
		if o.VisitID != nil && phone.VisitID != nil && *o.VisitID == *phone.VisitID {
			out.TotalCents += o.TotalCents
		}
	}

	out.TogetherOrders = []GuestOrder{}
	if phone.VisitID != nil {
		rows, err := q.TogetherOrders(ctx, *phone.VisitID)
		if err != nil {
			return GuestVisit{}, err
		}
		orders, err := withItems(ctx, q, rows)
		if err != nil {
			return GuestVisit{}, err
		}
		for _, o := range orders {
			out.TogetherOrders = append(out.TogetherOrders, guestOrder(o, phone.ID, nil))
		}
	}

	if out.Basket, err = readBasket(ctx, q, phone.TableID, phone.ID, now); err != nil {
		return GuestVisit{}, err
	}

	requests, err := q.PhoneRequests(ctx, servicedb.PhoneRequestsParams{TableID: phone.TableID, VisitID: phone.VisitID})
	if err != nil {
		return GuestVisit{}, err
	}
	out.Requests = make([]GuestRequest, len(requests))
	for i, r := range requests {
		out.Requests[i] = guestRequest(r)
	}
	return out, nil
}
