package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/service/servicedb"
)

// The limits of an order, as the contract has them.
const (
	maxLines    = 50
	maxQuantity = 50
	maxOptions  = 20
	maxNote     = 140
	maxReason   = 200
)

type orderBody struct {
	ClientID string     `json:"client_id"`
	Items    []lineBody `json:"items"`
}

type lineBody struct {
	ItemID    string   `json:"item_id"`
	SizeID    *string  `json:"size_id"`
	OptionIDs []string `json:"option_ids"`
	Quantity  int64    `json:"quantity"`
	Note      *string  `json:"note"`
}

// line is a line of an order, checked.
type line struct {
	item     uuid.UUID
	size     *uuid.UUID
	options  []uuid.UUID
	quantity int32
	note     *string
}

// read checks the body's form: what it says, not yet what the menu holds.
func (b orderBody) read() (uuid.UUID, []line, error) {
	var v valid.Fields
	client := v.ID("client_id", b.ClientID, "an order, made by the phone")
	if len(b.Items) == 0 {
		v.Add("items", "required", "An order has at least one item.")
	} else if len(b.Items) > maxLines {
		v.Add("items", "too_long", fmt.Sprintf("At most %d items.", maxLines))
	}
	lines := make([]line, len(b.Items))
	for i, it := range b.Items {
		field := fmt.Sprintf("items.%d.", i)
		l := line{item: v.ID(field+"item_id", it.ItemID, "a menu item"), quantity: int32(it.Quantity)}
		if it.SizeID != nil {
			size := v.ID(field+"size_id", *it.SizeID, "a size of the item")
			l.size = &size
		}
		if len(it.OptionIDs) > maxOptions {
			v.Add(field+"option_ids", "too_long", fmt.Sprintf("At most %d options.", maxOptions))
		}
		for j, raw := range it.OptionIDs {
			option := v.ID(fmt.Sprintf("%soption_ids.%d", field, j), raw, "an option of the item")
			if option != uuid.Nil && slices.Contains(l.options, option) {
				v.Add(fmt.Sprintf("%soption_ids.%d", field, j), "duplicate", "This option is already in the list.")
			}
			l.options = append(l.options, option)
		}
		v.Range(field+"quantity", it.Quantity, 1, maxQuantity)
		if it.Note != nil {
			if note := v.Text(field+"note", *it.Note, maxNote); note != "" {
				l.note = &note
			}
		}
		lines[i] = l
	}
	if err := v.Err(); err != nil {
		return uuid.Nil, nil, err
	}
	return client, lines, nil
}

// price reads the lines against the branch's menu now, and returns the
// items to add, with their names and prices of this moment (point 12). An
// item, a size or an option that is not on the menu is a field error; an
// item sold out is item_sold_out, which names them all.
func price(ctx context.Context, q *servicedb.Queries, branch uuid.UUID, lines []line) ([]servicedb.AddItemParams, error) {
	var itemIDs, sizeIDs, optionIDs []uuid.UUID
	for _, l := range lines {
		itemIDs = append(itemIDs, l.item)
		if l.size != nil {
			sizeIDs = append(sizeIDs, *l.size)
		}
		optionIDs = append(optionIDs, l.options...)
	}
	itemRows, err := q.MenuItems(ctx, servicedb.MenuItemsParams{BranchID: branch, Ids: itemIDs})
	if err != nil {
		return nil, err
	}
	sizeRows, err := q.MenuSizes(ctx, sizeIDs)
	if err != nil {
		return nil, err
	}
	optionRows, err := q.MenuOptions(ctx, optionIDs)
	if err != nil {
		return nil, err
	}
	items := make(map[uuid.UUID]servicedb.MenuItemsRow, len(itemRows))
	for _, it := range itemRows {
		items[it.ID] = it
	}
	sizes := make(map[uuid.UUID]servicedb.MenuSizesRow, len(sizeRows))
	for _, s := range sizeRows {
		sizes[s.ID] = s
	}
	options := make(map[uuid.UUID]servicedb.MenuOptionsRow, len(optionRows))
	for _, o := range optionRows {
		options[o.ID] = o
	}

	var v valid.Fields
	var soldOut []uuid.UUID
	out := make([]servicedb.AddItemParams, len(lines))
	for i, l := range lines {
		field := fmt.Sprintf("items.%d.", i)
		item, found := items[l.item]
		if !found {
			v.Add(field+"item_id", "not_found", "There is no such item on this branch's menu, or it is switched off.")
			continue
		}
		if item.SoldOut && !slices.Contains(soldOut, item.ID) {
			soldOut = append(soldOut, item.ID)
		}
		p := servicedb.AddItemParams{
			Position: int32(i), ItemID: item.ID, Name: item.Name, NameAm: item.NameAm,
			Quantity: l.quantity, UnitPriceCents: item.PriceCents, Note: l.note, Options: []byte("[]"),
		}
		switch size, found := sizes[deref(l.size)]; {
		case l.size == nil && item.HasSizes:
			v.Add(field+"size_id", "required", "This item has sizes: choose one.")
		case l.size == nil:
		case !found || size.ItemID != item.ID:
			v.Add(field+"size_id", "not_found", "There is no such size of this item, or it is switched off.")
		default:
			p.SizeID, p.SizeName, p.SizeNameAm, p.UnitPriceCents = &size.ID, &size.Name, size.NameAm, size.PriceCents
		}
		chosen := make([]ItemOption, 0, len(l.options))
		for j, id := range l.options {
			option, found := options[id]
			if !found || option.ItemID != item.ID {
				v.Add(fmt.Sprintf("%soption_ids.%d", field, j), "not_found", "There is no such option of this item, or it is switched off.")
				continue
			}
			chosen = append(chosen, ItemOption{OptionID: option.ID, Name: option.Name, NameAm: option.NameAm, ExtraPriceCents: option.ExtraPriceCents})
			p.UnitPriceCents += option.ExtraPriceCents
		}
		if p.Options, err = json.Marshal(chosen); err != nil {
			return nil, err
		}
		out[i] = p
	}
	if err := v.Err(); err != nil {
		return nil, err
	}
	if len(soldOut) > 0 {
		return nil, apierr.Conflict(CodeItemSoldOut, "An item is sold out.").WithDetails(map[string]any{"item_ids": soldOut})
	}
	return out, nil
}

// addItems adds the lines to the order, in the state given, and returns
// their IDs.
func addItems(ctx context.Context, q *servicedb.Queries, order uuid.UUID, state string, items []servicedb.AddItemParams) ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, 0, len(items))
	for _, it := range items {
		it.OrderID, it.State = order, state
		id, err := q.AddItem(ctx, it)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// --- A guest sends an order ---------------------------------------------------

// sendOrder sends a guest's order. It waits for a waiter, as a request.
func (s *Service) sendOrder(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	g := actor.MustGuest(ctx)
	var body orderBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	client, lines, err := body.read()
	if err != nil {
		return err
	}

	status := http.StatusCreated
	var out GuestOrder
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		if _, err := q.LockTable(ctx, g.TableID); err != nil {
			return err
		}
		var err error
		status, err = s.placeGuestOrder(ctx, tx, q, g, client, lines, &out)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, status, out)
}

// placeGuestOrder takes a guest's order, in the transaction that holds the
// table's lock (sendOrder). The same client ID again answers the order it
// made, with 200.
func (s *Service) placeGuestOrder(ctx context.Context, tx db.Tx, q *servicedb.Queries, g actor.Guest, client uuid.UUID, lines []line, out *GuestOrder) (int, error) {
	// The same order again answers the first, as it is now. Two sent
	// at the same moment follow each other on the table's lock.
	if found, err := s.sentBefore(ctx, q, g, client, out); found || err != nil {
		return http.StatusOK, err
	}
	if err := s.limit(g.PhoneID, g.TableID); err != nil {
		return 0, err
	}

	var visit *uuid.UUID
	if v, err := phoneVisit(ctx, q, g, s.now()); err != nil {
		return 0, err
	} else if v != nil {
		visit = &v.ID
	}

	items, err := price(ctx, q, g.BranchID, lines)
	if err != nil {
		return 0, err
	}
	now := s.now()
	order, err := q.AddGuestOrder(ctx, servicedb.AddGuestOrderParams{
		BranchID: g.BranchID, TableID: g.TableID, VisitID: visit, ClientID: client,
		GuestDeviceID: g.PhoneID, Now: now,
	})
	if err != nil {
		return 0, err
	}
	if _, err := addItems(ctx, q, order.ID, stateWaiting, items); err != nil {
		return 0, err
	}
	waiter, to, err := s.audience(ctx, q, g.TableID, visit, g.PhoneID)
	if err != nil {
		return 0, err
	}
	req, err := q.AddRequest(ctx, servicedb.AddRequestParams{
		BranchID: g.BranchID, TableID: g.TableID, VisitID: visit, Kind: kindOrder,
		OrderID: &order.ID, WaiterID: waiter, Now: now,
	})
	if err != nil {
		return 0, err
	}
	if err := s.answerGuest(ctx, q, order, g.PhoneID, out); err != nil {
		return 0, err
	}
	// The waiter confirms a first order at the table, and a later one
	// from the phone.
	told := events.NewOrder
	if visit != nil {
		told = events.ExtraOrder
	}
	return http.StatusCreated, s.record(ctx, tx,
		events.Event{Kind: eventOrderSent, BranchID: g.BranchID, TableID: g.TableID, VisitID: deref(visit), OrderID: order.ID, RequestID: req.ID, To: to, WaiterKind: told},
		events.Event{Kind: eventRequestOpened, BranchID: g.BranchID, TableID: g.TableID, VisitID: deref(visit), OrderID: order.ID, RequestID: req.ID, To: to},
	)
}

// sentBefore answers the order the phone already sent with this client ID,
// if it did.
func (s *Service) sentBefore(ctx context.Context, q *servicedb.Queries, g actor.Guest, client uuid.UUID, out *GuestOrder) (bool, error) {
	existing, err := q.GuestOrderByClient(ctx, servicedb.GuestOrderByClientParams{GuestDeviceID: g.PhoneID, ClientID: client})
	if db.IsNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, s.answerGuest(ctx, q, existing, g.PhoneID, out)
}

func (s *Service) answerGuest(ctx context.Context, q *servicedb.Queries, row servicedb.Order, phone uuid.UUID, out *GuestOrder) error {
	o, err := oneOrder(ctx, q, row)
	if err != nil {
		return err
	}
	*out = guestOrder(o, phone, row.GuestDeviceID)
	return nil
}

func deref(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

// --- A waiter adds an order by mouth -------------------------------------------

// addOrder adds an order a guest gave aloud. It is confirmed at once, by the
// caller, and opens the table's visit when it has none.
func (s *Service) addOrder(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return err
	}
	var body orderBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	client, lines, err := body.read()
	if err != nil {
		return err
	}

	out, again, err := s.takeByMouth(ctx, a.StaffID, tableID, client, lines)
	if err != nil {
		return err
	}
	if again {
		return httpx.JSON(w, http.StatusOK, out)
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

// takeByMouth adds an order a guest gave aloud, confirmed at once by the
// waiter given. The waiter's client ID seen before answers the order it
// made, with again true.
func (s *Service) takeByMouth(ctx context.Context, by, tableID, client uuid.UUID, lines []line) (out Order, again bool, err error) {
	return s.takeOrder(ctx, by, tableID, client, lines, nil)
}

// takeOrder is takeByMouth, with what the staff pages add in the same
// transaction (their audit entry), run once the order is made.
func (s *Service) takeOrder(ctx context.Context, by, tableID, client uuid.UUID, lines []line, made func(tx db.Tx, order Order) error) (out Order, again bool, err error) {
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		existing, err := q.WaiterOrderByClient(ctx, servicedb.WaiterOrderByClientParams{SentBy: by, ClientID: client})
		if err == nil {
			again = true
			out, err = oneOrder(ctx, q, existing)
			return err
		}
		if !db.IsNoRows(err) {
			return err
		}

		items, err := price(ctx, q, table.BranchID, lines)
		if err != nil {
			return err
		}
		now := s.now()
		visit, opened, err := s.visitFor(ctx, q, table, by, now)
		if err != nil {
			return err
		}
		order, err := q.AddWaiterOrder(ctx, servicedb.AddWaiterOrderParams{
			BranchID: table.BranchID, TableID: table.ID, VisitID: visit.ID, ClientID: client,
			SentBy: by, Now: now,
		})
		if err != nil {
			return err
		}
		lines, err := addItems(ctx, q, order.ID, stateConfirmed, items)
		if err != nil {
			return err
		}
		if out, err = oneOrder(ctx, q, order); err != nil {
			return err
		}
		_, to, err := s.audience(ctx, q, table.ID, &visit.ID, uuid.Nil)
		if err != nil {
			return err
		}
		var list []events.Event
		if opened {
			list = append(list, events.Event{Kind: eventVisitOpened, BranchID: table.BranchID, TableID: table.ID, VisitID: visit.ID, To: to})
		}
		list = append(list, events.Event{Kind: eventOrderAdded, BranchID: table.BranchID, TableID: table.ID, VisitID: visit.ID, OrderID: order.ID, To: to})
		calls, err := s.answered(ctx, q, table.ID)
		if err != nil {
			return err
		}
		list = append(list, calls...)
		// The stock first: it records its own event, and an event is the
		// last step.
		if err := s.stock.Sell(ctx, tx, lines, by, now); err != nil {
			return err
		}
		if made != nil {
			if err := made(tx, out); err != nil {
				return err
			}
		}
		return s.record(ctx, tx, list...)
	})
	return out, again, err
}

// lockTable locks the table of the path, if the caller works in its branch.
func lockTable(ctx context.Context, q *servicedb.Queries, id uuid.UUID) (servicedb.LockTableRow, error) {
	table, err := q.LockTable(ctx, id)
	if db.IsNoRows(err) {
		return table, noSuchTable()
	}
	if err != nil {
		return table, err
	}
	if err := access.RequireBranch(ctx, table.BranchID); err != nil {
		return table, noSuchTable()
	}
	return table, nil
}

// visitFor returns the table's open visit, and opens one when it has none.
// The caller holds the table's lock. A new visit takes in the requests and
// the waiting orders of the table, and the phones that sent them.
func (s *Service) visitFor(ctx context.Context, q *servicedb.Queries, table servicedb.LockTableRow, by uuid.UUID, now time.Time) (servicedb.TableVisit, bool, error) {
	v, err := q.OpenVisit(ctx, table.ID)
	if err == nil {
		return v, false, nil
	}
	if !db.IsNoRows(err) {
		return v, false, err
	}
	v, err = q.AddVisit(ctx, servicedb.AddVisitParams{BranchID: table.BranchID, TableID: table.ID, Now: now, OpenedBy: by})
	if err != nil {
		return v, false, err
	}
	if err := q.RequestsJoinVisit(ctx, servicedb.RequestsJoinVisitParams{VisitID: v.ID, TableID: table.ID}); err != nil {
		return v, false, err
	}
	if err := q.PhonesJoinVisit(ctx, servicedb.PhonesJoinVisitParams{VisitID: v.ID, TableID: table.ID}); err != nil {
		return v, false, err
	}
	if err := q.OrdersJoinVisit(ctx, servicedb.OrdersJoinVisitParams{VisitID: v.ID, TableID: table.ID}); err != nil {
		return v, false, err
	}
	return v, true, nil
}

// --- Confirming -----------------------------------------------------------------

type confirmBody struct {
	Refused []refusalBody `json:"refused"`
}

type refusalBody struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason"`
}

// refusals reads the items refused, with their reasons.
func (b confirmBody) refusals() (map[uuid.UUID]string, error) {
	var v valid.Fields
	out := make(map[uuid.UUID]string, len(b.Refused))
	for i, ref := range b.Refused {
		field := fmt.Sprintf("refused.%d.", i)
		id := v.ID(field+"item_id", ref.ItemID, "an item of the order")
		if ref.Reason != reasonSoldOut && ref.Reason != reasonOther {
			v.Add(field+"reason", "invalid", `Must be "sold_out" or "other".`)
		}
		if _, twice := out[id]; twice && id != uuid.Nil {
			v.Add(field+"item_id", "duplicate", "This item is already refused above.")
		}
		out[id] = ref.Reason
	}
	if err := v.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// confirmOrder confirms a guest's order, refusing some items or none.
func (s *Service) confirmOrder(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	id, err := access.PathID(r, "order_id")
	if err != nil {
		return err
	}
	var body confirmBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	refused, err := body.refusals()
	if err != nil {
		return err
	}

	var out Order
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		// The order's table never changes, so it is read before the table
		// is locked: the table first, then its orders, as every change of
		// a table locks them.
		found, err := q.GetOrder(ctx, id)
		if db.IsNoRows(err) {
			return noSuchOrder()
		}
		if err != nil {
			return err
		}
		if err := access.RequireBranch(ctx, found.BranchID); err != nil {
			return noSuchOrder()
		}
		table, err := lockTable(ctx, q, found.TableID)
		if err != nil {
			return err
		}
		order, err := q.LockOrder(ctx, id)
		if err != nil {
			return err
		}
		if order.State != stateWaiting {
			return alreadyHandled()
		}
		if err := checkRefusals(ctx, q, []servicedb.Order{order}, refused); err != nil {
			return err
		}
		c := &confirming{s: s, q: q, tx: tx, table: table, by: a.StaffID, now: s.now()}
		if err := c.confirm(ctx, order, refused); err != nil {
			return err
		}
		if out, err = oneOrder(ctx, q, c.handled[0].order); err != nil {
			return err
		}
		return c.finish(ctx)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// confirmTable confirms every waiting order of a table, as confirmOrder
// does each.
func (s *Service) confirmTable(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	tableID, err := access.PathID(r, "table_id")
	if err != nil {
		return err
	}
	var body confirmBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	refused, err := body.refusals()
	if err != nil {
		return err
	}

	var out TableService
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := lockTable(ctx, q, tableID)
		if err != nil {
			return err
		}
		waiting, err := q.LockWaitingOrders(ctx, table.ID)
		if err != nil {
			return err
		}
		if err := checkRefusals(ctx, q, waiting, refused); err != nil {
			return err
		}
		c := &confirming{s: s, q: q, tx: tx, table: table, by: a.StaffID, now: s.now()}
		for _, order := range waiting {
			if err := c.confirm(ctx, order, refused); err != nil {
				return err
			}
		}
		t, err := q.GetTable(ctx, table.ID)
		if err != nil {
			return err
		}
		if out, err = readTable(ctx, q, t); err != nil {
			return err
		}
		return c.finish(ctx)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func noSuchOrder() error { return apierr.NotFound("There is no such order in your branch.") }

func alreadyHandled() error {
	return apierr.Conflict(CodeOrderAlreadyHandled, "Somebody confirmed or refused this order first.")
}

// checkRefusals checks that every item refused is an item of the orders.
func checkRefusals(ctx context.Context, q *servicedb.Queries, orders []servicedb.Order, refused map[uuid.UUID]string) error {
	if len(refused) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(orders))
	for i, o := range orders {
		ids[i] = o.ID
	}
	items, err := q.OrderItems(ctx, ids)
	if err != nil {
		return err
	}
	var v valid.Fields
	for id := range refused {
		if !slices.ContainsFunc(items, func(it servicedb.OrderItem) bool { return it.ID == id }) {
			v.Add("refused", "not_found", "An item refused is not an item of the order: "+id.String()+".")
		}
	}
	return v.Err()
}

// confirming is one confirmation, of one order or of a table's: it gathers
// what to record at the end.
type confirming struct {
	s     *Service
	q     *servicedb.Queries
	tx    db.Tx
	table servicedb.LockTableRow
	by    uuid.UUID
	now   time.Time

	visit   *servicedb.TableVisit
	opened  bool
	handled []handled
	soldOut []uuid.UUID // the menu items refused as sold out
	sold    []uuid.UUID // the lines confirmed: the stock follows them
}

// handled is an order confirmed or refused, and its request that ended
// (uuid.Nil for none).
type handled struct {
	order   servicedb.Order
	request uuid.UUID
}

// confirm confirms one waiting order, locked, refusing the items named.
func (c *confirming) confirm(ctx context.Context, order servicedb.Order, refused map[uuid.UUID]string) error {
	q := c.q
	items, err := q.OrderItems(ctx, []uuid.UUID{order.ID})
	if err != nil {
		return err
	}
	// A line the waiter app took off before (refused, as "removed") stays so.
	all := true
	for _, it := range items {
		if it.State != stateWaiting {
			continue
		}
		reason, ok := refused[it.ID]
		if !ok {
			all = false
			continue
		}
		if err := q.RefuseItem(ctx, servicedb.RefuseItemParams{Reason: reason, ID: it.ID}); err != nil {
			return err
		}
		if reason == reasonSoldOut && !slices.Contains(c.soldOut, it.ItemID) {
			c.soldOut = append(c.soldOut, it.ItemID)
		}
	}

	// A refused order keeps the visit it is in: the one it was sent into, or
	// the one this confirmation opened.
	state, visit := stateRefused, order.VisitID
	if c.visit != nil {
		visit = &c.visit.ID
	}
	if !all {
		// Confirming opens the table's visit when it has none.
		if c.visit == nil {
			v, opened, err := c.s.visitFor(ctx, q, c.table, c.by, c.now)
			if err != nil {
				return err
			}
			c.visit, c.opened = &v, opened
		}
		confirmed, err := q.ConfirmItems(ctx, order.ID)
		if err != nil {
			return err
		}
		c.sold = append(c.sold, confirmed...)
		state, visit = stateConfirmed, &c.visit.ID
		if order.GuestDeviceID != nil {
			err := q.AttachPhoneToVisit(ctx, servicedb.AttachPhoneToVisitParams{VisitID: c.visit.ID, ID: *order.GuestDeviceID, TableID: order.TableID})
			if err != nil {
				return err
			}
		}
	}
	done, err := q.HandleOrder(ctx, servicedb.HandleOrderParams{State: state, VisitID: visit, HandledBy: c.by, Now: c.now, ID: order.ID})
	if db.IsNoRows(err) {
		return alreadyHandled()
	}
	if err != nil {
		return err
	}
	h := handled{order: done}
	h.request, err = q.EndOrderRequest(ctx, servicedb.EndOrderRequestParams{Now: c.now, EndedBy: c.by, OrderID: order.ID})
	if err != nil && !db.IsNoRows(err) {
		return err
	}
	c.handled = append(c.handled, h)
	return nil
}

// finish marks the items refused as sold out on the menu (point 13), takes
// what the lines confirmed use off the stock, and records the events.
func (c *confirming) finish(ctx context.Context) error {
	s, table := c.s, c.table
	slices.SortFunc(c.soldOut, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	var marked []uuid.UUID
	for _, item := range c.soldOut {
		id, err := c.q.MarkSoldOut(ctx, item)
		if db.IsNoRows(err) {
			continue // already sold out
		}
		if err != nil {
			return err
		}
		marked = append(marked, id)
		err = s.audit.Record(ctx, c.tx, audit.Entry{
			Action: actionSoldOut, ThingType: thingMenuItem, ThingID: id, BranchID: table.BranchID,
			Details: audit.Details{}.Change("sold_out", false, true),
		})
		if err != nil {
			return err
		}
	}

	var list []events.Event
	if c.opened {
		_, to, err := s.audience(ctx, c.q, table.ID, &c.visit.ID, uuid.Nil)
		if err != nil {
			return err
		}
		list = append(list, events.Event{Kind: eventVisitOpened, BranchID: table.BranchID, TableID: table.ID, VisitID: c.visit.ID, To: to})
	}
	for _, h := range c.handled {
		o := h.order
		_, to, err := s.audience(ctx, c.q, table.ID, o.VisitID, deref(o.GuestDeviceID))
		if err != nil {
			return err
		}
		kind := eventOrderConfirmed
		if o.State == stateRefused {
			kind = eventOrderRefused
		}
		e := events.Event{Kind: kind, BranchID: table.BranchID, TableID: table.ID, VisitID: deref(o.VisitID), OrderID: o.ID, To: to}
		list = append(list, e)
		if h.request != uuid.Nil {
			e.Kind, e.RequestID = eventRequestEnded, h.request
			list = append(list, e)
		}
	}
	if len(marked) > 0 {
		list = append(list, events.Event{Kind: eventMenuChanged, BranchID: table.BranchID, To: events.Audience{AllWaiters: true, AllGuests: true}})
	}
	calls, err := s.answered(ctx, c.q, table.ID)
	if err != nil {
		return err
	}
	list = append(list, calls...)
	// The stock first: it records its own event, and an event is the last
	// step.
	if len(c.sold) > 0 {
		if err := s.stock.Sell(ctx, c.tx, c.sold, c.by, c.now); err != nil {
			return err
		}
	}
	return s.record(ctx, c.tx, list...)
}

// --- Cancelling -----------------------------------------------------------------

type cancelBody struct {
	Reason   string `json:"reason"`
	Quantity *int64 `json:"quantity"`
}

// cancelItem takes a confirmed item off the bill. It stays, marked. With a
// quantity less than the item's, only that many come off: the item stays
// confirmed with the rest, as when the waiter app takes some of a line off,
// and the log says how many it went from and to, and why.
//
// It asks paying first, as the waiter app's change of a line does
// (GOO-172): an item of a visit already paid or closed unpaid is
// visit_already_settled; a cancel that would leave less owed than was paid
// is already_paid; and once it is cancelled, paying tells the bill's payee
// (bill.changed) and settles a bill paid in part that now owes nothing.
func (s *Service) cancelItem(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	id, err := access.PathID(r, "order_item_id")
	if err != nil {
		return err
	}
	var body cancelBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	reason := v.Text("reason", body.Reason, maxReason)
	if reason == "" {
		v.Add("reason", "required", "Say why.")
	}
	if body.Quantity != nil {
		v.Range("quantity", *body.Quantity, 1, maxAppQuantity)
	}
	if err := v.Err(); err != nil {
		return err
	}

	var out Order
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		// The table first, as every change of a table's bill takes it, and
		// then the item.
		place, err := q.ItemTable(ctx, id)
		if db.IsNoRows(err) {
			return noSuchItem()
		}
		if err != nil {
			return err
		}
		if err := access.RequireBranch(ctx, place.BranchID); err != nil {
			return noSuchItem()
		}
		table, err := lockTable(ctx, q, place.TableID)
		if err != nil {
			return err
		}
		item, err := q.LockLine(ctx, id)
		if err != nil {
			return err
		}
		order, err := q.GetOrder(ctx, item.OrderID)
		if err != nil {
			return err
		}
		if order.TableID != table.ID {
			return apierr.Conflict(apierr.CodeConflict, "The guests moved to another table as this was cancelled: try again.")
		}
		if item.State != stateConfirmed {
			return apierr.Conflict(apierr.CodeConflict, "Only a confirmed item is cancelled; this one is "+item.State+".")
		}
		// left is how many of it stay on the bill: none when it is
		// cancelled whole.
		left := int32(0)
		if body.Quantity != nil {
			if *body.Quantity > int64(item.Quantity) {
				var v valid.Fields
				v.Range("quantity", *body.Quantity, 1, int64(item.Quantity))
				return v.Err()
			}
			left = item.Quantity - int32(*body.Quantity)
		}
		visit, err := q.GetVisit(ctx, deref(order.VisitID))
		if err != nil {
			return err
		}
		if visit.State != visitOpen && visit.State != visitBill {
			return apierr.Conflict(CodeVisitAlreadySettled, "The visit is already paid, or closed unpaid: its bill no longer changes.")
		}
		owed, err := s.bills.Left(ctx, tx, visit.ID)
		if err != nil {
			return err
		}
		if int64(item.Quantity-left)*item.UnitPriceCents > owed {
			return apierr.Conflict(CodeAlreadyPaid, "The bill would be less than what is paid already.")
		}

		now := s.now()
		details := audit.Details{}.Change("state", stateConfirmed, stateCancelled).Change("reason", nil, reason)
		if left > 0 {
			details = audit.Details{}.Change("quantity", item.Quantity, left).Change("reason", nil, reason)
			err = q.SetQuantity(ctx, servicedb.SetQuantityParams{Quantity: left, ID: id})
		} else {
			err = q.CancelItem(ctx, servicedb.CancelItemParams{CancelledBy: a.StaffID, Now: now, Reason: reason, ID: id})
		}
		if err != nil {
			return err
		}
		if out, err = oneOrder(ctx, q, order); err != nil {
			return err
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action: actionItemCancelled, ThingType: thingOrderItem, ThingID: id, BranchID: order.BranchID, Details: details,
		})
		if err != nil {
			return err
		}
		// What it took comes back.
		if err := s.stock.PutBack(ctx, tx, id, item.Quantity, left, a.StaffID, now); err != nil {
			return err
		}
		billed, err := s.bills.Changed(ctx, tx, visit.ID, a.StaffID)
		if err != nil {
			return err
		}
		_, to, err := s.audience(ctx, q, order.TableID, order.VisitID, uuid.Nil)
		if err != nil {
			return err
		}
		// The events, the last step.
		cancelled := events.Event{
			Kind: eventItemCancelled, BranchID: order.BranchID, TableID: order.TableID,
			VisitID: deref(order.VisitID), OrderID: order.ID, To: to,
		}
		return s.record(ctx, tx, append([]events.Event{cancelled}, billed...)...)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func noSuchItem() error { return apierr.NotFound("There is no such order item in your branch.") }

// --- A table now ------------------------------------------------------------------

// tableService answers a table now.
func (s *Service) tableService(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := access.PathID(r, "table_id")
	if err != nil {
		return err
	}
	var out TableService
	err = s.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		t, err := q.GetTable(ctx, id)
		if db.IsNoRows(err) {
			return noSuchTable()
		}
		if err != nil {
			return err
		}
		if err := access.RequireBranch(ctx, t.BranchID); err != nil {
			return noSuchTable()
		}
		out, err = readTable(ctx, q, t)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// --- Who is told ------------------------------------------------------------------

// audience is who receives an event of a table: its waiter in the open
// shift and those who help at it, or every waiter when it has no waiter;
// and the phones of its visit, with the phone given (uuid.Nil for none). It
// returns the table's waiter too.
func (s *Service) audience(ctx context.Context, q *servicedb.Queries, table uuid.UUID, visit *uuid.UUID, phone uuid.UUID) (*uuid.UUID, events.Audience, error) {
	var to events.Audience
	var waiter *uuid.UUID
	row, err := q.TableWaiter(ctx, table)
	switch {
	case err == nil:
		waiter = &row.ID
		helpers, err := q.TableHelpers(ctx, table)
		if err != nil {
			return nil, to, err
		}
		to.Waiters = append([]uuid.UUID{row.ID}, helpers...)
	case db.IsNoRows(err):
		to.AllWaiters = true
	default:
		return nil, to, err
	}
	if visit != nil {
		phones, err := q.VisitPhones(ctx, *visit)
		if err != nil {
			return nil, to, err
		}
		to.Guests = phones
	} else {
		// Before the table has a visit, every phone there sees its orders
		// (the website's handoff, C5).
		phones, err := q.WaitingPhones(ctx, servicedb.WaitingPhonesParams{TableID: table, Since: s.now().Add(-codeLasts)})
		if err != nil {
			return nil, to, err
		}
		to.Guests = phones
	}
	if phone != uuid.Nil && !slices.Contains(to.Guests, phone) {
		to.Guests = append(to.Guests, phone)
	}
	return waiter, to, nil
}

// record writes the events, in order.
func (s *Service) record(ctx context.Context, tx db.Tx, list ...events.Event) error {
	for _, e := range list {
		if err := s.events.Record(ctx, tx, e); err != nil {
			return err
		}
	}
	return nil
}
