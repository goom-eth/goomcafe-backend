package payments_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/goomverify/partnertest"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
)

// cafe is a cafe of two branches, Bole and Piassa, with Goom Verify's
// stand-in. The cafe has an account at telebirr, Bole one at CBE; nobody
// has one at Dashen. Dawit waits at Bole, Hana at Piassa; Sara is Bole's
// manager, whose code M01 and PIN 7342 approve on a waiter's screen.
type cafe struct {
	t        *testing.T
	db       *db.DB
	clock    *clock.Fake
	partner  *partnertest.Partner
	service  *settler
	payments *payments.Payments

	bole, piassa             uuid.UUID
	boleArea, piassaArea     uuid.UUID
	item                     uuid.UUID
	owner, sara, dawit, hana *actor.Actor
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	c := &cafe{
		t: t, db: dbtest.New(t), clock: clock.NewFake(time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC)),
		partner: partnertest.New(t), bole: uuid.New(), piassa: uuid.New(),
		boleArea: uuid.New(), piassaArea: uuid.New(), item: uuid.New(),
	}
	c.service = &settler{clock: c.clock, settled: map[uuid.UUID]uuid.UUID{}}
	c.start(c.partner.Client())
	c.exec(`INSERT INTO cafe (name, calendar, vat_rate_bp) VALUES ('Entoto Cafe', 'ethiopian', 1500)`)
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa)
	c.exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $2, 'Hall'), ($3, $4, 'Hall')`, c.boleArea, c.bole, c.piassaArea, c.piassa)
	person := func(role actor.Role, branch uuid.UUID, name, login string) *actor.Actor {
		a := &actor.Actor{StaffID: uuid.New(), Role: role, BranchID: branch}
		var b *uuid.UUID
		if branch != uuid.Nil {
			b = &branch
		}
		c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES ($1, $2, $3, $4, $5, 'x')`,
			a.StaffID, b, string(role), name, login)
		return a
	}
	c.owner = person(actor.RoleOwner, uuid.Nil, "Almaz Tesfaye", "+251911234567")
	c.sara = person(actor.RoleManager, c.bole, "Sara Haile", "M01")
	c.dawit = person(actor.RoleWaiter, c.bole, "Dawit Bekele", "1042")
	c.hana = person(actor.RoleWaiter, c.piassa, "Hana Tadesse", "2077")

	menu, food := uuid.New(), uuid.New()
	c.exec(`INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Bole menu')`, menu, c.bole)
	c.exec(`INSERT INTO menu_categories (id, menu_id, name) VALUES ($1, $2, 'Food')`, food, menu)
	c.exec(`INSERT INTO menu_items (id, menu_id, category_id, name, price_cents) VALUES ($1, $2, $3, 'Tibs', 48000)`, c.item, menu, food)

	c.exec(`INSERT INTO banks (code, name, kind, down, position) VALUES
		('cbe', 'Commercial Bank of Ethiopia', 'bank', false, 0), ('telebirr', 'telebirr', 'wallet', false, 1),
		('dashen', 'Dashen Bank', 'bank', false, 2), ('cbe_birr', 'CBE Birr', 'wallet', false, 3)`)
	c.exec(`INSERT INTO bank_accounts (position, branch_id, bank, number) VALUES (0, NULL, 'telebirr', '0911234567'), (1, $1, 'cbe', '1000123456789')`, c.bole)
	return c
}

// start serves paying with this Goom Verify client (nil: none).
func (c *cafe) start(gv *goomverify.Client) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	c.payments = payments.New(c.db, audit.New(c.clock), events.New(c.clock), c.service, c, gv, log, c.clock)
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cafe) count(sql string, args ...any) int {
	c.t.Helper()
	var n int
	if err := c.db.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

// table adds a table to the branch.
func (c *cafe) table(branch uuid.UUID, number int) uuid.UUID {
	c.t.Helper()
	id, area := uuid.New(), c.boleArea
	if branch == c.piassa {
		area = c.piassaArea
	}
	c.exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES ($1, $2, $3, $4, $5)`,
		id, branch, area, number, uuid.NewString())
	return id
}

// visit opens a visit at a new table of the branch, with one confirmed
// order of these prices.
func (c *cafe) visit(branch uuid.UUID, number int, prices ...int64) uuid.UUID {
	c.t.Helper()
	table, id := c.table(branch, number), uuid.New()
	c.exec(`INSERT INTO table_visits (id, branch_id, table_id, opened_at, opened_by) VALUES ($1, $2, $3, now(), $4)`,
		id, branch, table, c.dawit.StaffID)
	c.order(id, "confirmed", prices...)
	return id
}

// order adds an order to the visit, confirmed or waiting, one item per
// price.
func (c *cafe) order(visit uuid.UUID, state string, prices ...int64) {
	c.t.Helper()
	id := uuid.New()
	c.exec(`INSERT INTO orders (id, branch_id, table_id, visit_id, source, client_id, sent_by, state, sent_at, handled_by, handled_at)
		SELECT $1, branch_id, table_id, id, 'waiter', gen_random_uuid(), $2, $3, $5,
		       CASE WHEN $3 = 'confirmed' THEN $2::uuid END, CASE WHEN $3 = 'confirmed' THEN $5::timestamptz END
		FROM table_visits WHERE id = $4`, id, c.dawit.StaffID, state, visit, c.clock.Now())
	for i, price := range prices {
		c.exec(`INSERT INTO order_items (order_id, position, item_id, name, quantity, unit_price_cents, state)
			VALUES ($1, $2, $3, 'Tibs', 1, $4, $5)`, id, i, c.item, price, state)
	}
}

// settler stands in for live service's part in paying (package service):
// it settles a visit as service does, and tells every waiter.
type settler struct {
	mu      sync.Mutex
	clock   *clock.Fake
	settled map[uuid.UUID]uuid.UUID // visit → by
	// answered are the tables where a payment ended the calls.
	answered []uuid.UUID
}

func (s *settler) Answered(_ context.Context, _ db.Tx, table uuid.UUID) ([]events.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answered = append(s.answered, table)
	return nil, nil
}

func (s *settler) Audience(context.Context, db.Tx, uuid.UUID, uuid.UUID) (events.Audience, error) {
	return events.Audience{AllWaiters: true}, nil
}

func (s *settler) Settle(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error) {
	if _, err := tx.Exec(ctx, `UPDATE table_visits SET state = 'settled', closed_at = $3, closed_by = $2 WHERE id = $1`, visit, by, s.clock.Now()); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settled[visit] = by
	return nil, nil
}

func (s *settler) CloseUnpaid(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error) {
	_, err := tx.Exec(ctx, `UPDATE table_visits SET state = 'closed_unpaid', closed_at = now() WHERE id = $1`, visit)
	return nil, err
}

func (s *settler) Reopen(ctx context.Context, tx db.Tx, visit uuid.UUID) ([]events.Event, error) {
	_, err := tx.Exec(ctx, `UPDATE table_visits SET state = 'bill', closed_at = NULL, bill_asked_at = coalesce(bill_asked_at, now())
		WHERE id = $1 AND state = 'settled'`, visit)
	return nil, err
}

func (s *settler) by(visit uuid.UUID) uuid.UUID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settled[visit]
}

// Approve stands in for package auth: Sara's code and PIN approve at Bole.
func (c *cafe) Approve(_ *http.Request, branch uuid.UUID, code, pin string) (uuid.UUID, error) {
	if code == "M01" && pin == "7342" && branch == c.bole {
		return c.sara.StaffID, nil
	}
	return uuid.Nil, apierr.New(http.StatusForbidden, "approval_invalid", "This code and PIN do not approve it.")
}

// --- Requests ---------------------------------------------------------------------

type answer struct {
	t      *testing.T
	status int
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

func (a answer) fields() map[string]string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

func (a answer) decode(v any) {
	a.t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

func (c *cafe) do(who *actor.Actor, method, path string, body any) answer {
	c.t.Helper()
	return c.doKey(who, method, path, "", body)
}

// doKey sends a request as who, with this Idempotency-Key ("" for none).
func (c *cafe) doKey(who *actor.Actor, method, path, key string, body any) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	c.payments.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)))
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Error(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{c.t, rr.Code, rr.Body.Bytes()}
}

func (c *cafe) bill(visit uuid.UUID) payments.Bill {
	c.t.Helper()
	a := c.do(c.dawit, "GET", "/visits/"+visit.String()+"/bill", nil)
	if a.status != 200 {
		c.t.Fatalf("bill: %d %s", a.status, a.body)
	}
	var b payments.Bill
	a.decode(&b)
	return b
}

// receipt is a check of a telebirr receipt, with a new client_id.
func receipt(ref string) map[string]any {
	return map[string]any{"client_id": uuid.NewString(), "bank": "telebirr", "channel": "qr", "query_ref": ref}
}

// check sends a check as who, 15 seconds after the last one: a waiter's
// allowance gives one back in that time.
func (c *cafe) check(who *actor.Actor, visit uuid.UUID, body map[string]any) payments.CheckAnswer {
	c.t.Helper()
	c.clock.Advance(15 * time.Second)
	a := c.do(who, "POST", "/visits/"+visit.String()+"/checks", body)
	if a.status != 200 {
		c.t.Fatalf("check: %d %s", a.status, a.body)
	}
	var out payments.CheckAnswer
	a.decode(&out)
	return out
}

// --- The bill ---------------------------------------------------------------------

func TestTheBill(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 48000, 19000, 19000, 10000)
	// Cancelled, waiting and refused items are not owed.
	c.exec(`UPDATE order_items SET state = 'cancelled', cancelled_by = $1, cancelled_at = now(), cancel_reason = 'Spilled'
		WHERE unit_price_cents = 10000`, c.sara.StaffID)
	c.order(v, "waiting", 25000)

	b := c.bill(v)
	if b.ItemsCents != 86000 || b.BilledCents != 86000 || b.VATCents != 11217 || b.DueCents != 86000 || b.PaidCents != 0 ||
		b.State != "open" || b.TableNumber != 7 || len(b.Payments) != 0 || len(b.Discounts) != 0 || b.PrintedReceipt != nil {
		t.Errorf("bill = %+v", b)
	}
	if a := c.do(c.hana, "GET", "/visits/"+v.String()+"/bill", nil); a.status != 404 {
		t.Errorf("another branch's waiter: %d", a.status)
	}
	if a := c.do(c.owner, "GET", "/visits/"+uuid.NewString()+"/bill", nil); a.status != 404 {
		t.Errorf("no such visit: %d", a.status)
	}
}

// --- The plan's examples ------------------------------------------------------------

func Test870On860IsRounding(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.partner.Answer(partnertest.Verified(87000, "telebirr", "CK11ROUND1"))
	got := c.check(c.dawit, v, receipt("https://telebirr.et/r/CK11ROUND1"))
	p := got.Payment
	if got.Result != "verified" || p == nil || !got.Settled || got.DueCents != 0 {
		t.Fatalf("answer = %+v", got)
	}
	if p.AmountCents != 87000 || p.SalesCents != 86000 || p.RoundingCents != 1000 || p.TipCents != 0 ||
		p.Kind != "bank_checked" || *p.Bank != "telebirr" || *p.Reference != "CK11ROUND1" || *p.PayerName != "Abebe Kebede" ||
		p.TakenBy != c.dawit.StaffID || *p.VisitID != v {
		t.Errorf("payment = %+v", p)
	}
	// Settled by the waiter who took the payment, and told.
	if c.service.by(v) != c.dawit.StaffID {
		t.Errorf("settled by %s", c.service.by(v))
	}
	if n := c.count(`SELECT count(*) FROM events WHERE kind = 'payment.made' AND visit_id = $1`, v); n != 1 {
		t.Errorf("%d payment.made events", n)
	}
	if b := c.bill(v); b.State != "settled" || b.DueCents != 0 || b.PaidCents != 86000 || len(b.Payments) != 1 {
		t.Errorf("bill = %+v", b)
	}
}

func Test900On860IsATipOf40(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.partner.Answer(partnertest.Verified(90000, "telebirr", "CK11TIP040"))
	p := c.check(c.dawit, v, receipt("CK11TIP040")).Payment
	if p == nil || p.SalesCents != 86000 || p.RoundingCents != 0 || p.TipCents != 4000 {
		t.Errorf("payment = %+v", p)
	}
}

// 860, then 560, then 260, then 0: payments follow one another, and the
// last one's extra is a tip.
func TestPaymentsFollowOneAnother(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	for i, want := range []int64{56000, 26000, 0} {
		ref := "CK11SPLIT" + string(rune('A'+i))
		c.partner.Answer(partnertest.Verified(30000, "telebirr", ref))
		got := c.check(c.dawit, v, receipt(ref))
		if got.DueCents != want || got.Settled != (want == 0) {
			t.Fatalf("payment %d: %+v", i+1, got)
		}
	}
	b := c.bill(v)
	last := b.Payments[2]
	if b.PaidCents != 86000 || last.SalesCents != 26000 || last.TipCents != 4000 || b.State != "settled" {
		t.Errorf("bill = %+v", b)
	}
	// A settled visit takes no more payment.
	c.clock.Advance(time.Minute)
	if a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/checks", receipt("CK11SPLITD")); a.status != 409 || a.code() != payments.CodeVisitAlreadySettled {
		t.Errorf("a check on a settled visit: %d %s", a.status, a.body)
	}
}

// The same receipt on another table says "already used", with where.
func TestTheSameReceiptTwiceIsAlreadyUsed(t *testing.T) {
	c := newCafe(t)
	seven, nine := c.visit(c.bole, 7, 86000), c.visit(c.piassa, 9, 54000)
	c.partner.Answer(partnertest.Verified(86000, "telebirr", "CK11ONCE01"), partnertest.Verified(86000, "telebirr", "CK11ONCE01"))
	first := c.check(c.dawit, seven, receipt("CK11ONCE01"))
	again := c.check(c.hana, nine, receipt("CK11ONCE01"))
	if again.Result != "already_used" || again.Payment != nil || again.Settled || again.DueCents != 54000 ||
		again.AlreadyUsed == nil || again.AlreadyUsed.TableNumber != 7 || again.AlreadyUsed.BranchName != "Bole" ||
		!again.AlreadyUsed.At.Equal(first.Payment.TakenAt) {
		t.Errorf("again = %+v", again)
	}
	if n := c.count(`SELECT count(*) FROM payments`); n != 1 {
		t.Errorf("%d payments", n)
	}
}

// Two phones send the same receipt at the same moment, for two tables:
// exactly one payment exists.
func TestTwoPhonesSendTheSameReceiptAtOnce(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)
	c.partner.Answer(partnertest.Verified(86000, "telebirr", "CK11RACE01"), partnertest.Verified(86000, "telebirr", "CK11RACE01"))
	results := make([]payments.CheckAnswer, 2)
	var wg sync.WaitGroup
	for i, v := range []uuid.UUID{seven, eight} {
		wg.Go(func() {
			a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/checks", receipt("CK11RACE01"))
			if a.status != 200 {
				t.Errorf("%d %s", a.status, a.body)
				return
			}
			_ = json.Unmarshal(a.body, &results[i])
		})
	}
	wg.Wait()
	got := map[string]int{results[0].Result: 1}
	got[results[1].Result]++
	if got["verified"] != 1 || got["already_used"] != 1 {
		t.Errorf("results = %v", got)
	}
	if n := c.count(`SELECT count(*) FROM payments`); n != 1 {
		t.Errorf("%d payments", n)
	}
}

// The phone sends one check twice, and the two cross: both answer the one
// payment.
func TestTwoSendsOfOneCheckCross(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.partner.Answer(partnertest.Verified(30000, "telebirr", "CK11CROSS1"), partnertest.Verified(30000, "telebirr", "CK11CROSS1"))
	body := receipt("CK11CROSS1")
	results := make([]payments.CheckAnswer, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/checks", body)
			if a.status != 200 {
				t.Errorf("%d %s", a.status, a.body)
				return
			}
			_ = json.Unmarshal(a.body, &results[i])
		})
	}
	wg.Wait()
	for i, got := range results {
		if got.Result != "verified" || got.Payment == nil || got.Payment.ID != results[0].Payment.ID || got.DueCents != 56000 {
			t.Errorf("send %d: %+v", i+1, got)
		}
	}
	if n := c.count(`SELECT count(*) FROM payments`); n != 1 {
		t.Errorf("%d payments", n)
	}
}

// --- client_id -----------------------------------------------------------------------

// Sending a check again after it paid answers its payment, without asking
// Goom Verify again; the same client_id with another receipt is refused.
func TestTheSameCheckAgain(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.partner.Answer(partnertest.Verified(30000, "telebirr", "CK11AGAIN1"))
	body := receipt("CK11AGAIN1")
	first := c.check(c.dawit, v, body)
	again := c.check(c.dawit, v, body)
	if again.Result != "verified" || again.Payment == nil || again.Payment.ID != first.Payment.ID || again.DueCents != 56000 {
		t.Errorf("again = %+v", again)
	}
	if n := len(c.partner.Checks()); n != 1 {
		t.Errorf("Goom Verify was asked %d times", n)
	}

	// After "try again", the same client_id with another receipt is a
	// mistake of the phone.
	c.partner.Answer(goomverify.CheckResult{Result: goomverify.BankSlow})
	slow := receipt("CK11SLOW01")
	if got := c.check(c.dawit, v, slow); got.Result != "bank_slow" {
		t.Fatalf("slow = %+v", got)
	}
	slow["query_ref"] = "CK11OTHER1"
	c.clock.Advance(15 * time.Second)
	a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/checks", slow)
	if a.status != 422 || a.fields()["client_id"] != "other_receipt" {
		t.Errorf("another receipt: %d %s", a.status, a.body)
	}
}
