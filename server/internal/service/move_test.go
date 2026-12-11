package service_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/service"
)

// The guests at Dawit's table 1 move to table 4, which has no waiter: their
// visit, the order that waits and their call go with them, their phone
// keeps working there, and Dawit keeps serving them.
func TestTheAppMovesGuests(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	first := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.app(c.dawit, "POST", "/tables/"+c.table[1].String()+"/orders/"+first.ID.String()+"/confirm", "", nil, 204)
	waiting := c.sendOrder(p, order(line(c.macchiato, 1, &c.small)))
	c.call(p, "call", 200)
	move := func(from int) string { return "/tables/" + c.table[from].String() + "/move" }
	to := func(id uuid.UUID) map[string]any { return map[string]any{"to_table_id": id.String()} }

	c.app(c.dawit, "POST", move(1), "", map[string]any{}, 400).refused(apierr.CodeBadRequest)
	c.app(c.dawit, "POST", move(1), "", map[string]any{"to_table_id": "x"}, 404).refused(service.CodeNoTable)
	c.app(c.dawit, "POST", move(1), "", to(c.piassaTable), 404).refused(service.CodeNoTable)
	c.app(c.hana, "POST", move(1), "", to(c.table[4]), 404).refused(service.CodeNoTable)
	c.app(c.dawit, "POST", move(1), "", to(c.table[1]), 409).refused(service.CodeSameTable)
	c.app(c.dawit, "POST", move(2), "", to(c.table[1]), 409).refused(service.CodeNotFree)

	before := c.lastEvent()
	c.app(c.dawit, "POST", move(1), "", to(c.table[4]), 204)
	one, four := c.tableNow(c.sara, 1), c.tableNow(c.sara, 4)
	if one.Visit != nil || len(one.Orders) != 0 || len(one.Requests) != 0 {
		t.Errorf("table 1 is not free: %+v", one)
	}
	if four.Visit == nil || len(four.Orders) != 2 || len(four.Requests) != 2 || !slices.Contains(four.HelperIDs, c.dawit.StaffID) {
		t.Fatalf("table 4 = %+v", four)
	}
	for _, r := range four.Requests {
		if r.WaiterID != nil {
			t.Errorf("a request of table 4, which has no waiter, goes to %v", r.WaiterID)
		}
	}
	// The guests' phone follows them: it sees table 4, and orders there.
	if v := c.visitOf(p); v.Table.Number != 4 || v.Visit == nil || len(v.Orders) != 2 {
		t.Errorf("the phone sees %+v", v)
	}
	more := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	if got := c.orderOf(4, more.ID); got.State != "waiting" {
		t.Errorf("the next order: %+v", got)
	}
	if got := c.orderOf(4, waiting.ID); got.State != "waiting" {
		t.Errorf("the order that waited: %+v", got)
	}
	if got := kinds(c.eventsAfter(before)); !slices.Equal(got[:3], []string{"visit.moved", "visit.moved", "tables.changed"}) {
		t.Errorf("events = %v", got)
	}
	if got := c.audit(); !slices.Contains(got, "table.guests_moved "+c.table[1].String()+" by "+c.dawit.StaffID.String()) {
		t.Errorf("audit = %v", got)
	}

	// Paying together, they move only once that is undone.
	other := uuid.New()
	c.exec(`INSERT INTO pay_groups (id, branch_id, made_by, made_at) VALUES ($1, $2, $3, now())`, other, c.bole, c.dawit.StaffID)
	c.exec(`INSERT INTO pay_group_visits (pay_group_id, branch_id, visit_id, position) VALUES ($1, $2, $3, 0)`, other, c.bole, four.Visit.ID)
	c.app(c.dawit, "POST", move(4), "", to(c.table[2]), 409).refused(service.CodePayingTogether)
}
