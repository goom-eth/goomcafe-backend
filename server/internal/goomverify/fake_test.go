package goomverify

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify/faketest"
	"goomcafe.et/server/internal/platform/logx"
)

// fakeClient is a client of the fake, with the key it accepts.
func fakeClient(f *faketest.Fake) *Client {
	return New(f.URL, f.Key)
}

// Each answer of a check, against the fake (GOO-112's done-when; the same
// receipts as the test scenarios, GOO-130).
func TestEveryAnswerAgainstTheFake(t *testing.T) {
	f := faketest.Use(t)
	c := fakeClient(f)
	ctx := context.Background()
	branch := uuid.New()
	check := func(bank, ref string, more ...func(*CheckRequest)) CheckResult {
		t.Helper()
		req := CheckRequest{BranchID: branch, FromBank: bank, Channel: "typed", QueryRef: ref}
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
	f.Do("GET", "/_fake/accounts", nil, &held)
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
	got = check("telebirr", "OB24ABC123", func(r *CheckRequest) {
		r.ToBank, r.ScannedAt = *got.LandedBank, &first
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
	if got := check("telebirr", "BAD4ABC123"); got.Result != Invalid || got.Reason == nil || *got.Reason != WrongShape || got.Message == nil {
		t.Errorf("invalid: %+v", got)
	}
	// CBE Birr money into CBE: its twin is CBE's number.
	if got := check("cbe_birr", "CB11ABC123", func(r *CheckRequest) { r.ToBank = "cbe" }); got.Twin == nil ||
		*got.Twin != (Twin{Bank: "cbe", Reference: "FTCB11ABC123"}) {
		t.Errorf("a twin: %+v", got)
	}

	// A bank that is down: in the list, and in a check there.
	f.Do("PUT", "/_fake/banks/dashen", map[string]bool{"down": true}, nil)
	banks, err := c.Banks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	down := map[string]bool{}
	for _, b := range banks.Banks {
		down[b.Code] = b.Status == "down"
	}
	if !down["dashen"] || down["cbe"] || len(banks.Banks) != 6 {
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
			ToBank    string     `json:"to_bank"`
		} `json:"checks"`
	}
	f.Do("GET", "/_fake/checks", nil, &sent)
	if len(sent.Checks) != 10 {
		t.Fatalf("the fake got %d checks, want 10", len(sent.Checks))
	}
	if b2b := sent.Checks[4]; b2b.FromBank != "telebirr" || b2b.ToBank != "cbe" || b2b.ScannedAt == nil || !b2b.ScannedAt.Equal(first) {
		t.Errorf("bank to bank sent %+v", b2b)
	}
	if sent.Checks[0].ScannedAt != nil {
		t.Error("a first try sent scanned_at")
	}
}

func TestRefusalsAgainstTheFake(t *testing.T) {
	f := faketest.Use(t)
	ctx := context.Background()
	req := CheckRequest{BranchID: uuid.New(), FromBank: "telebirr", Channel: "qr", QueryRef: "FT24ABC123"}

	wrongKey := New(f.URL, func(context.Context) (logx.Secret, error) { return "not-the-partner-key", nil })
	var r *Refused
	if _, err := wrongKey.Check(ctx, req); !errors.As(err, &r) || r.Status != 401 || r.Code != KeyInvalid {
		t.Errorf("a wrong key: %v", err)
	}
	for code, status := range map[string]int{ChecksOff: 403, AddressNotAllowed: 403, OverLimit: 429, KeyInvalid: 401} {
		f.Do("PUT", "/_fake/refuse", map[string]string{"code": code}, nil)
		_, err := fakeClient(f).Check(ctx, req)
		if !errors.As(err, &r) || r.Status != status || r.Code != code || (code == OverLimit) != (r.RetryAfter > 0) {
			t.Errorf("%s: %v", code, err)
		}
	}
	f.Do("PUT", "/_fake/refuse", map[string]string{"code": ""}, nil)

	// A first try's time older than 30 minutes is a request Goom Verify
	// does not take.
	old := time.Now().Add(-time.Hour)
	stale := req
	stale.ScannedAt = &old
	if _, err := fakeClient(f).Check(ctx, stale); !errors.As(err, &r) || r.Code != ValidationFailed {
		t.Errorf("a first try an hour ago: %v", err)
	}

	// Slower than the time limit: no answer.
	f.Do("PUT", "/_fake/delay", map[string]int{"ms": 1500}, nil)
	c := fakeClient(f)
	c.checkLimit = 200 * time.Millisecond
	if _, err := c.Check(ctx, req); !errors.Is(err, ErrUnreachable) {
		t.Errorf("a slow answer: %v", err)
	}
}
