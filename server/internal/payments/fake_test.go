package payments_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/goomverify/faketest"
	"goomcafe.et/server/internal/payments"
)

// againstTheFake is the cafe, its checks sent by the real client to the
// fake Goom Verify (GOO-147). Staging waits for GOO-67; these tests are the
// ones it will run. The clock starts now: the fake takes a first try's time
// only near its own.
func againstTheFake(t *testing.T) (*cafe, *faketest.Fake) {
	f := faketest.Use(t)
	c := newCafe(t)
	gv := goomverify.New(f.URL, f.Key)
	// The fake holds the cafe's accounts, as the banks job sends them.
	if _, err := gv.ReplaceAccounts(context.Background(), []goomverify.Account{
		{Bank: "telebirr", Number: "0911234567"}, {BranchID: &c.bole, Bank: "cbe", Number: "1000123456789"},
	}); err != nil {
		t.Fatal(err)
	}
	c.start(gv)
	c.clock.Set(time.Now())
	return c, f
}

// The plan's exit: a table pays 860 with one telebirr receipt, checked
// through Goom Verify, and closes. Then every other answer of a check,
// each saving nothing.
func TestEveryAnswerAgainstTheFakeGoomVerify(t *testing.T) {
	c, f := againstTheFake(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000)

	// Landed in the cafe's account at another bank; asked again as "Bank
	// to bank", with the first try's time.
	body := receipt("OB24ABC123-540")
	got := c.check(c.dawit, eight, body)
	if got.Result != "wrong_account" || got.LandedBank == nil || *got.LandedBank != "cbe" || got.Payment != nil {
		t.Fatalf("the other bank: %+v", got)
	}
	body["into_bank"] = "cbe"
	if got := c.check(c.dawit, eight, body); got.Result != "verified" || *got.Payment.Bank != "telebirr" ||
		got.Payment.IntoBank == nil || *got.Payment.IntoBank != "cbe" || got.DueCents != 0 || !got.Settled {
		t.Errorf("bank to bank: %+v", got)
	}

	got = c.check(c.dawit, seven, receipt("FT24ABC123-860"))
	p := got.Payment
	if got.Result != "verified" || !got.Settled || got.DueCents != 0 || p.AmountCents != 86000 || p.SalesCents != 86000 ||
		*p.Bank != "telebirr" || p.IntoBank != nil || *p.Reference != "FT24ABC123" || p.PayerName == nil || p.PaidAt == nil {
		t.Fatalf("860 by telebirr: %+v", got)
	}

	nine := c.visit(c.bole, 9, 54000)
	// The fake says verified every time: the server's own list says used.
	if got := c.check(c.dawit, nine, receipt("FT24ABC123-860")); got.Result != "already_used" || got.AlreadyUsed == nil ||
		got.AlreadyUsed.TableNumber != 7 {
		t.Errorf("the same receipt again: %+v", got)
	}
	for _, tc := range []struct{ ref, result string }{
		{"NF24ABC123", "not_found"},
		{"WA24ABC123", "wrong_account"},
		{"OLD4ABC123", "old_receipt"},
		{"TRY4ABC123", "bank_slow"},
		{"BAD4ABC123", "invalid"},
	} {
		got := c.check(c.dawit, nine, receipt(tc.ref))
		if got.Result != tc.result || got.Payment != nil || got.DueCents != 54000 {
			t.Errorf("%s: %+v", tc.ref, got)
		}
		if tc.result == "old_receipt" && got.PaidAt == nil {
			t.Errorf("an old receipt without its time: %+v", got)
		}
	}
	f.Do("PUT", "/_fake/banks/telebirr", map[string]bool{"down": true}, nil)
	if got := c.check(c.dawit, nine, receipt("FT24DOWN01")); got.Result != "bank_down" {
		t.Errorf("at a bank that is down: %+v", got)
	}

	if n := c.count(`SELECT count(*) FROM payments`); n != 2 {
		t.Errorf("%d payments, want 2", n)
	}
	if n := c.count(`SELECT count(*) FROM check_tries`); n != 10 {
		t.Errorf("%d tries, want 10", n)
	}
	// What Goom Verify received: Bole's checks, and the second try with
	// the time of the first.
	var sent struct {
		Checks []struct {
			BranchID  uuid.UUID  `json:"branch_id"`
			FromBank  string     `json:"from_bank"`
			ToBank    string     `json:"to_bank"`
			ScannedAt *time.Time `json:"scanned_at"`
		} `json:"checks"`
	}
	f.Do("GET", "/_fake/checks", nil, &sent)
	if len(sent.Checks) != 10 {
		t.Fatalf("the fake got %d checks, want 10", len(sent.Checks))
	}
	for _, s := range sent.Checks {
		if s.BranchID != c.bole {
			t.Errorf("a check of branch %s", s.BranchID)
		}
	}
	if b2b := sent.Checks[1]; b2b.FromBank != "telebirr" || b2b.ToBank != "cbe" || b2b.ScannedAt == nil {
		t.Errorf("bank to bank sent %+v", b2b)
	}
}

// When Goom Verify refuses the cafe, the waiter is told, and nothing is
// saved but the try.
func TestGoomVerifyRefusingTheCafe(t *testing.T) {
	c, f := againstTheFake(t)
	seven := c.visit(c.bole, 7, 86000)
	for code, result := range map[string]string{
		"checks_off": "checks_off", "key_invalid": "checks_off", "address_not_allowed": "checks_off", "over_limit": "over_limit",
	} {
		f.Do("PUT", "/_fake/refuse", map[string]string{"code": code}, nil)
		got := c.check(c.dawit, seven, receipt("FT24REF001"))
		if got.Result != result || got.Payment != nil || (code == "over_limit") != (got.RetryAfterSeconds != nil) {
			t.Errorf("%s: %+v", code, got)
		}
	}
	if n := c.count(`SELECT count(*) FROM payments`); n != 0 {
		t.Errorf("%d payments", n)
	}
}

// The plan's bold line, against the fake: two phones send the same receipt
// at the same moment, and exactly one payment exists.
func TestTwoPhonesAtOnceAgainstTheFake(t *testing.T) {
	c, _ := againstTheFake(t)
	tables := []uuid.UUID{c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 86000)}
	results := make([]payments.CheckAnswer, 2)
	var wg sync.WaitGroup
	for i, v := range tables {
		wg.Go(func() {
			a := c.do(c.dawit, "POST", "/visits/"+v.String()+"/checks", receipt("FT24RACE01-860"))
			if a.status != 200 {
				t.Errorf("%d %s", a.status, a.body)
				return
			}
			a.decode(&results[i])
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
