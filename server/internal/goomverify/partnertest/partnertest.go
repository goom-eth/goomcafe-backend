// Package partnertest is a stand-in for Goom Verify in the server's own
// tests: a partner API on a local address, whose answers the test sets, and
// which keeps what it was sent. It speaks the partner contract
// (contract/partner-v1.yaml) and nothing more.
//
// It is for tests only. The fake Goom Verify (fake-goomverify/) is the
// stand-in for people and for the integration tests; this one lets a test
// choose each answer without knowing the fake's receipt numbers.
package partnertest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/platform/logx"
)

// Key is the partner key the stand-in accepts.
const Key = "partner-key-of-the-tests"

// Banks are the banks the stand-in starts with, all working, with Goom
// Verify's names.
var Banks = []goomverify.Bank{
	{Code: "cbe", Name: "CBE", Kind: "bank", Status: "working"},
	{Code: "telebirr", Name: "Telebirr", Kind: "wallet", Status: "working"},
	{Code: "cbe_birr", Name: "CBE Birr", Kind: "wallet", Status: "working"},
	{Code: "dashen", Name: "Dashen Bank", Kind: "bank", Status: "working"},
}

// Partner is the stand-in.
type Partner struct {
	// URL is its address, as GOOMCAFE_GOOMVERIFY_URL takes it.
	URL string

	mu       sync.Mutex
	banks    []goomverify.Bank
	answers  []goomverify.CheckResult
	refuse   string
	down     bool
	accounts [][]goomverify.Account
	checks   []goomverify.CheckRequest
}

// New starts a stand-in for the test, stopped when the test ends.
func New(t testing.TB) *Partner {
	p := &Partner{banks: append([]goomverify.Bank(nil), Banks...)}
	srv := httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(srv.Close)
	p.URL = srv.URL
	return p
}

// Client is a client of the stand-in, with its key.
func (p *Partner) Client() *goomverify.Client {
	return goomverify.New(p.URL, func(context.Context) (logx.Secret, error) { return Key, nil })
}

// Answer sets what the next checks answer, in order. With none set, a check
// answers not_found.
func (p *Partner) Answer(results ...goomverify.CheckResult) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answers = append(p.answers, results...)
}

// Verified is a verified answer: amount cents from the bank, into the
// cafe's account there, paid two minutes ago.
func Verified(amount int64, bank, reference string) goomverify.CheckResult {
	paid := time.Now().Add(-2 * time.Minute).UTC().Truncate(time.Second)
	return goomverify.CheckResult{
		Result: goomverify.Verified, AmountCents: amount, FromBank: bank,
		ReceivedInto: &goomverify.Account{Bank: bank, Number: "0911234567"},
		PaidAt:       &paid, PayerName: "Abebe Kebede", Reference: reference, Source: "bank",
	}
}

// SetStatus sets a bank working, down or off.
func (p *Partner) SetStatus(code, status string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range p.banks {
		if p.banks[i].Code == code {
			p.banks[i].Status = status
		}
	}
}

// Refuse makes every call answer this refusal ("checks_off", "over_limit",
// …), or "" to stop.
func (p *Partner) Refuse(code string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuse = code
}

// Unreachable makes every call fail with a server error, or stops it.
func (p *Partner) Unreachable(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
}

// Accounts returns every list of accounts received, oldest first.
func (p *Partner) Accounts() [][]goomverify.Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]goomverify.Account(nil), p.accounts...)
}

// Checks returns every check received, oldest first.
func (p *Partner) Checks() []goomverify.CheckRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]goomverify.CheckRequest(nil), p.checks...)
}

func (p *Partner) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+Key {
		refuse(w, goomverify.KeyInvalid)
		return
	}
	if p.refuse != "" {
		refuse(w, p.refuse)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "POST /partner/v1/check":
		var req goomverify.CheckRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			refuse(w, goomverify.ValidationFailed)
			return
		}
		p.checks = append(p.checks, req)
		answer := goomverify.CheckResult{Result: goomverify.NotFound}
		if len(p.answers) > 0 {
			answer, p.answers = p.answers[0], p.answers[1:]
		}
		reply(w, answer)
	case "PUT /partner/v1/accounts":
		var req struct {
			Accounts []goomverify.Account `json:"accounts"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Accounts == nil {
			refuse(w, goomverify.ValidationFailed)
			return
		}
		p.accounts = append(p.accounts, req.Accounts)
		reply(w, map[string]any{"accounts": req.Accounts, "updated_at": time.Now().UTC()})
	case "GET /partner/v1/banks":
		reply(w, goomverify.Banks{Banks: p.banks, CheckedAt: time.Now().UTC()})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func refuse(w http.ResponseWriter, code string) {
	status := map[string]int{
		goomverify.KeyInvalid: 401, goomverify.ChecksOff: 403, goomverify.AddressNotAllowed: 403,
		goomverify.ValidationFailed: 422, goomverify.OverLimit: 429,
	}[code]
	if code == goomverify.OverLimit {
		w.Header().Set("Retry-After", strconv.Itoa(60))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": "Refused by the stand-in."}})
}
