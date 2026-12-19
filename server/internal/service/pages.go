package service

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/service/servicedb"
)

// The staff pages' Live actions on orders (docs/WEB-LIVE-REPORTS.md, stage
// A), for package liveboard. They follow the waiter app's rules, and tell
// every screen as the waiter app's actions do.

const (
	actionOrderAdded = "order.added"
	actionItemsMoved = "order_items.moved"
	thingOrder       = "order"
)

// NewLine is a dish ordered from the staff pages. The server prices it.
type NewLine struct {
	Item     uuid.UUID
	Size     *uuid.UUID
	Options  []uuid.UUID
	Quantity int32
}

// AddForTable adds an order to the table, confirmed at once in by's name,
// as the waiter app's order "by mouth" does, and audits it (order.added).
// client makes a retry the same order.
func (s *Service) AddForTable(ctx context.Context, by, tableID, client uuid.UUID, lines []NewLine) error {
	if len(lines) == 0 || len(lines) > maxLines {
		return apierr.Validation(apierr.Field{Field: "lines", Code: "invalid", Message: "An order has from 1 to 50 lines."})
	}
	var v valid.Fields
	in := make([]line, len(lines))
	for i, l := range lines {
		if l.Quantity < 1 || l.Quantity > maxAppQuantity {
			v.Add(fmt.Sprintf("lines.%d.qty", i), "invalid", "A number from 1 to 99.")
		}
		in[i] = line{item: l.Item, size: l.Size, options: l.Options, quantity: l.Quantity}
	}
	if err := v.Err(); err != nil {
		return err
	}
	_, _, err := s.takeOrder(ctx, by, tableID, client, in, func(tx db.Tx, o Order) error {
		branch, err := servicedb.New(tx).LockTable(ctx, tableID)
		if err != nil {
			return err
		}
		return s.audit.Record(ctx, tx, audit.Entry{
			Action: actionOrderAdded, ThingType: thingOrder, ThingID: o.ID, BranchID: branch.BranchID,
			Details: audit.Details{"table_id": tableID, "total_cents": o.TotalCents},
		})
	})
	return err
}

// Moved is some of one line of an order: Line is its place among the
// order's shown lines (ShownLines), from 0.
type Moved struct {
	Order    uuid.UUID
	Line     int
	Quantity int32
}

// MoveItems takes some of the table's confirmed lines to another table. They
// leave its visit and join the other table's open visit (opened if it has
// none) as a new order for each order they come from, with its code, its
// prices and its waiter's confirmation. The stock they took is given back
// and taken again by the new lines, so that the stock follows them. A table
// paying with another, and a line already paid for, cannot move.
func (s *Service) MoveItems(ctx context.Context, by, fromID, toID uuid.UUID, moves []Moved) error {
	if len(moves) == 0 || len(moves) > maxLines {
		return apierr.Validation(apierr.Field{Field: "lines", Code: "invalid", Message: "From 1 to 50 lines."})
	}
	if fromID == toID {
		return apierr.Validation(apierr.Field{Field: "to", Code: "same", Message: "The items are at this table already."})
	}
	return s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		// Both tables, always in the same order, so that two moves never
		// wait for each other.
		first, second := fromID, toID
		if second.String() < first.String() {
			first, second = second, first
		}
		locked := map[uuid.UUID]servicedb.LockTableRow{}
		for _, id := range []uuid.UUID{first, second} {
			t, err := lockTable(ctx, q, id)
			if err != nil {
				if id == toID {
					return apierr.Validation(apierr.Field{Field: "to", Code: "not_found", Message: "There is no such table in this branch."})
				}
				return err
			}
			locked[id] = t
		}
		from, to := locked[fromID], locked[toID]
		if from.BranchID != to.BranchID {
			return apierr.Validation(apierr.Field{Field: "to", Code: "not_found", Message: "There is no such table in this branch."})
		}
		visit, err := q.OpenVisit(ctx, from.ID)
		if db.IsNoRows(err) {
			return apierr.Conflict(CodeVisitAlreadySettled, "The table has no open bill.")
		}
		if err != nil {
			return err
		}
		for _, v := range []uuid.UUID{visit.ID} {
			together, err := q.PaysTogether(ctx, v)
			if err != nil {
				return err
			}
			if together {
				return apierr.Conflict(CodePayingTogether, "The table pays with another table: its items stay.")
			}
		}
		if other, err := q.OpenVisit(ctx, to.ID); err == nil {
			together, err := q.PaysTogether(ctx, other.ID)
			if err != nil {
				return err
			}
			if together {
				return apierr.Conflict(CodePayingTogether, "The other table pays with another table.")
			}
		} else if !db.IsNoRows(err) {
			return err
		}

		// What moves, by the order it comes from, in the order asked.
		type take struct {
			item servicedb.OrderItem
			qty  int32
		}
		var orderIDs []uuid.UUID
		takes := map[uuid.UUID][]take{}
		orders := map[uuid.UUID]servicedb.Order{}
		var amount int64
		for i, m := range moves {
			field := fmt.Sprintf("lines.%d", i)
			o, ok := orders[m.Order]
			if !ok {
				o, err = q.GetOrder(ctx, m.Order)
				if db.IsNoRows(err) || err == nil && (o.VisitID == nil || *o.VisitID != visit.ID) {
					return apierr.Validation(apierr.Field{Field: field + ".order_id", Code: "not_found", Message: "There is no such order on this table's bill."})
				}
				if err != nil {
					return err
				}
				if o.State != stateConfirmed {
					return apierr.Validation(apierr.Field{Field: field + ".order_id", Code: "not_confirmed", Message: "Only a confirmed order's items move."})
				}
				orders[m.Order] = o
				orderIDs = append(orderIDs, o.ID)
			}
			shown, err := q.ShownLines(ctx, o.ID)
			if err != nil {
				return err
			}
			if m.Line < 0 || m.Line >= len(shown) || shown[m.Line].State != stateConfirmed {
				return apierr.Validation(apierr.Field{Field: field + ".line", Code: "not_found", Message: "There is no such line on the order."})
			}
			item := shown[m.Line]
			already := int32(0)
			for _, t := range takes[o.ID] {
				if t.item.ID == item.ID {
					already += t.qty
				}
			}
			if m.Quantity < 1 || already+m.Quantity > item.Quantity {
				return apierr.Validation(apierr.Field{Field: field + ".qty", Code: "invalid", Message: fmt.Sprintf("From 1 to %d.", item.Quantity-already)})
			}
			takes[o.ID] = append(takes[o.ID], take{item: item, qty: m.Quantity})
			amount += int64(m.Quantity) * item.UnitPriceCents
		}
		owed, err := s.bills.Left(ctx, tx, visit.ID)
		if err != nil {
			return err
		}
		if amount > owed {
			return apierr.Conflict(CodeAlreadyPaid, "Some of these items are paid for already: they stay.")
		}

		now := s.now()
		target, opened, err := s.visitFor(ctx, q, to, by, now)
		if err != nil {
			return err
		}
		var made []uuid.UUID
		var newOrders []uuid.UUID
		var moved []map[string]any
		for _, id := range orderIDs {
			o := orders[id]
			// The lines taken, each once, with how many of it.
			var items []uuid.UUID
			count := map[uuid.UUID]int32{}
			byID := map[uuid.UUID]servicedb.OrderItem{}
			for _, t := range takes[id] {
				if _, seen := count[t.item.ID]; !seen {
					items = append(items, t.item.ID)
				}
				count[t.item.ID] += t.qty
				byID[t.item.ID] = t.item
			}
			n, err := q.AddMovedOrder(ctx, servicedb.AddMovedOrderParams{
				BranchID: from.BranchID, TableID: to.ID, VisitID: target.ID, ClientID: uuid.New(),
				SentBy: by, Now: now, HandledBy: o.HandledBy, Code: o.Code, DayNumber: o.DayNumber,
			})
			if err != nil {
				return err
			}
			newOrders = append(newOrders, n.ID)
			for pos, itemID := range items {
				it, qty := byID[itemID], count[itemID]
				left := it.Quantity - qty
				if left > 0 {
					err = q.SetQuantity(ctx, servicedb.SetQuantityParams{Quantity: left, ID: it.ID})
				} else {
					err = q.CancelItem(ctx, servicedb.CancelItemParams{
						CancelledBy: by, Now: now, Reason: "Moved to another table", ID: it.ID,
					})
				}
				if err != nil {
					return err
				}
				if err := s.stock.PutBack(ctx, tx, it.ID, it.Quantity, left, by, now); err != nil {
					return err
				}
				newID, err := q.AddItem(ctx, servicedb.AddItemParams{
					OrderID: n.ID, Position: int32(pos), ItemID: it.ItemID, SizeID: it.SizeID, Name: it.Name, NameAm: it.NameAm,
					SizeName: it.SizeName, SizeNameAm: it.SizeNameAm, Options: it.Options, Quantity: qty,
					UnitPriceCents: it.UnitPriceCents, Note: it.Note, State: stateConfirmed,
				})
				if err != nil {
					return err
				}
				made = append(made, newID)
				moved = append(moved, map[string]any{"order_item_id": it.ID, "quantity": qty})
			}
		}
		if err := s.stock.Sell(ctx, tx, made, by, now); err != nil {
			return err
		}
		err = s.audit.Record(ctx, tx, audit.Entry{
			Action: actionItemsMoved, ThingType: thingTable, ThingID: from.ID, BranchID: from.BranchID,
			Details: audit.Details{"to_table_id": to.ID, "amount_cents": amount, "lines": moved},
		})
		if err != nil {
			return err
		}

		// The events, the last step.
		var list []events.Event
		_, toFrom, err := s.audience(ctx, q, from.ID, &visit.ID, uuid.Nil)
		if err != nil {
			return err
		}
		for _, id := range orderIDs {
			list = append(list, events.Event{Kind: eventOrderChanged, BranchID: from.BranchID, TableID: from.ID, VisitID: visit.ID, OrderID: id, To: toFrom})
		}
		billed, err := s.bills.Changed(ctx, tx, visit.ID, by)
		if err != nil {
			return err
		}
		list = append(list, billed...)
		_, toTo, err := s.audience(ctx, q, to.ID, &target.ID, uuid.Nil)
		if err != nil {
			return err
		}
		if opened {
			list = append(list, events.Event{Kind: eventVisitOpened, BranchID: to.BranchID, TableID: to.ID, VisitID: target.ID, To: toTo})
		}
		for _, id := range newOrders {
			list = append(list, events.Event{Kind: eventOrderAdded, BranchID: to.BranchID, TableID: to.ID, VisitID: target.ID, OrderID: id, To: toTo})
		}
		if !opened {
			more, err := s.bills.Changed(ctx, tx, target.ID, by)
			if err != nil {
				return err
			}
			list = append(list, more...)
		}
		return s.record(ctx, tx, slices.Clip(list)...)
	})
}
