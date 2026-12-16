package service_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/service"
)

func (c *cafe) basketOf(p *phone) service.GuestBasket {
	c.t.Helper()
	return c.visitOf(p).Basket
}

func (c *cafe) pick(p *phone, body map[string]any) service.GuestBasket {
	c.t.Helper()
	var b service.GuestBasket
	c.guest(p, "POST", "/guest/basket/lines", body, 200).decode(&b)
	return b
}

func sendBasket(client uuid.UUID, version int64) map[string]any {
	return map[string]any{"client_id": client, "version": version}
}

// The website's handoff of 16 December 2026, C3: every phone at a table
// sees one basket, changes it, and any of them sends it, once.
func TestATablesSharedBasket(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	q, _ := c.join(nil, c.sticker[1])
	other, _ := c.join(nil, c.sticker[2])
	both := []uuid.UUID{c.phoneID(p), c.phoneID(q)}
	if both[1].String() < both[0].String() {
		both[0], both[1] = both[1], both[0]
	}

	// p picks Tibs: both phones see it, and only the phones are told.
	start := c.lastEvent()
	b := c.pick(p, line(c.tibs, 1, nil))
	if len(b.Lines) != 1 || !b.Lines[0].Mine || b.Lines[0].Name != "Tibs" || b.TotalCents != 48000 || b.Version != 1 {
		t.Fatalf("p's basket: %+v", b)
	}
	if got := c.eventsAfter(start); len(got) != 1 || got[0].Kind != "basket.changed" || !reflect.DeepEqual(got[0].Guests, both) ||
		len(got[0].Waiters) != 0 || got[0].AllWaiters || got[0].AllGuests {
		t.Errorf("the events: %+v", got)
	}
	if seen := c.basketOf(q); len(seen.Lines) != 1 || seen.Lines[0].Mine || seen.Version != 1 {
		t.Errorf("q sees %+v", seen)
	}
	if seen := c.basketOf(other); len(seen.Lines) != 0 {
		t.Errorf("a phone at another table sees %+v", seen)
	}

	// q picks the same dish: one line of 3. Then a small macchiato.
	b = c.pick(q, line(c.tibs, 2, nil))
	if len(b.Lines) != 1 || b.Lines[0].Quantity != 3 || b.Lines[0].Mine {
		t.Errorf("the same dish again: %+v", b)
	}
	b = c.pick(q, line(c.macchiato, 1, &c.small))
	if len(b.Lines) != 2 || b.TotalCents != 3*48000+4000 || b.Version != 3 {
		t.Errorf("with a macchiato: %+v", b)
	}
	tibs, mac := b.Lines[0].ID, b.Lines[1].ID

	// Any phone changes or takes out any line.
	c.guest(p, "PUT", "/guest/basket/lines/"+tibs.String(), map[string]any{"quantity": 2}, 200).decode(&b)
	if b.Lines[0].Quantity != 2 {
		t.Errorf("after p changed the Tibs: %+v", b)
	}
	c.guest(p, "DELETE", "/guest/basket/lines/"+mac.String(), nil, 200).decode(&b)
	if len(b.Lines) != 1 {
		t.Errorf("after p took the macchiato out: %+v", b)
	}
	if a := c.send(nil, q, "DELETE", "/guest/basket/lines/"+mac.String(), nil); a.status != 404 {
		t.Errorf("a line already taken out: %d %s", a.status, a.body)
	}
	if a := c.send(nil, other, "PUT", "/guest/basket/lines/"+tibs.String(), map[string]any{"quantity": 5}); a.status != 404 {
		t.Errorf("another table's line: %d %s", a.status, a.body)
	}
	if a := c.send(nil, p, "PUT", "/guest/basket/lines/"+tibs.String(), map[string]any{"quantity": 0}); a.status != 422 {
		t.Errorf("none of a line: %d %s", a.status, a.body)
	}
	if a := c.send(nil, p, "POST", "/guest/basket/lines", line(c.macchiato, 1, nil)); a.status != 422 || a.fields()["size_id"] != "required" {
		t.Errorf("a dish with sizes and none chosen: %d %s", a.status, a.body)
	}

	// q sends what it saw before p's last change: refused.
	if a := c.send(nil, q, "POST", "/guest/basket/send", sendBasket(uuid.New(), 3)); a.status != 409 || a.code() != service.CodeBasketChanged {
		t.Errorf("an old basket sent: %d %s", a.status, a.body)
	}
	// p sends the basket it sees: one order of p's, waiting, and the
	// basket is empty for both.
	b = c.basketOf(p)
	client := uuid.New()
	var o service.GuestOrder
	c.guest(p, "POST", "/guest/basket/send", sendBasket(client, b.Version), 201).decode(&o)
	if o.State != "waiting" || !o.Mine || len(o.Items) != 1 || o.Items[0].Quantity != 2 || o.Items[0].ItemID != c.tibs {
		t.Errorf("the order sent: %+v", o)
	}
	if seen := c.basketOf(q); len(seen.Lines) != 0 || seen.Version <= b.Version {
		t.Errorf("q's basket after p sent it: %+v", seen)
	}
	if v := c.visitOf(q); len(v.Orders) != 1 || v.Orders[0].ID != o.ID {
		t.Errorf("q's orders: %+v", v.Orders)
	}
	// The same send again answers the same order; q's send at the same
	// moment, of the same basket, is refused: it is ordered once.
	var again service.GuestOrder
	c.guest(p, "POST", "/guest/basket/send", sendBasket(client, b.Version), 200).decode(&again)
	if again.ID != o.ID {
		t.Errorf("sent again: %+v", again)
	}
	if a := c.send(nil, q, "POST", "/guest/basket/send", sendBasket(uuid.New(), b.Version)); a.status != 409 || a.code() != service.CodeBasketChanged {
		t.Errorf("the same basket from q: %d %s", a.status, a.body)
	}
	now := c.basketOf(q).Version
	if a := c.send(nil, q, "POST", "/guest/basket/send", sendBasket(uuid.New(), now)); a.status != 409 || a.code() != service.CodeBasketEmpty {
		t.Errorf("an empty basket: %d %s", a.status, a.body)
	}

	// A dish sold out cannot be picked.
	if _, err := c.db.Exec(context.Background(), `UPDATE menu_items SET sold_out = true WHERE id = $1`, c.tibs); err != nil {
		t.Fatal(err)
	}
	if a := c.send(nil, p, "POST", "/guest/basket/lines", line(c.tibs, 1, nil)); a.status != 409 || a.code() != service.CodeItemSoldOut {
		t.Errorf("a dish sold out: %d %s", a.status, a.body)
	}
}

// A basket nobody changed for an hour is empty; so are the lines picked
// before the table's visit closed.
func TestABasketEmptiesItself(t *testing.T) {
	c := newCafe(t)
	p, _ := c.join(nil, c.sticker[1])
	c.pick(p, line(c.tibs, 1, nil))
	c.clock.Advance(59 * time.Minute)
	if b := c.basketOf(p); len(b.Lines) != 1 {
		t.Errorf("59 minutes on: %+v", b)
	}
	c.clock.Advance(time.Minute)
	if b := c.basketOf(p); len(b.Lines) != 0 {
		t.Errorf("an hour on: %+v", b)
	}
	// A new pick starts again from nothing.
	if b := c.pick(p, line(c.macchiato, 1, &c.small)); len(b.Lines) != 1 || b.Lines[0].Name != "Macchiato" {
		t.Errorf("picked after an hour: %+v", b)
	}

	// The table's visit closes: what was picked before is gone.
	o := c.sendOrder(p, order(line(c.tibs, 1, nil)))
	c.as(c.dawit, "POST", "/orders/"+o.ID.String()+"/confirm", map[string]any{}, 200)
	c.pick(p, line(c.tibs, 1, nil))
	c.clock.Advance(time.Minute)
	visit := *c.tableNow(c.dawit, 1).Visit
	if _, err := c.db.Exec(context.Background(),
		`UPDATE table_visits SET state = 'settled', closed_at = $2, closed_by = $3 WHERE id = $1`,
		visit.ID, c.clock.Now(), c.dawit.StaffID); err != nil {
		t.Fatal(err)
	}
	if b := c.basketOf(p); len(b.Lines) != 0 {
		t.Errorf("after the visit closed: %+v", b)
	}
}
