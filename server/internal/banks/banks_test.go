package banks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/banks"
	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/goomverify/partnertest"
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
// stand-in: the owner; Sara, Bole's manager; Dawit, Bole's waiter; Hana,
// Piassa's waiter.
type cafe struct {
	t       *testing.T
	db      *db.DB
	clock   *clock.Fake
	partner *partnertest.Partner
	banks   *banks.Banks

	bole, piassa             uuid.UUID
	owner, sara, dawit, hana *actor.Actor
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	c := &cafe{
		t: t, db: dbtest.New(t), clock: clock.NewFake(time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC)),
		partner: partnertest.New(t), bole: uuid.New(), piassa: uuid.New(),
	}
	c.banks = banks.New(c.db, audit.New(c.clock), c.partner.Client(), slog.New(slog.NewTextHandler(io.Discard, nil)), c.clock)
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa)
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
	return c
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cafe) refresh() {
	c.t.Helper()
	if err := c.banks.Refresh(context.Background()); err != nil {
		c.t.Fatal(err)
	}
}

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
	root := httpx.NewRouter()
	c.banks.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)))
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{c.t, rr.Code, rr.Body.Bytes()}
}

func (c *cafe) must(who *actor.Actor, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.do(who, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

func (c *cafe) tiles(who *actor.Actor, branch uuid.UUID) banks.BankList {
	c.t.Helper()
	var out banks.BankList
	c.must(who, "GET", "/branches/"+branch.String()+"/banks", nil, 200).decode(&out)
	return out
}

func (c *cafe) setAccounts(list []banks.BankAccount) banks.BankAccounts {
	c.t.Helper()
	var out banks.BankAccounts
	c.must(c.owner, "PUT", "/bank-accounts", map[string]any{"accounts": list}, 200).decode(&out)
	return out
}

// summary is the tiles as "code ours/down" words, in order.
func summary(list banks.BankList) []string {
	out := []string{}
	for _, b := range list.Banks {
		s := b.Code
		if b.Ours {
			s += " ours"
		}
		if b.Down {
			s += " down"
		}
		out = append(out, s)
	}
	return out
}

func TestTheTilesAreGoomVerifysBanks(t *testing.T) {
	c := newCafe(t)
	if got := c.tiles(c.dawit, c.bole); len(got.Banks) != 0 || got.CheckedAt != nil {
		t.Errorf("before Goom Verify ever answered: %+v", got)
	}
	c.refresh()
	got := c.tiles(c.dawit, c.bole)
	if want := []string{"cbe", "telebirr", "cbe_birr", "dashen"}; !reflect.DeepEqual(summary(got), want) {
		t.Errorf("tiles = %v, want %v", summary(got), want)
	}
	if got.CheckedAt == nil || !got.CheckedAt.Equal(c.clock.Now()) || got.Banks[1] != (banks.BankTile{Code: "telebirr", Name: "Telebirr", Kind: "wallet"}) {
		t.Errorf("tiles = %+v", got)
	}

	// The cafe's account at CBE counts for every branch; Bole's telebirr
	// for Bole only.
	bole := c.bole
	c.setAccounts([]banks.BankAccount{{Bank: "cbe", Number: "1000123456789"}, {BranchID: &bole, Bank: "telebirr", Number: "0911234567"}})
	if got, want := summary(c.tiles(c.dawit, c.bole)), []string{"cbe ours", "telebirr ours", "cbe_birr", "dashen"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Bole = %v, want %v", got, want)
	}
	if got, want := summary(c.tiles(c.hana, c.piassa)), []string{"cbe ours", "telebirr", "cbe_birr", "dashen"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Piassa = %v, want %v", got, want)
	}

	// GOO-7's done-when: a bank that is down shows as down, at the next
	// refresh (every minute). So does one Goom Verify no longer checks.
	c.partner.SetStatus("dashen", "down")
	c.partner.SetStatus("cbe_birr", "off")
	c.clock.Advance(banks.RefreshEvery)
	c.refresh()
	if got, want := summary(c.tiles(c.dawit, c.bole)), []string{"cbe ours", "telebirr ours", "cbe_birr down", "dashen down"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after dashen went down = %v, want %v", got, want)
	}

	// Goom Verify cannot be reached: the list last heard stays, with when.
	heard := c.clock.Now()
	c.partner.Unreachable(true)
	c.clock.Advance(banks.RefreshEvery)
	if err := c.banks.Refresh(context.Background()); err == nil {
		t.Error("a refresh with no answer did not fail")
	}
	got = c.tiles(c.dawit, c.bole)
	if len(got.Banks) != 4 || !got.CheckedAt.Equal(heard) {
		t.Errorf("after a refresh with no answer: %+v", got)
	}
}

func TestWhoSeesTheTiles(t *testing.T) {
	c := newCafe(t)
	c.refresh()
	c.tiles(c.owner, c.piassa)
	c.tiles(c.sara, c.bole)
	// Another branch's things are not found, as everywhere.
	if a := c.do(c.hana, "GET", "/branches/"+c.bole.String()+"/banks", nil); a.status != 404 {
		t.Errorf("another branch's waiter: %d %s", a.status, a.body)
	}
	if a := c.do(c.owner, "GET", "/branches/"+uuid.NewString()+"/banks", nil); a.status != 404 {
		t.Errorf("no such branch: %d %s", a.status, a.body)
	}
	if a := c.do(nil, "GET", "/branches/"+c.bole.String()+"/banks", nil); a.status != 401 {
		t.Errorf("nobody logged in: %d", a.status)
	}
}

// GOO-7's done-when: a change of the owner's reaches Goom Verify; when Goom
// Verify cannot be reached, it is kept, shown as not sent, and sent again.
func TestTheAccountsReachGoomVerify(t *testing.T) {
	c := newCafe(t)
	c.refresh()
	var before banks.BankAccounts
	c.must(c.owner, "GET", "/bank-accounts", nil, 200).decode(&before)
	if len(before.Accounts) != 0 || before.ChangedAt != nil || !before.Sent || before.SentAt != nil {
		t.Errorf("before the first change: %+v", before)
	}

	bole := c.bole
	list := []banks.BankAccount{{Bank: "cbe", Number: "1000123456789"}, {BranchID: &bole, Bank: "telebirr", Number: "0911234567"}}
	got := c.setAccounts(list)
	if !reflect.DeepEqual(got.Accounts, list) || !got.Sent || got.ChangedAt == nil || got.SentAt == nil {
		t.Errorf("after the change: %+v", got)
	}
	sent := c.partner.Accounts()
	if len(sent) != 1 || !reflect.DeepEqual(sent[0], []goomverify.Account{
		{Bank: "cbe", Number: "1000123456789"}, {BranchID: &bole, Bank: "telebirr", Number: "0911234567"},
	}) {
		t.Errorf("Goom Verify got %+v", sent)
	}
	var read banks.BankAccounts
	c.must(c.owner, "GET", "/bank-accounts", nil, 200).decode(&read)
	if !reflect.DeepEqual(read, got) {
		t.Errorf("read back %+v, want %+v", read, got)
	}

	// The change is in the audit log, with the lists before and after.
	var action, details string
	var staff uuid.UUID
	if err := c.db.QueryRow(context.Background(),
		`SELECT action, staff_id, details::text FROM audit_log ORDER BY seq DESC LIMIT 1`).Scan(&action, &staff, &details); err != nil {
		t.Fatal(err)
	}
	if action != "bank_accounts.replaced" || staff != c.owner.StaffID || !bytes.Contains([]byte(details), []byte("0911234567")) {
		t.Errorf("audit: %s by %s, %s", action, staff, details)
	}

	// Goom Verify cannot be reached: the change is kept, not sent.
	c.partner.Unreachable(true)
	got = c.setAccounts(list[:1])
	if got.Sent || len(got.Accounts) != 1 {
		t.Errorf("with Goom Verify unreachable: %+v", got)
	}
	if err := c.banks.SendAccounts(context.Background()); err == nil {
		t.Error("a send with no answer did not fail")
	}
	// It comes back: the job sends it, once.
	c.partner.Unreachable(false)
	for range 2 {
		if err := c.banks.SendAccounts(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	c.must(c.owner, "GET", "/bank-accounts", nil, 200).decode(&read)
	sent = c.partner.Accounts()
	if !read.Sent || len(sent) != 2 || len(sent[1]) != 1 {
		t.Errorf("after the job: sent %v, Goom Verify got %d lists", read.Sent, len(sent))
	}

	// An empty list removes them all, and is sent too.
	if got := c.setAccounts([]banks.BankAccount{}); len(got.Accounts) != 0 || !got.Sent {
		t.Errorf("an empty list: %+v", got)
	}
	if sent := c.partner.Accounts(); len(sent) != 3 || len(sent[2]) != 0 {
		t.Errorf("Goom Verify got %v", sent)
	}
}

func TestBadAccountLists(t *testing.T) {
	c := newCafe(t)
	c.refresh()
	nowhere, bole := uuid.New(), c.bole
	for _, tc := range []struct {
		name string
		body any
		want map[string]string
	}{
		{"no list", map[string]any{"accounts": nil}, map[string]string{"accounts": "required"}},
		{"too many", map[string]any{"accounts": make([]banks.BankAccount, 101)}, map[string]string{"accounts": "too_many"}},
		{"each wrong", map[string]any{"accounts": []banks.BankAccount{
			{Bank: "cbe", Number: "1000123456789"},
			{Bank: "nib", Number: "123"},
			{Bank: "telebirr", Number: "0911 234 567"},
			{BranchID: &nowhere, Bank: "telebirr", Number: "0911234567"},
			{BranchID: &bole, Bank: "cbe", Number: "1000123456789"},
			{BranchID: &bole, Bank: "dashen", Number: "111"},
			{BranchID: &bole, Bank: "dashen", Number: "222"},
			{Bank: "cbe", Number: "2000"},
		}}, map[string]string{
			"accounts.1.bank":      "unknown_bank",
			"accounts.2.number":    "invalid",
			"accounts.3.branch_id": "unknown_branch",
			"accounts.4.number":    "duplicate",
			"accounts.6.bank":      "duplicate_bank",
			"accounts.7.bank":      "duplicate_bank",
		}},
	} {
		a := c.do(c.owner, "PUT", "/bank-accounts", tc.body)
		if a.status != 422 || a.code() != apierr.CodeValidationFailed || !reflect.DeepEqual(a.fields(), tc.want) {
			t.Errorf("%s: %d %s, want the fields %v", tc.name, a.status, a.body, tc.want)
		}
	}
	// Nothing was saved or sent.
	var read banks.BankAccounts
	c.must(c.owner, "GET", "/bank-accounts", nil, 200).decode(&read)
	if len(read.Accounts) != 0 || read.ChangedAt != nil || len(c.partner.Accounts()) != 0 {
		t.Errorf("after refusals: %+v", read)
	}
}

func TestOnlyTheOwnerKeepsTheAccounts(t *testing.T) {
	c := newCafe(t)
	c.refresh()
	for _, who := range []*actor.Actor{c.sara, c.dawit} {
		if a := c.do(who, "GET", "/bank-accounts", nil); a.status != 403 {
			t.Errorf("%s reads: %d", who.Role, a.status)
		}
		if a := c.do(who, "PUT", "/bank-accounts", map[string]any{"accounts": []any{}}); a.status != 403 {
			t.Errorf("%s replaces: %d", who.Role, a.status)
		}
	}
}

// Without Goom Verify's address, the accounts are kept and not sent.
func TestWithoutGoomVerify(t *testing.T) {
	c := newCafe(t)
	c.refresh()
	c.banks = banks.New(c.db, audit.New(c.clock), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), c.clock)
	got := c.setAccounts([]banks.BankAccount{{Bank: "cbe", Number: "1000123456789"}})
	if got.Sent || len(got.Accounts) != 1 || len(c.partner.Accounts()) != 0 {
		t.Errorf("without Goom Verify: %+v", got)
	}
}

// The waiter app's list: every bank Goom Verify checks, in its order, by
// its code; one that is not working is down.
func TestTheWaiterAppsBanks(t *testing.T) {
	c := newCafe(t)
	c.partner.SetStatus("dashen", "down")
	c.partner.SetStatus("cbe_birr", "off")
	c.refresh()
	// Accounts: telebirr for the whole cafe, CBE for Bole (Dawit's branch),
	// Dashen for another branch only.
	c.exec(`DELETE FROM bank_accounts`)
	c.exec(`INSERT INTO bank_accounts (position, branch_id, bank, number) VALUES (0, NULL, 'telebirr', '0911234567'),
		(1, $1, 'cbe', '1000123456789'), (2, $2, 'dashen', '5000123456789')`, c.bole, c.piassa)
	var got []banks.AppBank
	c.must(c.dawit, "GET", "/banks", nil, 200).decode(&got)
	want := []banks.AppBank{
		{ID: "cbe", Name: got[0].Name, Ours: true}, {ID: "telebirr", Name: "Telebirr", Ours: true},
		{ID: "cbe_birr", Name: got[2].Name, Down: true}, {ID: "dashen", Name: got[3].Name, Down: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("banks = %+v, want %+v", got, want)
	}
}
