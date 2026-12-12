package reports_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/reports"
)

// logChange writes an entry of the log about a thing, as package menus
// would, and returns its ID.
func (n *night) logChange(at time.Time, branch *uuid.UUID, action string, thing uuid.UUID, details string) uuid.UUID {
	n.t.Helper()
	var id uuid.UUID
	err := n.db.QueryRow(context.Background(),
		`INSERT INTO audit_log (at, staff_id, staff_name, staff_role, branch_id, action, thing_type, thing_id, details)
		 VALUES ($1, $2, 'Meron', 'manager', $3, $4, split_part($4, '.', 1), $5, $6::jsonb) RETURNING id`,
		at, n.testDay.manager, branch, action, thing, details).Scan(&id)
	if err != nil {
		n.t.Fatal(err)
	}
	return id
}

// menu adds a menu with one item, and returns the menu's and the item's
// IDs. A nil branch is a shared menu.
func (n *night) menu(branch *uuid.UUID, item string, price int64) (menu, itemID uuid.UUID) {
	n.t.Helper()
	menu, itemID = uuid.New(), uuid.New()
	n.exec(`INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Menu')`, menu, branch)
	n.exec(`INSERT INTO menu_categories (id, menu_id, name) VALUES ($1, $1, 'Food')`, menu)
	n.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, price_cents) VALUES ($1, $2, $2, $3, $4)`, itemID, menu, item, price)
	return menu, itemID
}

// The owner's list of price changes: newest first, each named as it was
// then, a shared menu's with no branch.
func TestThePriceChanges(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	ctx := context.Background()
	bole, piassa := &n.bole, &n.piassa
	var tibs uuid.UUID
	if err := n.db.QueryRow(ctx, `SELECT id FROM menu_items WHERE name = 'Tibs'`).Scan(&tibs); err != nil {
		t.Fatal(err)
	}
	// Bole serves the shared menu with coffee, a large size and milk; the
	// juice's shared menu is nobody's. Piassa has its own shiro.
	shared, coffee := n.menu(nil, "Coffee", 3000)
	_, juice := n.menu(nil, "Juice", 6000)
	_, shiro := n.menu(piassa, "Shiro", 9000)
	n.exec(`UPDATE menus SET source_menu_id = $1 WHERE branch_id = $2`, shared, n.bole)
	large, milk := uuid.New(), uuid.New()
	n.exec(`INSERT INTO item_sizes (id, menu_id, item_id, name, price_cents) VALUES ($1, $2, $3, 'Big', 3500)`, large, shared, coffee)
	n.exec(`INSERT INTO item_options (id, menu_id, item_id, name, extra_price_cents) VALUES ($1, $2, $3, 'Milk', 500)`, milk, shared, coffee)
	n.exec(`UPDATE menu_items SET name = 'Special tibs' WHERE id = $1`, tibs)

	yesterday := n.logChange(dayFrom.Add(-time.Hour), bole, "menu_item.updated", tibs, `{"price_cents": {"from": 40000, "to": 43000}}`)
	tibsPrice := n.logChange(at(9, 0), bole, "menu_item.updated", tibs, `{"price_cents": {"from": 43000, "to": 45000}}`)
	n.logChange(at(10, 0), bole, "menu_item.updated", tibs, `{"name": {"from": "Tibs", "to": "Special tibs"}}`)
	n.logChange(at(10, 30), bole, "menu_item.created", uuid.New(), `{"price_cents": {"from": null, "to": 9000}}`)
	largePrice := n.logChange(at(11, 0), nil, "item_size.updated", large, `{"price_cents": {"from": 3000, "to": 3500}}`)
	juicePrice := n.logChange(at(11, 30), nil, "menu_item.updated", juice, `{"price_cents": {"from": 5000, "to": 6000}}`)
	n.logChange(at(12, 0), nil, "item_size.updated", large, `{"name": {"from": "Large", "to": "Big"}}`)
	shiroPrice := n.logChange(at(12, 30), piassa, "menu_item.updated", shiro, `{"price_cents": {"from": 8000, "to": 9000}}`)
	// Renamed and repriced at once: it is called by its new name.
	milkPrice := n.logChange(at(13, 0), nil, "item_option.updated", milk,
		`{"name": {"from": "Cream", "to": "Milk"}, "extra_price_cents": {"from": 0, "to": 500}}`)
	n.clock.Set(at(16, 0))

	str := func(s string) *string { return &s }
	change := func(id uuid.UUID, at time.Time, branch *uuid.UUID, thingType string, thing uuid.UUID, item string, part *string, from, to int64) reports.PriceChange {
		return reports.PriceChange{AuditID: id, At: at, BranchID: branch, ThingType: thingType, ThingID: thing,
			ItemName: item, PartName: part, FromCents: from, ToCents: to, StaffID: n.testDay.manager, StaffName: "Meron"}
	}
	want := map[uuid.UUID]reports.PriceChange{
		yesterday:  change(yesterday, dayFrom.Add(-time.Hour), bole, "menu_item", tibs, "Tibs", nil, 40000, 43000),
		tibsPrice:  change(tibsPrice, at(9, 0), bole, "menu_item", tibs, "Tibs", nil, 43000, 45000),
		largePrice: change(largePrice, at(11, 0), nil, "item_size", large, "Coffee", str("Large"), 3000, 3500),
		juicePrice: change(juicePrice, at(11, 30), nil, "menu_item", juice, "Juice", nil, 5000, 6000),
		shiroPrice: change(shiroPrice, at(12, 30), piassa, "menu_item", shiro, "Shiro", nil, 8000, 9000),
		milkPrice:  change(milkPrice, at(13, 0), nil, "item_option", milk, "Coffee", str("Milk"), 0, 500),
	}

	for _, c := range []struct {
		query string
		want  []uuid.UUID
	}{
		{"", []uuid.UUID{milkPrice, shiroPrice, juicePrice, largePrice, tibsPrice}},
		{"?branch_id=" + n.bole.String(), []uuid.UUID{milkPrice, largePrice, tibsPrice}},
		{"?branch_id=" + n.piassa.String(), []uuid.UUID{shiroPrice}},
		{"?branch_id=" + n.bole.String() + "&from=2026-06-03", []uuid.UUID{milkPrice, largePrice, tibsPrice, yesterday}},
		{"?from=2026-06-05&to=2026-06-05", nil},
	} {
		a := n.get(owner(), "/reports/price-changes"+c.query)
		if a.status != 200 {
			t.Fatalf("%s: %d %s", c.query, a.status, a.body)
		}
		var got reports.PriceChangeList
		a.decode(t, &got)
		if len(got.Changes) != len(c.want) {
			t.Errorf("%q: %d changes, want %d: %+v", c.query, len(got.Changes), len(c.want), got.Changes)
			continue
		}
		for i, id := range c.want {
			if !samePriceChange(got.Changes[i], want[id]) {
				t.Errorf("%q: change %d is\n %+v\nwant\n %+v", c.query, i, got.Changes[i], want[id])
			}
		}
	}

	if a := n.get(n.manager, "/reports/price-changes"); a.status != 403 {
		t.Errorf("a manager: %d %s", a.status, a.body)
	}
	if a := n.get(owner(), "/reports/price-changes?branch_id="+uuid.NewString()); a.status != 404 {
		t.Errorf("no such branch: %d %s", a.status, a.body)
	}
}

func samePriceChange(a, b reports.PriceChange) bool {
	if !a.At.Equal(b.At) {
		return false
	}
	a.At, b.At = time.Time{}, time.Time{}
	return sameJSON(a, b)
}
