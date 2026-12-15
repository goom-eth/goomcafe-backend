package payments_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify/partnertest"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
)

func (c *cafe) group(who *actor.Actor, status int, visits ...uuid.UUID) payments.PayGroup {
	c.t.Helper()
	a := c.do(who, "POST", "/pay-groups", map[string]any{"visit_ids": visits})
	if a.status != status {
		c.t.Fatalf("pay group: %d %s", a.status, a.body)
	}
	var out payments.PayGroup
	if status == 201 {
		a.decode(&out)
	}
	return out
}

func (c *cafe) readGroup(id uuid.UUID) payments.PayGroup {
	c.t.Helper()
	a := c.do(c.dawit, "GET", "/pay-groups/"+id.String(), nil)
	if a.status != 200 {
		c.t.Fatalf("read the group: %d %s", a.status, a.body)
	}
	var out payments.PayGroup
	a.decode(&out)
	return out
}

func (c *cafe) payGroup(who *actor.Actor, group uuid.UUID, body map[string]any, status int) payments.PaymentAnswer {
	c.t.Helper()
	a := c.do(who, "POST", "/pay-groups/"+group.String()+"/payments", body)
	if a.status != status {
		c.t.Fatalf("pay the group: %d %s", a.status, a.body)
	}
	var out payments.PaymentAnswer
	if status < 300 {
		a.decode(&out)
	}
	return out
}

// The plan's "done when": tables 7 (860) and 8 (540), 1,000 by telebirr and
// 400 in cash close both, and the merge is logged with the waiter's name.
func TestPayingTogether(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	g := c.group(c.dawit, 201, seven, eight)
	if g.State != "open" || len(g.Visits) != 2 || g.Visits[0].VisitID != seven || g.Visits[0].TableNumber != 7 ||
		g.Visits[0].DueCents != 86000 || g.Visits[1].DueCents != 54000 || g.BilledCents != 140000 || g.DueCents != 140000 ||
		g.VATCents != 18261 || g.MadeBy != c.dawit.StaffID || len(g.Payments) != 0 {
		t.Fatalf("the group = %+v", g)
	}
	by, details := c.lastAudit("pay_group.made")
	if by != c.dawit.StaffID || !reflect.DeepEqual(details["tables"], []any{float64(7), float64(8)}) {
		t.Errorf("audit: %v %v", by, details)
	}
	if b := c.bill(seven); b.PayGroupID == nil || *b.PayGroupID != g.ID || b.DueCents != 86000 {
		t.Errorf("table 7's bill = %+v", b)
	}

	// Table 7 pays only with its group.
	if a := c.do(c.dawit, "POST", "/visits/"+seven.String()+"/payments", byHand("cash", 1000, "")); a.status != 409 ||
		a.code() != payments.CodeVisitInPayGroup {
		t.Errorf("table 7 alone: %d %s", a.status, a.body)
	}
	if a := c.do(c.dawit, "POST", "/visits/"+seven.String()+"/checks", receipt("CK11GRP000")); a.status != 409 ||
		a.code() != payments.CodeVisitInPayGroup {
		t.Errorf("table 7's check alone: %d %s", a.status, a.body)
	}

	c.partner.Answer(partnertest.Verified(100000, "telebirr", "CK11GRP001"))
	a := c.do(c.dawit, "POST", "/pay-groups/"+g.ID.String()+"/checks", receipt("CK11GRP001"))
	var checked payments.CheckAnswer
	a.decode(&checked)
	if a.status != 200 || checked.Result != "verified" || checked.Settled || checked.DueCents != 40000 ||
		checked.Payment.VisitID != nil || checked.Payment.PayGroupID == nil || *checked.Payment.PayGroupID != g.ID {
		t.Fatalf("the telebirr receipt: %d %s", a.status, a.body)
	}
	cash := c.payGroup(c.dawit, g.ID, byHand("cash", 40000, ""), 201)
	if !cash.Settled || cash.DueCents != 0 || cash.Payment.SalesCents != 40000 || cash.Payment.PayGroupID == nil {
		t.Errorf("the cash: %+v", cash)
	}

	g = c.readGroup(g.ID)
	if g.State != "settled" || g.PaidCents != 140000 || g.DueCents != 0 || len(g.Payments) != 2 {
		t.Errorf("the group after = %+v", g)
	}
	for _, v := range []uuid.UUID{seven, eight} {
		if b := c.bill(v); b.State != "settled" || b.DueCents != 0 || b.PayGroupID == nil || len(b.Payments) != 0 {
			t.Errorf("a table's bill after = %+v", b)
		}
		if c.service.by(v) != c.dawit.StaffID {
			t.Errorf("visit %s was not settled by Dawit", v)
		}
	}
	if n := c.count(`SELECT count(*) FROM events WHERE kind = 'payment.made'`); n != 4 {
		t.Errorf("%d payment.made events, want one for each table of each payment", n)
	}
	if n := c.count(`SELECT count(*) FROM check_tries WHERE pay_group_id = $1 AND result = 'verified'`, g.ID); n != 1 {
		t.Errorf("%d tries of the group", n)
	}
}

// Rounding and the tip are worked out on the combined total.
func TestAGroupsRoundingAndTip(t *testing.T) {
	c := newCafe(t)
	g := c.group(c.dawit, 201, c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000))
	if p := c.payGroup(c.dawit, g.ID, byHand("cash", 140500, ""), 201).Payment; p.SalesCents != 140000 || p.RoundingCents != 500 {
		t.Errorf("140,500 on 140,000: %+v", p)
	}
	g = c.group(c.dawit, 201, c.visit(c.bole, 9, 86000), c.visit(c.bole, 10, 54000))
	if p := c.payGroup(c.dawit, g.ID, byHand("cash", 150000, ""), 201).Payment; p.SalesCents != 140000 || p.TipCents != 10000 {
		t.Errorf("1,500 on 1,400: %+v", p)
	}
}

func TestUndoingAPayGroup(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	g := c.group(c.dawit, 201, seven, eight)
	path := "/pay-groups/" + g.ID.String() + "/undo"
	a := c.do(c.dawit, "POST", path, nil)
	var undone payments.PayGroup
	a.decode(&undone)
	if a.status != 200 || undone.State != "undone" || undone.UndoneBy == nil || *undone.UndoneBy != c.dawit.StaffID || undone.UndoneAt == nil {
		t.Fatalf("undo: %d %s", a.status, a.body)
	}
	if a := c.do(c.dawit, "POST", path, nil); a.status != 409 || a.code() != apierr.CodeConflict {
		t.Errorf("undone again: %d %s", a.status, a.body)
	}
	if a := c.do(c.dawit, "POST", "/pay-groups/"+g.ID.String()+"/payments", byHand("cash", 1000, "")); a.status != 409 ||
		a.code() != apierr.CodeConflict {
		t.Errorf("paying an undone group: %d %s", a.status, a.body)
	}
	// The tables pay alone again, and may join another group.
	if b := c.bill(seven); b.PayGroupID != nil {
		t.Errorf("table 7 still names a group: %+v", b)
	}
	c.payByHand(c.dawit, seven, byHand("cash", 1000, ""), 201)
	again := c.group(c.dawit, 201, seven, eight)
	c.payGroup(c.dawit, again.ID, byHand("cash", 1000, ""), 201)
	if a := c.do(c.dawit, "POST", "/pay-groups/"+again.ID.String()+"/undo", nil); a.status != 409 || a.code() != payments.CodePayGroupAlreadyPaid {
		t.Errorf("undoing a group with a payment: %d %s", a.status, a.body)
	}
	if n := c.count(`SELECT count(*) FROM audit_log WHERE action = 'pay_group.undone'`); n != 1 {
		t.Errorf("%d undos audited", n)
	}
}

func TestWhatAPayGroupRefuses(t *testing.T) {
	c := newCafe(t)
	seven, eight, nine := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000), c.visit(c.bole, 9, 1000)
	piassa := c.visit(c.piassa, 1, 2000)
	for _, tc := range []struct {
		name string
		ids  []any
		want map[string]string
	}{
		{"one", []any{seven}, map[string]string{"visit_ids": "out_of_range"}},
		{"twice", []any{seven, seven}, map[string]string{"visit_ids.1": "duplicate"}},
		{"not an ID", []any{seven, "x"}, map[string]string{"visit_ids.1": "invalid"}},
	} {
		if a := c.do(c.dawit, "POST", "/pay-groups", map[string]any{"visit_ids": tc.ids}); a.status != 422 || !equal(a.fields(), tc.want) {
			t.Errorf("%s: %d %s, want %v", tc.name, a.status, a.body, tc.want)
		}
	}
	c.group(c.dawit, 404, seven, piassa)
	if a := c.do(c.owner, "POST", "/pay-groups", map[string]any{"visit_ids": []uuid.UUID{seven, piassa}}); a.status != 422 ||
		a.fields()["visit_ids"] != "two_branches" {
		t.Errorf("two branches: %d %s", a.status, a.body)
	}
	c.payByHand(c.dawit, nine, byHand("cash", 1000, ""), 201)
	if a := c.do(c.dawit, "POST", "/pay-groups", map[string]any{"visit_ids": []uuid.UUID{seven, nine}}); a.status != 409 ||
		a.code() != payments.CodeVisitAlreadySettled {
		t.Errorf("a settled visit: %d %s", a.status, a.body)
	}
	g := c.group(c.dawit, 201, seven, eight)
	if a := c.do(c.dawit, "POST", "/pay-groups", map[string]any{"visit_ids": []uuid.UUID{eight, c.visit(c.bole, 10, 1000)}}); a.status != 409 ||
		a.code() != payments.CodeVisitInPayGroup {
		t.Errorf("a visit in an open group: %d %s", a.status, a.body)
	}
	if a := c.do(c.hana, "GET", "/pay-groups/"+g.ID.String(), nil); a.status != 404 {
		t.Errorf("another branch's group: %d", a.status)
	}
	if a := c.do(c.dawit, "GET", "/pay-groups/"+uuid.NewString(), nil); a.status != 404 {
		t.Errorf("no such group: %d", a.status)
	}
}

// A table in an open group closes unpaid with the whole group, whose
// payments stay.
func TestClosingAGroupUnpaid(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	g := c.group(c.dawit, 201, seven, eight)
	c.payGroup(c.dawit, g.ID, byHand("cash", 50000, ""), 201)
	if a := c.do(c.sara, "POST", "/visits/"+seven.String()+"/close-unpaid", map[string]any{"reason": "They left"}); a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	for _, v := range []uuid.UUID{seven, eight} {
		if b := c.bill(v); b.State != "closed_unpaid" {
			t.Errorf("a table after: %+v", b)
		}
	}
	if g = c.readGroup(g.ID); g.State != "closed_unpaid" || g.PaidCents != 50000 || g.DueCents != 90000 {
		t.Errorf("the group after = %+v", g)
	}
	if n := c.count(`SELECT count(*) FROM audit_log WHERE action = 'visit.closed_unpaid' AND details->>'pay_group_id' = $1`, g.ID.String()); n != 2 {
		t.Errorf("%d visits closed in the audit log", n)
	}
	c.payGroup(c.dawit, g.ID, byHand("cash", 1000, ""), 409)

	// The night report still sees each table's own bill and the group,
	// with what the group paid, once the group is closed.
	nine := c.visit(c.bole, 9, 1000)
	err := c.db.InSnapshot(context.Background(), func(tx db.Tx) error {
		b, group, err := c.payments.BillAndGroup(context.Background(), tx, eight)
		if err != nil {
			return err
		}
		if b.DueCents != 54000 || b.PaidCents != 0 || b.PayGroupID == nil || *b.PayGroupID != g.ID {
			t.Errorf("table 8's own bill: %+v", b)
		}
		if group == nil || group.PaidCents != 50000 || len(group.Visits) != 2 {
			t.Errorf("its group: %+v", group)
		}
		b, group, err = c.payments.BillAndGroup(context.Background(), tx, nine)
		if b.DueCents != 1000 || group != nil {
			t.Errorf("a table alone: %+v, %+v", b, group)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A discount that brings a group paid in part to 0 settles the whole
// group, by the manager who gave it.
func TestADiscountThatSettlesAGroup(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	g := c.group(c.dawit, 201, seven, eight)
	c.payGroup(c.dawit, g.ID, byHand("cash", 100000, ""), 201)
	if b := c.discount(c.sara, eight, map[string]any{"amount_cents": 40000, "reason": "Birthday"}, 201); b.State != "settled" {
		t.Errorf("table 8 = %+v", b)
	}
	if g = c.readGroup(g.ID); g.State != "settled" || g.DueCents != 0 || c.service.by(seven) != c.sara.StaffID {
		t.Errorf("the group = %+v", g)
	}
}

// A group's payment does not move, nor one of a table in a group, nor one
// onto a table in a group.
func TestMovesAndPayGroups(t *testing.T) {
	c := newCafe(t)
	seven, eight, nine := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000), c.visit(c.bole, 9, 1000)
	before := c.payByHand(c.dawit, seven, byHand("cash", 10000, ""), 201).Payment
	g := c.group(c.dawit, 201, seven, eight)
	if g.BilledCents != 130000 {
		t.Errorf("a group of a table paid in part bills %d", g.BilledCents)
	}
	ofGroup := c.payGroup(c.dawit, g.ID, byHand("cash", 1000, ""), 201).Payment
	moveTo := func(payment, to uuid.UUID) answer {
		return c.do(c.sara, "POST", "/payments/"+payment.String()+"/move", map[string]any{"to_visit_id": to, "reason": "x"})
	}
	if a := moveTo(ofGroup.ID, nine); a.status != 409 || a.code() != apierr.CodeConflict {
		t.Errorf("a group's payment: %d %s", a.status, a.body)
	}
	if a := moveTo(before.ID, nine); a.status != 409 || a.code() != payments.CodeVisitInPayGroup {
		t.Errorf("off a table in a group: %d %s", a.status, a.body)
	}
	other := c.payByHand(c.dawit, nine, byHand("cash", 500, ""), 201).Payment
	if a := moveTo(other.ID, eight); a.status != 409 || a.code() != payments.CodeVisitInPayGroup {
		t.Errorf("onto a table in a group: %d %s", a.status, a.body)
	}
}

// --- The guest's bill ------------------------------------------------------------

// guestBill reads the bill as a guest's phone that sees the visit (none:
// a phone that sees no visit yet).
func (c *cafe) guestBill(visit *uuid.UUID) answer {
	c.t.Helper()
	phone := uuid.New()
	var table uuid.UUID
	if visit == nil {
		table = c.table(c.bole, 99)
	} else if err := c.db.QueryRow(context.Background(), `SELECT table_id FROM table_visits WHERE id = $1`, *visit).Scan(&table); err != nil {
		c.t.Fatal(err)
	}
	c.exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
		VALUES ($1, $5, $2, $3, 'sticker', $4, now())`, phone, c.bole, table, visit, phone.String())
	root := httpx.NewRouter()
	asPhone := func(access.Level) httpx.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(actor.WithGuest(r.Context(), actor.Guest{PhoneID: phone, BranchID: c.bole})))
			})
		}
	}
	c.payments.Register(access.NewRouter(root.Group("/api/v1"), asPhone))
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/guest/bill", nil))
	return answer{c.t, rr.Code, rr.Body.Bytes()}
}

func TestTheGuestsBill(t *testing.T) {
	c := newCafe(t)
	if a := c.guestBill(nil); a.status != 409 || a.code() != payments.CodeVisitNotOpen {
		t.Errorf("no visit: %d %s", a.status, a.body)
	}
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	c.payByHand(c.dawit, seven, byHand("cash", 30000, ""), 201)
	var bill payments.GuestBill
	c.guestBill(&seven).decode(&bill)
	if len(bill.Payments) != 1 || bill.Payments[0].AmountCents != 30000 || bill.Payments[0].Kind != "cash" || bill.Payments[0].Bank != nil {
		t.Errorf("table 7's payments: %+v", bill.Payments)
	}
	bill.Payments = nil
	want := payments.GuestBill{
		State: "open", Tables: []int32{7}, BilledCents: 86000, VATCents: 11217, PaidCents: 30000, DueCents: 56000,
		Accounts: []payments.GuestAccount{
			{Bank: "telebirr", BankName: "telebirr", Number: "0911234567"},
			{Bank: "cbe", BankName: "Commercial Bank of Ethiopia", Number: "1000123456789"},
		},
	}
	if !reflect.DeepEqual(bill, want) {
		t.Errorf("table 7's bill:\n%+v\nwant\n%+v", bill, want)
	}

	// Paying together, the bill is the group's; a bank that is down is not
	// shown.
	c.exec(`UPDATE banks SET down = true WHERE code = 'cbe'`)
	g := c.group(c.dawit, 201, seven, eight)
	c.payGroup(c.dawit, g.ID, byHand("cash", 50000, ""), 201)
	bill = payments.GuestBill{}
	c.guestBill(&eight).decode(&bill)
	// The group's payments only: table 7's own was taken off its bill
	// before the group added the bills up.
	if len(bill.Payments) != 1 || bill.Payments[0].AmountCents != 50000 {
		t.Errorf("the group's payments: %+v", bill.Payments)
	}
	bill.Payments = nil
	want = payments.GuestBill{
		State: "open", Tables: []int32{7, 8}, BilledCents: 110000, VATCents: 14348, PaidCents: 50000, DueCents: 60000,
		Accounts: []payments.GuestAccount{{Bank: "telebirr", BankName: "telebirr", Number: "0911234567"}},
	}
	if !reflect.DeepEqual(bill, want) {
		t.Errorf("table 8's bill in the group:\n%+v\nwant\n%+v", bill, want)
	}
	c.payGroup(c.dawit, g.ID, byHand("cash", 60000, ""), 201)
	var paid payments.GuestBill
	c.guestBill(&seven).decode(&paid)
	if paid.State != "settled" || paid.DueCents != 0 {
		t.Errorf("after paying: %+v", paid)
	}
}
