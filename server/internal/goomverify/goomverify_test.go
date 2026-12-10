package goomverify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/logx"
)

const (
	partnerKey = "S3CRETKEY-the-partner-key"
	receipt    = "S3CRETREF-FT24ABC123"
	payer      = "S3CRETNAME Abebe Kebede"
)

// partner is a stand-in for Goom Verify that answers what the test sets,
// and keeps what it got.
type partner struct {
	t      *testing.T
	srv    *httptest.Server
	status int
	header http.Header
	body   string
	wait   time.Duration
	// mu is held while a request is written into got: a request that timed
	// out may still be writing when the next one comes.
	mu  sync.Mutex
	got struct {
		method, path, auth, contentType string
		body                            map[string]any
	}
}

func newPartner(t *testing.T) *partner {
	p := &partner{t: t, status: http.StatusOK, header: http.Header{}}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.got.method, p.got.path = r.Method, r.URL.Path
		p.got.auth, p.got.contentType = r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		p.got.body = nil
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &p.got.body)
		}
		p.mu.Unlock()
		if p.wait > 0 {
			select {
			case <-time.After(p.wait):
			case <-r.Context().Done():
				return
			}
		}
		maps.Copy(w.Header(), p.header)
		w.WriteHeader(p.status)
		_, _ = io.WriteString(w, p.body)
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *partner) client() *Client {
	return New(p.srv.URL+"/", func(context.Context) (logx.Secret, error) { return partnerKey, nil })
}

// secretFree fails the test when an error holds the key, the receipt or
// the payer's name.
func secretFree(t *testing.T, err error) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), "S3CRET") {
		t.Errorf("the error holds a secret: %v", err)
	}
}

func TestACheckIsSentAsTheContractSays(t *testing.T) {
	p := newPartner(t)
	p.body = `{"result":"verified","amount_cents":86000,"from_bank":"telebirr",
		"received_into":{"bank":"telebirr","number":"0911234567"},"paid_at":"2026-12-10T09:13:42Z",
		"payer_name":"` + payer + `","reference":"CK11ABC123","twin":null,"source":"bank","landed_bank":null,
		"reason":null,"message":null}`
	branch := uuid.New()
	first := time.Date(2026, 12, 10, 9, 15, 0, 0, time.UTC)

	got, err := p.client().Check(context.Background(), CheckRequest{
		BranchID: branch, FromBank: "telebirr", Channel: "qr", QueryRef: receipt, ScannedAt: &first,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.got.method != "POST" || p.got.path != "/partner/v1/check" || p.got.auth != "Bearer "+partnerKey ||
		p.got.contentType != "application/json" {
		t.Errorf("sent %s %s, %q, %q", p.got.method, p.got.path, p.got.auth, p.got.contentType)
	}
	want := map[string]any{
		"branch_id": branch.String(), "from_bank": "telebirr", "channel": "qr", "query_ref": receipt,
		"scanned_at": "2026-12-10T09:15:00Z",
	}
	if len(p.got.body) != len(want) {
		t.Errorf("sent %v, want only %v", p.got.body, want)
	}
	for k, v := range want {
		if p.got.body[k] != v {
			t.Errorf("sent %s = %v, want %v", k, p.got.body[k], v)
		}
	}
	paid := time.Date(2026, 12, 10, 9, 13, 42, 0, time.UTC)
	if got.Result != Verified || got.AmountCents != 86000 || got.Reference != "CK11ABC123" || got.PayerName != payer ||
		got.ReceivedInto == nil || *got.ReceivedInto != (Account{Bank: "telebirr", Number: "0911234567"}) ||
		got.PaidAt == nil || !got.PaidAt.Equal(paid) || got.FromBank != "telebirr" {
		t.Errorf("got %+v", got)
	}

	// "Bank to bank" sends the bank it went into; the first try's time is
	// left out on the first try.
	p.body = `{"result":"not_found"}`
	if _, err := p.client().Check(context.Background(), CheckRequest{
		BranchID: branch, FromBank: "telebirr", ToBank: "cbe", Channel: "photo", QueryRef: receipt,
	}); err != nil {
		t.Fatal(err)
	}
	if p.got.body["from_bank"] != "telebirr" || p.got.body["to_bank"] != "cbe" {
		t.Errorf("sent %v", p.got.body)
	}
	if _, ok := p.got.body["scanned_at"]; ok {
		t.Errorf("a first try sent scanned_at: %v", p.got.body)
	}
}

// A check answers; it does not fail: every result is an answer.
func TestEveryResultIsAnAnswer(t *testing.T) {
	p := newPartner(t)
	for body, check := range map[string]func(CheckResult) bool{
		`{"result":"not_found"}`: func(r CheckResult) bool { return r.Result == NotFound },
		`{"result":"wrong_account","landed_bank":"cbe"}`: func(r CheckResult) bool {
			return r.Result == WrongAccount && r.LandedBank != nil && *r.LandedBank == "cbe"
		},
		`{"result":"wrong_account","landed_bank":null}`: func(r CheckResult) bool { return r.Result == WrongAccount && r.LandedBank == nil },
		`{"result":"old_receipt","paid_at":"2026-12-10T06:00:00Z"}`: func(r CheckResult) bool {
			return r.Result == OldReceipt && r.PaidAt != nil && r.PaidAt.Hour() == 6
		},
		`{"result":"bank_slow"}`: func(r CheckResult) bool { return r.Result == BankSlow },
		`{"result":"bank_down"}`: func(r CheckResult) bool { return r.Result == BankDown },
		`{"result":"bank_off"}`:  func(r CheckResult) bool { return r.Result == BankOff },
		`{"result":"invalid","reason":"phone_needed","message":"Scan the QR, or type the payer's phone."}`: func(r CheckResult) bool {
			return r.Result == Invalid && r.Reason != nil && *r.Reason == PhoneNeeded && r.Message != nil
		},
	} {
		p.body = body
		got, err := p.client().Check(context.Background(), CheckRequest{FromBank: "telebirr", Channel: "typed", QueryRef: receipt})
		if err != nil || !check(got) {
			t.Errorf("%s: got %+v, %v", body, got, err)
		}
	}
}

func TestRefusals(t *testing.T) {
	p := newPartner(t)
	for _, c := range []struct {
		status int
		code   string
		retry  string
		want   time.Duration
	}{
		{401, KeyInvalid, "", 0},
		{403, ChecksOff, "", 0},
		{403, AddressNotAllowed, "", 0},
		{422, ValidationFailed, "", 0},
		{429, OverLimit, "120", 2 * time.Minute},
		{429, OverLimit, "", time.Minute},
	} {
		p.status, p.body = c.status, `{"error":{"code":"`+c.code+`","message":"No."}}`
		p.header = http.Header{}
		if c.retry != "" {
			p.header.Set("Retry-After", c.retry)
		}
		_, err := p.client().Check(context.Background(), CheckRequest{QueryRef: receipt})
		var r *Refused
		if !errors.As(err, &r) || r.Status != c.status || r.Code != c.code || r.RetryAfter != c.want {
			t.Errorf("%d %s: err = %v", c.status, c.code, err)
		}
		secretFree(t, err)
		// The other calls are refused the same way.
		if _, err := p.client().Banks(context.Background()); !errors.As(err, &r) || r.Code != c.code {
			t.Errorf("banks, %d %s: err = %v", c.status, c.code, err)
		}
	}
}

// Whatever is not an answer of the contract is "no answer".
func TestWhatIsNoAnswer(t *testing.T) {
	p := newPartner(t)
	for name, set := range map[string]func(){
		"a server error":    func() { p.status, p.body = 502, "Bad Gateway" },
		"not JSON":          func() { p.status, p.body = 200, "<html>" },
		"an unknown result": func() { p.status, p.body = 200, `{"result":"maybe"}` },
		"verified, no amount": func() {
			p.status, p.body = 200, `{"result":"verified","reference":"X","paid_at":"2026-12-10T09:00:00Z"}`
		},
		"a refusal, no code": func() { p.status, p.body = 403, `{}` },
		"too long":           func() { p.status, p.body = 200, `{"result":"not_found","x":"`+strings.Repeat("x", maxAnswer)+`"}` },
	} {
		set()
		_, err := p.client().Check(context.Background(), CheckRequest{QueryRef: receipt})
		if !errors.Is(err, ErrUnreachable) {
			t.Errorf("%s: err = %v, want ErrUnreachable", name, err)
		}
		secretFree(t, err)
	}

	// Nobody listens.
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	c := New(gone.URL, func(context.Context) (logx.Secret, error) { return partnerKey, nil })
	if _, err := c.Check(context.Background(), CheckRequest{QueryRef: receipt}); !errors.Is(err, ErrUnreachable) {
		t.Errorf("nobody listens: err = %v", err)
	} else {
		secretFree(t, err)
	}
}

func TestTheTimeLimit(t *testing.T) {
	p := newPartner(t)
	p.body, p.wait = `{"result":"not_found"}`, 2*time.Second
	c := p.client()
	c.checkLimit, c.callLimit = 100*time.Millisecond, 100*time.Millisecond
	start := time.Now()
	if _, err := c.Check(context.Background(), CheckRequest{QueryRef: receipt}); !errors.Is(err, ErrUnreachable) {
		t.Errorf("a slow check: err = %v", err)
	}
	if _, err := c.Banks(context.Background()); !errors.Is(err, ErrUnreachable) {
		t.Errorf("slow banks: err = %v", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("the calls took %v: the time limit did not stop them", took)
	}
}

func TestNoKeyNoCall(t *testing.T) {
	p := newPartner(t)
	c := New(p.srv.URL, func(context.Context) (logx.Secret, error) { return "", errors.New("the key is not stored") })
	_, err := c.Check(context.Background(), CheckRequest{QueryRef: receipt})
	if err == nil || !strings.Contains(err.Error(), "goomcafe keys set goomverify") || p.got.path != "" {
		t.Errorf("err = %v, and the partner got %q", err, p.got.path)
	}
}

func TestAccountsAndBanks(t *testing.T) {
	p := newPartner(t)
	branch := uuid.New()
	p.body = `{"accounts":[],"updated_at":"2026-12-10T09:00:00Z"}`
	at, err := p.client().ReplaceAccounts(context.Background(), []Account{
		{Bank: "cbe", Number: "1000123456789"},
		{BranchID: &branch, Bank: "telebirr", Number: "0911234567"},
	})
	if err != nil || !at.Equal(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("accounts: %v, %v", at, err)
	}
	list, _ := p.got.body["accounts"].([]any)
	if p.got.method != "PUT" || p.got.path != "/partner/v1/accounts" || len(list) != 2 {
		t.Fatalf("sent %s %s %v", p.got.method, p.got.path, p.got.body)
	}
	// A cafe-wide account is sent with branch_id null, as the contract
	// requires it.
	cafe, _ := list[0].(map[string]any)
	if v, ok := cafe["branch_id"]; !ok || v != nil || list[1].(map[string]any)["branch_id"] != branch.String() {
		t.Errorf("sent %v", list)
	}
	// No accounts is an empty list, not null.
	if _, err := p.client().ReplaceAccounts(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if l, ok := p.got.body["accounts"].([]any); !ok || len(l) != 0 {
		t.Errorf("no accounts sent as %v", p.got.body)
	}

	p.body = `{"banks":[{"code":"cbe","name":"CBE","kind":"bank","status":"working"},
		{"code":"dashen","name":"Dashen Bank","kind":"bank","status":"down"}],"checked_at":"2026-12-10T09:15:00Z"}`
	banks, err := p.client().Banks(context.Background())
	if err != nil || p.got.method != "GET" || p.got.path != "/partner/v1/banks" || len(banks.Banks) != 2 ||
		banks.Banks[1] != (Bank{Code: "dashen", Name: "Dashen Bank", Kind: "bank", Status: "down"}) || banks.CheckedAt.IsZero() {
		t.Errorf("banks: %+v, %v", banks, err)
	}
}
