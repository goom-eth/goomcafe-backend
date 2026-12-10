package goomverify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/logx"
)

// FakeURLVar names the fake Goom Verify these tests run against
// (fake-goomverify/README.md). CI starts it; on a developer's machine:
//
//	cd fake-goomverify && go run ./cmd/fake-goomverify
//	GOOMCAFE_TEST_GOOMVERIFY_URL=http://127.0.0.1:8090 go test ./internal/goomverify/
const FakeURLVar = "GOOMCAFE_TEST_GOOMVERIFY_URL"

// fakeKey is the partner key the fake accepts unless told another.
const fakeKey = "fake-partner-key"

// fake is the fake Goom Verify, reset for this test. Without its address
// the test is skipped, except in CI, where a skipped test would hide it.
type fake struct {
	t    *testing.T
	base string
}

func useFake(t *testing.T) *fake {
	t.Helper()
	base := os.Getenv(FakeURLVar)
	if base == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set: CI starts the fake Goom Verify for these tests", FakeURLVar)
		}
		t.Skipf("no fake Goom Verify: set %s", FakeURLVar)
	}
	f := &fake{t: t, base: base}
	f.do("POST", "/_fake/reset", nil, nil)
	t.Cleanup(func() { f.do("POST", "/_fake/reset", nil, nil) })
	return f
}

func (f *fake) client() *Client {
	return New(f.base, func(context.Context) (logx.Secret, error) { return fakeKey, nil })
}

// do calls one of the fake's switches.
func (f *fake) do(method, path string, in, out any) {
	f.t.Helper()
	var body bytes.Buffer
	if in != nil {
		_ = json.NewEncoder(&body).Encode(in)
	}
	req, _ := http.NewRequest(method, f.base+path, &body)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("the fake Goom Verify at %s: %v", f.base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		f.t.Fatalf("%s %s: %d", method, path, resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			f.t.Fatal(err)
		}
	}
}

// Each answer of a check, against the fake (GOO-112's done-when; the same
// receipts as the test scenarios, GOO-130).
func TestEveryAnswerAgainstTheFake(t *testing.T) {
	f := useFake(t)
	c := f.client()
	ctx := context.Background()
	branch := uuid.New()
	check := func(provider, ref string, more ...func(*CheckRequest)) CheckResult {
		t.Helper()
		req := CheckRequest{BranchID: branch, Provider: provider, Channel: "typed", QueryRef: ref}
		for _, m := range more {
			m(&req)
		}
		got, err := c.Check(ctx, req)
		if err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
		return got
	}

	// The branch's own account at telebirr, and the cafe's at CBE.
	if _, err := c.ReplaceAccounts(ctx, []Account{
		{Bank: "cbe", Number: "1000123456789"},
		{BranchID: &branch, Bank: "telebirr", Number: "0911234567"},
	}); err != nil {
		t.Fatal(err)
	}
	var held struct {
		Accounts []Account `json:"accounts"`
	}
	f.do("GET", "/_fake/accounts", nil, &held)
	if len(held.Accounts) != 2 || held.Accounts[0].BranchID != nil || *held.Accounts[1].BranchID != branch {
		t.Errorf("the fake holds %+v", held.Accounts)
	}

	got := check("telebirr", "FT24ABC123-860")
	if got.Result != Verified || got.AmountCents != 86000 || got.Reference != "FT24ABC123" || got.PayerName == "" ||
		got.PaidAt == nil || got.ReceivedInto == nil || *got.ReceivedInto != (Account{Bank: "telebirr", Number: "0911234567"}) {
		t.Errorf("verified: %+v", got)
	}
	if got := check("telebirr", "NF24ABC123"); got.Result != NotFound {
		t.Errorf("not found: %+v", got)
	}
	if got := check("telebirr", "WA24ABC123"); got.Result != WrongAccount || got.LandedBank != nil {
		t.Errorf("someone else's account: %+v", got)
	}
	got = check("telebirr", "OB24ABC123")
	if got.Result != WrongAccount || got.LandedBank == nil || *got.LandedBank != "cbe" {
		t.Fatalf("the cafe's other bank: %+v", got)
	}
	// Asked again as "Bank to bank", counting from the first try.
	first := time.Now().Add(-5 * time.Minute).UTC().Truncate(time.Second)
	got = check(*got.LandedBank, "OB24ABC123", func(r *CheckRequest) {
		r.FromBank, r.ToBank, r.ScannedAt = "telebirr", "cbe", &first
	})
	if got.Result != Verified || got.FromBank != "telebirr" || got.ReceivedInto.Bank != "cbe" {
		t.Errorf("bank to bank: %+v", got)
	}
	if got := check("telebirr", "OLD4ABC123"); got.Result != OldReceipt || got.PaidAt == nil {
		t.Errorf("old: %+v", got)
	}
	if got := check("telebirr", "TRY4ABC123"); got.Result != BankSlow {
		t.Errorf("slow: %+v", got)
	}
	if got := check("telebirr", "BAD4ABC123"); got.Result != Invalid || got.Message == nil {
		t.Errorf("invalid: %+v", got)
	}

	// A bank that is down: in the list, and in a check there.
	f.do("PUT", "/_fake/banks/dashen", map[string]bool{"down": true}, nil)
	banks, err := c.Banks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	down := map[string]bool{}
	for _, b := range banks.Banks {
		down[b.Code] = b.Status == "down"
	}
	if !down["dashen"] || down["cbe"] || len(banks.Banks) < 2 {
		t.Errorf("banks: %+v", banks)
	}
	if got := check("dashen", "FT24ABC123"); got.Result != BankDown {
		t.Errorf("at a bank that is down: %+v", got)
	}

	// What the fake received: the first try's time on the second try.
	var sent struct {
		Checks []struct {
			ScannedAt *time.Time `json:"scanned_at"`
			FromBank  string     `json:"from_bank"`
		} `json:"checks"`
	}
	f.do("GET", "/_fake/checks", nil, &sent)
	if len(sent.Checks) != 9 {
		t.Fatalf("the fake got %d checks, want 9", len(sent.Checks))
	}
	if b2b := sent.Checks[4]; b2b.FromBank != "telebirr" || b2b.ScannedAt == nil || !b2b.ScannedAt.Equal(first) {
		t.Errorf("bank to bank sent %+v", b2b)
	}
	if sent.Checks[0].ScannedAt != nil {
		t.Error("a first try sent scanned_at")
	}
}

func TestRefusalsAgainstTheFake(t *testing.T) {
	f := useFake(t)
	ctx := context.Background()
	req := CheckRequest{BranchID: uuid.New(), Provider: "telebirr", Channel: "qr", QueryRef: "FT24ABC123"}

	wrongKey := New(f.base, func(context.Context) (logx.Secret, error) { return "not-the-partner-key", nil })
	var r *Refused
	if _, err := wrongKey.Check(ctx, req); !errors.As(err, &r) || r.Status != 401 || r.Code != KeyInvalid {
		t.Errorf("a wrong key: %v", err)
	}
	for code, status := range map[string]int{ChecksOff: 403, AddressNotAllowed: 403, OverLimit: 429, KeyInvalid: 401} {
		f.do("PUT", "/_fake/refuse", map[string]string{"code": code}, nil)
		_, err := f.client().Check(ctx, req)
		if !errors.As(err, &r) || r.Status != status || r.Code != code || (code == OverLimit) != (r.RetryAfter > 0) {
			t.Errorf("%s: %v", code, err)
		}
	}
	f.do("PUT", "/_fake/refuse", map[string]string{"code": ""}, nil)

	// A first try's time older than 30 minutes is a request Goom Verify
	// does not take.
	old := time.Now().Add(-time.Hour)
	stale := req
	stale.ScannedAt = &old
	if _, err := f.client().Check(ctx, stale); !errors.As(err, &r) || r.Code != ValidationFailed {
		t.Errorf("a first try an hour ago: %v", err)
	}

	// Slower than the time limit: no answer.
	f.do("PUT", "/_fake/delay", map[string]int{"ms": 1500}, nil)
	c := f.client()
	c.checkLimit = 200 * time.Millisecond
	if _, err := c.Check(ctx, req); !errors.Is(err, ErrUnreachable) {
		t.Errorf("a slow answer: %v", err)
	}
}
