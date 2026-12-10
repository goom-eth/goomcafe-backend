package payments_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/goomverify/partnertest"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/apierr"
)

// Every answer of a check is a result, with what the waiter is shown, and
// only verified saves anything (point 20). Each try is kept.
func TestEveryAnswerIsAResult(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	paid := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cbe, invalid := "cbe", "Not a telebirr receipt."

	for _, tc := range []struct {
		answer goomverify.CheckResult
		want   payments.CheckAnswer
	}{
		{goomverify.CheckResult{Result: goomverify.NotFound}, payments.CheckAnswer{Result: "not_found"}},
		{goomverify.CheckResult{Result: goomverify.WrongAccount, LandedBank: &cbe}, payments.CheckAnswer{Result: "wrong_account", LandedBank: &cbe}},
		{goomverify.CheckResult{Result: goomverify.WrongAccount}, payments.CheckAnswer{Result: "wrong_account"}},
		{goomverify.CheckResult{Result: goomverify.OldReceipt, PaidAt: &paid}, payments.CheckAnswer{Result: "old_receipt", PaidAt: &paid}},
		{goomverify.CheckResult{Result: goomverify.BankSlow}, payments.CheckAnswer{Result: "bank_slow"}},
		{goomverify.CheckResult{Result: goomverify.BankDown}, payments.CheckAnswer{Result: "bank_down"}},
		{goomverify.CheckResult{Result: goomverify.Invalid, Message: &invalid}, payments.CheckAnswer{Result: "invalid", Message: &invalid}},
	} {
		c.partner.Answer(tc.answer)
		tc.want.DueCents = 86000
		if got := c.check(c.dawit, v, receipt("CK11ANSWER")); !same(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.answer.Result, got, tc.want)
		}
	}

	// Goom Verify refuses, or does not answer.
	minute := 60
	for _, tc := range []struct {
		name string
		do   func()
		want payments.CheckAnswer
	}{
		{"the key is refused", func() { c.partner.Refuse(goomverify.KeyInvalid) }, payments.CheckAnswer{Result: "checks_off"}},
		{"checks are off", func() { c.partner.Refuse(goomverify.ChecksOff) }, payments.CheckAnswer{Result: "checks_off"}},
		{"another address", func() { c.partner.Refuse(goomverify.AddressNotAllowed) }, payments.CheckAnswer{Result: "checks_off"}},
		{"over the hour's limit", func() { c.partner.Refuse(goomverify.OverLimit) }, payments.CheckAnswer{Result: "over_limit", RetryAfterSeconds: &minute}},
		{"not answered", func() { c.partner.Refuse(""); c.partner.Unreachable(true) }, payments.CheckAnswer{Result: "unreachable"}},
	} {
		tc.do()
		tc.want.DueCents = 86000
		if got := c.check(c.dawit, v, receipt("CK11REFUSE")); !same(got, tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	c.partner.Unreachable(false)

	// Without Goom Verify's address, checks are off.
	c.start(nil)
	if got := c.check(c.dawit, v, receipt("CK11NOGV01")); !same(got, payments.CheckAnswer{Result: "checks_off", DueCents: 86000}) {
		t.Errorf("without Goom Verify: %+v", got)
	}

	if n := c.count(`SELECT count(*) FROM payments`); n != 0 {
		t.Errorf("%d payments", n)
	}
	if n := c.count(`SELECT count(*) FROM check_tries WHERE payment_id IS NULL AND visit_id = $1`, v); n != 13 {
		t.Errorf("%d tries kept, want 13", n)
	}
	if b := c.bill(v); b.State != "open" || b.DueCents != 86000 {
		t.Errorf("bill = %+v", b)
	}
}

func same(a, b payments.CheckAnswer) bool {
	eq := func(x, y *string) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return a.Result == b.Result && a.Payment == nil && a.DueCents == b.DueCents && !a.Settled && a.AlreadyUsed == nil &&
		eq(a.LandedBank, b.LandedBank) && eq(a.Message, b.Message) &&
		(a.PaidAt == nil) == (b.PaidAt == nil) && (a.PaidAt == nil || a.PaidAt.Equal(*b.PaidAt)) &&
		(a.RetryAfterSeconds == nil) == (b.RetryAfterSeconds == nil) && (a.RetryAfterSeconds == nil || *a.RetryAfterSeconds == *b.RetryAfterSeconds)
}

// The 2-hour rule counts from the first try: sent again, the check carries
// that time, for 30 minutes.
func TestTheFirstTryCounts(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	body := receipt("CK11FIRST1")
	c.partner.Answer(goomverify.CheckResult{Result: goomverify.BankSlow}, goomverify.CheckResult{Result: goomverify.BankSlow},
		goomverify.CheckResult{Result: goomverify.BankSlow})
	c.check(c.dawit, v, body)
	first := c.clock.Now()
	c.clock.Advance(10 * time.Minute)
	c.check(c.dawit, v, body)
	c.clock.Advance(25 * time.Minute)
	c.check(c.dawit, v, body)

	sent := c.partner.Checks()
	if len(sent) != 3 || sent[0].ScannedAt != nil || sent[1].ScannedAt == nil || !sent[1].ScannedAt.Equal(first) || sent[2].ScannedAt != nil {
		t.Errorf("scanned_at sent: %v, %v, %v", sent[0].ScannedAt, sent[1].ScannedAt, sent[2].ScannedAt)
	}
	if sent[0].BranchID != c.bole || sent[0].FromBank != "telebirr" || sent[0].ToBank != "" || sent[0].Channel != "qr" ||
		sent[0].QueryRef != "CK11FIRST1" {
		t.Errorf("check sent: %+v", sent[0])
	}
}

// "Bank to bank": the money came from one bank (the tile) into the
// branch's account at another, which the waiter names.
func TestBankToBank(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	body := receipt("CK11B2B001")
	body["bank"], body["into_bank"] = "dashen", "cbe"
	paid := c.clock.Now().Add(-5 * time.Minute)
	c.partner.Answer(goomverify.CheckResult{Result: goomverify.Verified, AmountCents: 86000, FromBank: "dashen",
		ReceivedInto: &goomverify.Account{Bank: "cbe", Number: "1000123456789"},
		PaidAt:       &paid, Reference: "CK11B2B001", PayerName: "Abebe Kebede", Source: "bank"})
	got := c.check(c.dawit, v, body)
	sent := c.partner.Checks()
	if got.Result != "verified" || *got.Payment.Bank != "dashen" || got.Payment.IntoBank == nil || *got.Payment.IntoBank != "cbe" || !got.Settled {
		t.Errorf("answer = %+v", got)
	}
	if sent[0].FromBank != "dashen" || sent[0].ToBank != "cbe" {
		t.Errorf("check sent: %+v", sent[0])
	}
}

// A payment with two numbers (CBE Birr into CBE also has CBE's) pays once:
// by either number, it is already used.
func TestATwinPaysOnce(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 86000)
	paid := c.clock.Now().Add(-5 * time.Minute)
	birr := goomverify.CheckResult{Result: goomverify.Verified, AmountCents: 86000, FromBank: "cbe_birr",
		ReceivedInto: &goomverify.Account{Bank: "cbe", Number: "1000123456789"},
		PaidAt:       &paid, Reference: "CB11TWIN01", Twin: &goomverify.Twin{Bank: "cbe", Reference: "FT26TWIN01"}, Source: "bank"}
	c.partner.Answer(birr)
	body := receipt("CB11TWIN01")
	body["bank"] = "cbe_birr"
	if got := c.check(c.dawit, seven, body); got.Result != "verified" {
		t.Fatalf("CBE Birr into CBE: %+v", got)
	}

	// The same payment, by CBE's number.
	c.partner.Answer(partnertest.Verified(86000, "cbe", "FT26TWIN01"))
	body = receipt("FT26TWIN01")
	body["bank"] = "cbe"
	if got := c.check(c.dawit, eight, body); got.Result != "already_used" || got.AlreadyUsed == nil || got.AlreadyUsed.TableNumber != 7 {
		t.Errorf("by its twin: %+v", got)
	}
	// A receipt whose twin is used keeps nothing of its own number either.
	other := birr
	other.Reference = "CB11TWIN02"
	c.partner.Answer(other)
	body = receipt("CB11TWIN02")
	body["bank"] = "cbe_birr"
	if got := c.check(c.dawit, eight, body); got.Result != "already_used" {
		t.Errorf("a new number with a used twin: %+v", got)
	}
	if n := c.count(`SELECT count(*) FROM used_receipts`); n != 2 {
		t.Errorf("%d numbers used, want 2", n)
	}
	if n := c.count(`SELECT count(*) FROM payments`); n != 1 {
		t.Errorf("%d payments, want 1", n)
	}
}

// Goom Verify answers bank_off for a bank it no longer checks: nothing is
// saved, as for a bank that is down.
func TestABankThatIsOff(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	c.partner.Answer(goomverify.CheckResult{Result: goomverify.BankOff})
	if got := c.check(c.dawit, v, receipt("CK11OFF001")); got.Result != "bank_off" || got.Payment != nil || got.DueCents != 86000 {
		t.Errorf("a bank that is off: %+v", got)
	}
}

func TestWhatACheckRefuses(t *testing.T) {
	c := newCafe(t)
	bole, piassa := c.visit(c.bole, 7, 86000), c.visit(c.piassa, 9, 54000)
	path := "/visits/" + bole.String() + "/checks"
	with := func(change map[string]any) map[string]any {
		body := receipt("CK11REFUSE")
		for k, v := range change {
			if v == nil {
				delete(body, k)
			} else {
				body[k] = v
			}
		}
		return body
	}
	for _, tc := range []struct {
		name string
		body map[string]any
		want map[string]string
	}{
		{"nothing", map[string]any{}, map[string]string{"client_id": "required", "bank": "required", "channel": "invalid", "query_ref": "invalid"}},
		{"a bad client_id", with(map[string]any{"client_id": "7"}), map[string]string{"client_id": "invalid"}},
		{"a bad channel", with(map[string]any{"channel": "nfc"}), map[string]string{"channel": "invalid"}},
		{"a long receipt", with(map[string]any{"query_ref": string(make([]byte, 513))}), map[string]string{"query_ref": "invalid"}},
		{"into the bank it came from", with(map[string]any{"into_bank": "telebirr"}), map[string]string{"into_bank": "invalid"}},
		{"into a bank with no account", with(map[string]any{"into_bank": "dashen"}), map[string]string{"into_bank": "not_ours"}},
		{"a bank Goom Verify does not check", with(map[string]any{"bank": "nib"}), map[string]string{"bank": "unknown_bank"}},
	} {
		a := c.do(c.dawit, "POST", path, tc.body)
		if a.status != 422 || a.code() != apierr.CodeValidationFailed || !equal(a.fields(), tc.want) {
			t.Errorf("%s: %d %s, want %v", tc.name, a.status, a.body, tc.want)
		}
	}
	// CBE is Bole's account, not Piassa's.
	if a := c.do(c.hana, "POST", "/visits/"+piassa.String()+"/checks", with(map[string]any{"bank": "dashen", "into_bank": "cbe"})); a.fields()["into_bank"] != "not_ours" {
		t.Errorf("Piassa at CBE: %d %s", a.status, a.body)
	}
	if a := c.do(c.hana, "POST", path, receipt("CK11REFUSE")); a.status != 404 {
		t.Errorf("another branch's visit: %d", a.status)
	}
	if a := c.do(c.dawit, "POST", "/visits/"+uuid.NewString()+"/checks", receipt("CK11REFUSE")); a.status != 404 {
		t.Errorf("no such visit: %d", a.status)
	}
	if n := len(c.partner.Checks()); n != 0 {
		t.Errorf("Goom Verify was asked %d times", n)
	}
}

func equal(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// One phone cannot use up the cafe's checks: a few in a row, then four a
// minute.
func TestAWaitersChecksAreLimited(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	path := "/visits/" + v.String() + "/checks"
	for i := range 6 {
		if a := c.do(c.dawit, "POST", path, receipt("CK11LIMIT1")); a.status != 200 {
			t.Fatalf("check %d: %d %s", i+1, a.status, a.body)
		}
	}
	if a := c.do(c.dawit, "POST", path, receipt("CK11LIMIT1")); a.status != 429 || a.code() != apierr.CodeRateLimited {
		t.Errorf("the seventh: %d %s", a.status, a.body)
	}
	// Another waiter has their own.
	if a := c.do(c.sara, "POST", path, receipt("CK11LIMIT1")); a.status != 200 {
		t.Errorf("Sara: %d %s", a.status, a.body)
	}
	c.clock.Advance(15 * time.Second)
	if a := c.do(c.dawit, "POST", path, receipt("CK11LIMIT1")); a.status != 200 {
		t.Errorf("after 15 seconds: %d %s", a.status, a.body)
	}
}
