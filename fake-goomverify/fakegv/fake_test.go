package fakegv_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"goomcafe.et/fake-goomverify/fakegv"
)

var (
	now    = time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	branch = "3f8e2c1a-6b7d-4e9f-a0b1-c2d3e4f5a6b7"
)

type fake struct {
	t   *testing.T
	url string
}

// start starts a fake that holds the branch's telebirr account and the
// cafe's CBE account.
func start(t *testing.T) *fake {
	t.Helper()
	srv := httptest.NewServer(fakegv.New(fakegv.Options{Now: func() time.Time { return now }}))
	t.Cleanup(srv.Close)
	f := &fake{t: t, url: srv.URL}
	f.accounts([]map[string]any{
		{"branch_id": branch, "bank": "telebirr", "number": "0911234567"},
		{"branch_id": nil, "bank": "cbe", "number": "1000123456789"},
	})
	return f
}

func (f *fake) accounts(list []map[string]any) {
	f.t.Helper()
	if got := f.call("PUT", "/partner/v1/accounts", fakegv.DefaultKey, map[string]any{"accounts": list}); got.status != 200 {
		f.t.Fatalf("PUT accounts: %d %s", got.status, got.body)
	}
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func (f *fake) call(method, path, key string, body any) reply {
	f.t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, f.url+path, r)
	if err != nil {
		f.t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return reply{resp.StatusCode, resp.Header, raw}
}

// switchOn sets a switch, which answers 204.
func (f *fake) switchOn(method, path string, body any) {
	f.t.Helper()
	if got := f.call(method, path, "", body); got.status != http.StatusNoContent {
		f.t.Fatalf("%s %s: %d %s", method, path, got.status, got.body)
	}
}

func (f *fake) check(req map[string]any) fakegv.CheckResult {
	f.t.Helper()
	got := f.call("POST", "/partner/v1/check", fakegv.DefaultKey, req)
	if got.status != http.StatusOK {
		f.t.Fatalf("check %v: %d %s", req, got.status, got.body)
	}
	var res fakegv.CheckResult
	if err := json.Unmarshal(got.body, &res); err != nil {
		f.t.Fatal(err)
	}
	return res
}

func receipt(ref string) map[string]any {
	return map[string]any{"branch_id": branch, "from_bank": "telebirr", "channel": "qr", "query_ref": ref}
}

func (r reply) code() string {
	var e struct {
		Error struct {
			Code   string         `json:"code"`
			Fields []fakegv.Field `json:"fields"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.body, &e)
	return e.Error.Code
}

// Every answer, from the number alone: the test receipts of GOO-130.
func TestEveryAnswerFromTheNumber(t *testing.T) {
	f := start(t)
	f.switchOn("PUT", "/_fake/banks/dashen", map[string]any{"down": true})
	f.switchOn("PUT", "/_fake/banks/mpesa", map[string]any{"off": true})

	dashen := receipt("FT24ABC123")
	dashen["from_bank"] = "dashen"
	mpesa := receipt("FT24ABC123")
	mpesa["from_bank"] = "mpesa"
	tooShort := receipt("FT24")
	for _, c := range []struct {
		name string
		req  map[string]any
		want string
	}{
		{"any other number", receipt("FT24ABC123"), fakegv.Verified},
		{"NF", receipt("NF24ABC123"), fakegv.NotFound},
		{"WA", receipt("WA24ABC123"), fakegv.WrongAccount},
		{"OB", receipt("OB24ABC123"), fakegv.WrongAccount},
		{"OLD", receipt("OLD24ABC123"), fakegv.OldReceipt},
		{"TRY", receipt("TRY24ABC123"), fakegv.BankSlow},
		{"BAD", receipt("BAD24ABC123"), fakegv.Invalid},
		{"not a number's shape", tooShort, fakegv.Invalid},
		{"a bank that is down", dashen, fakegv.BankDown},
		{"a bank that is off", mpesa, fakegv.BankOff},
	} {
		if got := f.check(c.req).Result; got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if got := f.check(receipt("BAD24ABC123")); got.Reason == nil || *got.Reason != fakegv.WrongShape || got.Message == nil {
		t.Errorf("BAD: reason %v, message %v", got.Reason, got.Message)
	}
}

func TestAVerifiedReceipt(t *testing.T) {
	f := start(t)

	got := f.check(receipt("ck11abc123-860"))
	if got.AmountCents == nil || *got.AmountCents != 86000 {
		t.Errorf("-860 pays %v cents, want 86000", got.AmountCents)
	}
	if got.Reference != "CK11ABC123" || got.FromBank != "telebirr" || got.PayerName == "" || got.Source != "bank" {
		t.Errorf("verified = %+v", got)
	}
	if got.PaidAt == nil || !got.PaidAt.Before(now) || now.Sub(*got.PaidAt) > 30*time.Minute {
		t.Errorf("paid at %v, want a little before %v", got.PaidAt, now)
	}
	if got.LandedBank != nil || got.Reason != nil || got.Message != nil || got.Twin != nil {
		t.Errorf("landed_bank %v, reason %v, message %v, twin %v: want null", got.LandedBank, got.Reason, got.Message, got.Twin)
	}

	// Without an ending, 100.00.
	if got := f.check(receipt("CK11ABC124")); *got.AmountCents != 10000 {
		t.Errorf("no ending pays %d cents, want 10000", *got.AmountCents)
	}
	// An Abyssinia QR alone, for money into another bank of the cafe; into
	// the cafe's Abyssinia account, the bank is asked.
	abyssinia := receipt("FT24ABC125")
	abyssinia["from_bank"] = "abyssinia"
	if got := f.check(abyssinia); got.Source != "abyssinia_qr" || got.ReceivedInto.Bank != "cbe" {
		t.Errorf("Abyssinia QR into CBE: source %q, into %+v", got.Source, got.ReceivedInto)
	}
	f.accounts([]map[string]any{{"branch_id": nil, "bank": "abyssinia", "number": "12345678"}})
	if got := f.check(abyssinia); got.Source != "bank" || got.ReceivedInto.Bank != "abyssinia" {
		t.Errorf("Abyssinia QR into Abyssinia: source %q, into %+v", got.Source, got.ReceivedInto)
	}
}

// CBE Birr money into CBE has two numbers: the twin is CBE's.
func TestATwin(t *testing.T) {
	f := start(t)
	birr := receipt("CB11ABC123-860")
	birr["from_bank"], birr["to_bank"] = "cbe_birr", "cbe"
	got := f.check(birr)
	if got.Result != fakegv.Verified || got.Twin == nil || *got.Twin != (fakegv.Twin{Bank: "cbe", Reference: "FTCB11ABC123"}) {
		t.Errorf("CBE Birr into CBE: %s, twin %+v", got.Result, got.Twin)
	}
}

// With no account the receipt can be looked up against, there is nothing to
// verify.
func TestNoAccount(t *testing.T) {
	f := start(t)
	f.accounts([]map[string]any{})
	got := f.check(receipt("FT24ABC123"))
	if got.Result != fakegv.Invalid || got.Reason == nil || *got.Reason != fakegv.NoAccount {
		t.Errorf("no accounts: %s, reason %v", got.Result, got.Reason)
	}
	// Bank to bank, into a bank where the cafe has no account.
	f.accounts([]map[string]any{{"branch_id": nil, "bank": "cbe", "number": "1000123456789"}})
	into := receipt("FT24ABC123")
	into["to_bank"] = "dashen"
	if got := f.check(into); got.Result != fakegv.Invalid || *got.Reason != fakegv.NoAccount {
		t.Errorf("into Dashen, with no account there: %s, reason %v", got.Result, got.Reason)
	}
}

// There is no "already used": the same receipt is verified every time.
// Goom Cafe keeps its own list of the receipts that paid a bill.
func TestNeverAlreadyUsed(t *testing.T) {
	f := start(t)
	for range 3 {
		if got := f.check(receipt("CK11ABC123-860")).Result; got != fakegv.Verified {
			t.Fatalf("the same receipt again: %s", got)
		}
	}
}

// "OB": the money reached the branch's account at another bank. Asked again
// as "Bank to bank", it is verified.
func TestBankToBank(t *testing.T) {
	f := start(t)

	first := f.check(receipt("OB24AAA999"))
	if first.Result != fakegv.WrongAccount || first.LandedBank == nil || *first.LandedBank != "cbe" {
		t.Fatalf("OB: %s, landed at %v; want wrong_account at cbe", first.Result, first.LandedBank)
	}

	again := receipt("OB24AAA999")
	again["to_bank"] = "cbe"
	second := f.check(again)
	if second.Result != fakegv.Verified || second.FromBank != "telebirr" ||
		!reflect.DeepEqual(second.ReceivedInto, &fakegv.ReceivedInto{Bank: "cbe", Number: "1000123456789"}) {
		t.Errorf("Bank to bank: %+v", second)
	}

	// "WA" is someone else's account: nowhere to go. So is "OB" when the
	// cafe has no account at another bank.
	if got := f.check(receipt("WA24AAA999")); got.LandedBank != nil {
		t.Errorf("WA landed at %v, want null", *got.LandedBank)
	}
	f.accounts([]map[string]any{{"branch_id": branch, "bank": "telebirr", "number": "0911234567"}})
	if got := f.check(receipt("OB24AAA999")); got.Result != fakegv.WrongAccount || got.LandedBank != nil {
		t.Errorf("OB with one bank: %s, landed at %v", got.Result, got.LandedBank)
	}
}

func TestAnOldReceiptSaysWhen(t *testing.T) {
	f := start(t)
	got := f.check(receipt("OLD24ABC123"))
	if got.PaidAt == nil || now.Sub(*got.PaidAt) <= 2*time.Hour {
		t.Errorf("old receipt paid at %v, want more than 2 hours before %v", got.PaidAt, now)
	}
}

// Every result on demand, whatever the number; then the number decides
// again.
func TestEveryAnswerOnDemand(t *testing.T) {
	f := start(t)
	f.switchOn("PUT", "/_fake/next", map[string]any{"results": fakegv.Results})
	for _, want := range fakegv.Results {
		if got := f.check(receipt("FT24ABC123")).Result; got != want {
			t.Errorf("forced %s, got %s", want, got)
		}
	}
	if got := f.check(receipt("NF24ABC123")).Result; got != fakegv.NotFound {
		t.Errorf("after the forced answers, NF gives %s", got)
	}

	if got := f.call("PUT", "/_fake/next", "", map[string]any{"results": []string{"already_used"}}); got.status != 422 {
		t.Errorf("forcing a result that does not exist: %d", got.status)
	}
}

// The refusals of the partner API, for point 11 of the plan: each has its
// own status and code.
func TestRefusals(t *testing.T) {
	f := start(t)
	check := func(key string) reply {
		return f.call("POST", "/partner/v1/check", key, receipt("FT24ABC123"))
	}

	if got := check(""); got.status != 401 || got.code() != fakegv.KeyInvalid {
		t.Errorf("no key: %d %s", got.status, got.code())
	}
	if got := check("another-key"); got.status != 401 || got.code() != fakegv.KeyInvalid {
		t.Errorf("a wrong key: %d %s", got.status, got.code())
	}

	for _, c := range []struct {
		code   string
		status int
	}{
		{fakegv.ChecksOff, 403},
		{fakegv.AddressNotAllowed, 403},
		{fakegv.OverLimit, 429},
		{fakegv.KeyInvalid, 401},
	} {
		f.switchOn("PUT", "/_fake/refuse", map[string]any{"code": c.code})
		// Every partner call is refused, with the right key.
		for name, got := range map[string]reply{
			"check": f.call("POST", "/partner/v1/check", fakegv.DefaultKey, receipt("FT24ABC123")),
			"banks": f.call("GET", "/partner/v1/banks", fakegv.DefaultKey, nil),
		} {
			if got.status != c.status || got.code() != c.code {
				t.Errorf("refuse %s, %s: %d %s", c.code, name, got.status, got.code())
			}
			if c.code == fakegv.OverLimit && got.header.Get("Retry-After") == "" {
				t.Errorf("over_limit, %s: no Retry-After", name)
			}
		}
	}

	f.switchOn("PUT", "/_fake/refuse", map[string]any{"code": ""})
	if got := check(fakegv.DefaultKey); got.status != 200 {
		t.Errorf("refusal switched off: %d", got.status)
	}
}

func TestBanks(t *testing.T) {
	f := start(t)
	statusOf := func() map[string]string {
		got := f.call("GET", "/partner/v1/banks", fakegv.DefaultKey, nil)
		var body struct {
			Banks     []fakegv.Bank `json:"banks"`
			CheckedAt time.Time     `json:"checked_at"`
		}
		if err := json.Unmarshal(got.body, &body); err != nil || got.status != 200 {
			t.Fatalf("banks: %d %s", got.status, got.body)
		}
		out := map[string]string{}
		for _, b := range body.Banks {
			out[b.Code] = b.Status
		}
		return out
	}

	if got := statusOf(); got["dashen"] != "working" || got["telebirr"] != "working" {
		t.Errorf("at the start: %v", got)
	}
	f.switchOn("PUT", "/_fake/banks/dashen", map[string]any{"down": true})
	f.switchOn("PUT", "/_fake/banks/mpesa", map[string]any{"off": true})
	if got := statusOf(); got["dashen"] != "down" || got["mpesa"] != "off" || got["cbe"] != "working" {
		t.Errorf("Dashen down, M-PESA off: %v", got)
	}
	if got := statusOf(); len(got) != 6 || got["awash"] != "" {
		t.Errorf("Goom Verify's six banks: %v", got)
	}
	f.switchOn("POST", "/_fake/reset", nil)
	if got := statusOf(); got["dashen"] != "working" {
		t.Errorf("after reset: %v", got)
	}
	if got := f.call("PUT", "/_fake/banks/nobank", "", map[string]any{"down": true}); got.status != 404 {
		t.Errorf("an unknown bank: %d", got.status)
	}
}

func TestAccounts(t *testing.T) {
	f := start(t)
	f.accounts([]map[string]any{
		{"branch_id": nil, "bank": "cbe", "number": "1000123456789"},
		{"branch_id": branch, "bank": "telebirr", "number": "0911234567"},
	})

	held := f.call("GET", "/_fake/accounts", "", nil)
	var body struct {
		Accounts []fakegv.Account `json:"accounts"`
	}
	if err := json.Unmarshal(held.body, &body); err != nil || len(body.Accounts) != 2 || body.Accounts[0].BranchID != nil {
		t.Errorf("the fake holds %s", held.body)
	}

	// A verified payment names the branch's account; the cafe's counts at a
	// bank where the branch has none.
	if got := f.check(receipt("FT24ABC123")).ReceivedInto; *got != (fakegv.ReceivedInto{Bank: "telebirr", Number: "0911234567"}) {
		t.Errorf("into the branch's telebirr: %+v", got)
	}
	cbe := receipt("FT24ABC123")
	cbe["from_bank"] = "cbe"
	if got := f.check(cbe).ReceivedInto; *got != (fakegv.ReceivedInto{Bank: "cbe", Number: "1000123456789"}) {
		t.Errorf("into the cafe's CBE: %+v", got)
	}

	// The list replaces the one before.
	f.call("PUT", "/partner/v1/accounts", fakegv.DefaultKey, map[string]any{"accounts": []map[string]any{}})
	held = f.call("GET", "/_fake/accounts", "", nil)
	if err := json.Unmarshal(held.body, &body); err != nil || len(body.Accounts) != 0 {
		t.Errorf("after an empty list: %s", held.body)
	}

	for _, bad := range []map[string]any{
		{},
		{"accounts": []map[string]any{{"branch_id": "Bole", "bank": "cbe", "number": "1"}}},
		{"accounts": []map[string]any{{"branch_id": nil, "bank": "nobank", "number": "1"}}},
		{"accounts": []map[string]any{{"branch_id": nil, "bank": "cbe", "number": " "}}},
	} {
		if got := f.call("PUT", "/partner/v1/accounts", fakegv.DefaultKey, bad); got.status != 422 || got.code() != fakegv.ValidationFailed {
			t.Errorf("accounts %v: %d %s", bad, got.status, got.code())
		}
	}
}

// What the core sent can be read back, to test the core's requests.
func TestChecksAreKept(t *testing.T) {
	f := start(t)
	scanned := now.Add(-10 * time.Minute)
	req := receipt("FT24ABC123")
	req["scanned_at"] = scanned
	f.check(req)
	f.check(receipt("NF24ABC123"))

	got := f.call("GET", "/_fake/checks", "", nil)
	var body struct {
		Checks []fakegv.CheckRequest `json:"checks"`
	}
	if err := json.Unmarshal(got.body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Checks) != 2 || body.Checks[0].QueryRef != "FT24ABC123" || body.Checks[1].QueryRef != "NF24ABC123" ||
		body.Checks[0].ScannedAt == nil || !body.Checks[0].ScannedAt.Equal(scanned) {
		t.Errorf("checks kept: %s", got.body)
	}
}

func TestRequestsAreChecked(t *testing.T) {
	f := start(t)
	with := func(change map[string]any) map[string]any {
		req := receipt("FT24ABC123")
		for k, v := range change {
			if v == nil {
				delete(req, k)
			} else {
				req[k] = v
			}
		}
		return req
	}
	for _, c := range []struct {
		name string
		req  any
	}{
		{"no branch", with(map[string]any{"branch_id": nil})},
		{"a branch that is not an ID", with(map[string]any{"branch_id": "Bole"})},
		{"no bank", with(map[string]any{"from_bank": nil})},
		{"an unknown bank", with(map[string]any{"from_bank": "nobank"})},
		{"into the same bank", with(map[string]any{"to_bank": "telebirr"})},
		{"into an unknown bank", with(map[string]any{"to_bank": "nobank"})},
		{"no channel", with(map[string]any{"channel": nil})},
		{"no number", with(map[string]any{"query_ref": " "})},
		{"the old field", with(map[string]any{"provider": "telebirr"})},
		{"scanned an hour ago", with(map[string]any{"scanned_at": now.Add(-time.Hour)})},
		{"an unknown field", with(map[string]any{"amount": 860})},
		{"no body", nil},
	} {
		got := f.call("POST", "/partner/v1/check", fakegv.DefaultKey, c.req)
		if got.status != 422 || got.code() != fakegv.ValidationFailed {
			t.Errorf("%s: %d %s", c.name, got.status, got.body)
		}
	}
	if got := f.call("GET", "/_fake/checks", "", nil); !bytes.Contains(got.body, []byte(`"checks":[]`)) {
		t.Errorf("a refused request was kept: %s", got.body)
	}
}

// A slow Goom Verify, for the core's time limit.
func TestDelay(t *testing.T) {
	f := start(t)
	f.switchOn("PUT", "/_fake/delay", map[string]any{"ms": 300})

	start := time.Now()
	f.check(receipt("FT24ABC123"))
	if took := time.Since(start); took < 300*time.Millisecond {
		t.Errorf("answered in %v, want 300ms or more", took)
	}

	// A caller that gives up first gets no answer.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", f.url+"/partner/v1/banks", nil)
	req.Header.Set("Authorization", "Bearer "+fakegv.DefaultKey)
	if _, err := http.DefaultClient.Do(req); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a caller with 50ms: %v, want its deadline", err)
	}
}
