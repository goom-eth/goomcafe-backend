// Package fakegv is a fake of the Goom Verify partner API
// (contract/partner-v1.yaml), so that nobody needs a real bank receipt to
// build or test Goom Cafe.
//
// It answers a check by how the receipt's number starts, as the test
// scenarios say (GOO-130, in the waiter app's docs):
//
//	FT24ABC123      verified, 100.00   any other number of 6 to 32 letters and digits
//	FT24ABC123-860  verified, 860.00   an ending "-N" pays N birr
//	NF…             not_found
//	WA…             wrong_account
//	OB…             wrong_account, landed at the branch's other bank;
//	                verified when asked again as "Bank to bank"
//	OLD…            old_receipt, paid 3 hours ago
//	TRY…            bank_slow
//	BAD…            invalid
//	any, at a bank that is down: bank_down
//
// It never answers "already used": Goom Cafe keeps that list itself, as it
// must with the real partner API.
//
// Switches, for tests, under /_fake/ (no key needed):
//
//	POST /_fake/reset          everything back as it started
//	PUT  /_fake/next           {"results": ["bank_slow", ...]}: the next checks answer these, in order
//	PUT  /_fake/refuse         {"code": "checks_off"}: every partner call is refused so; "" stops it
//	PUT  /_fake/banks/{code}   {"down": true}: the bank is down
//	PUT  /_fake/delay          {"ms": 3000}: every partner answer waits this long
//	GET  /_fake/checks         every check received, oldest first
//	GET  /_fake/accounts       the accounts last sent
//
// The switches are not part of the partner API. Never expose the fake
// outside a test machine.
package fakegv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultKey is the partner key the fake accepts unless told another.
const DefaultKey = "fake-partner-key"

// The results of a check, as in the contract.
const (
	Verified     = "verified"
	NotFound     = "not_found"
	WrongAccount = "wrong_account"
	OldReceipt   = "old_receipt"
	BankSlow     = "bank_slow"
	BankDown     = "bank_down"
	Invalid      = "invalid"
)

// Results lists every result a check can give.
var Results = []string{Verified, NotFound, WrongAccount, OldReceipt, BankSlow, BankDown, Invalid}

// The refusals: a partner request that cannot be checked at all.
const (
	KeyInvalid        = "key_invalid"
	ChecksOff         = "checks_off"
	AddressNotAllowed = "address_not_allowed"
	OverLimit         = "over_limit"
	ValidationFailed  = "validation_failed"
)

// Refusals lists the refusals that /_fake/refuse can switch on.
var Refusals = []string{KeyInvalid, ChecksOff, AddressNotAllowed, OverLimit}

// Bank is one bank or wallet of GET /banks.
type Bank struct {
	Code   string `json:"code"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
}

// The fake's banks. The real list is Goom Verify's.
var banks = []Bank{
	{Code: "cbe", Name: "Commercial Bank of Ethiopia", Kind: "bank"},
	{Code: "telebirr", Name: "telebirr", Kind: "wallet"},
	{Code: "cbe_birr", Name: "CBE Birr", Kind: "wallet"},
	{Code: "abyssinia", Name: "Bank of Abyssinia", Kind: "bank"},
	{Code: "dashen", Name: "Dashen Bank", Kind: "bank"},
	{Code: "awash", Name: "Awash Bank", Kind: "bank"},
	{Code: "mpesa", Name: "M-Pesa", Kind: "wallet"},
}

// CheckRequest is the body of POST /partner/v1/check.
type CheckRequest struct {
	BranchID  string     `json:"branch_id"`
	Provider  string     `json:"provider"`
	Channel   string     `json:"channel"`
	QueryRef  string     `json:"query_ref"`
	OCRRef    string     `json:"ocr_ref,omitempty"`
	FromBank  string     `json:"from_bank,omitempty"`
	ToBank    string     `json:"to_bank,omitempty"`
	ScannedAt *time.Time `json:"scanned_at,omitempty"`
}

// CheckResult is the answer of POST /partner/v1/check.
type CheckResult struct {
	Result       string        `json:"result"`
	AmountCents  *int64        `json:"amount_cents,omitempty"`
	FromBank     string        `json:"from_bank,omitempty"`
	ReceivedInto *ReceivedInto `json:"received_into,omitempty"`
	PaidAt       *time.Time    `json:"paid_at,omitempty"`
	PayerName    string        `json:"payer_name,omitempty"`
	Reference    string        `json:"reference,omitempty"`
	Source       string        `json:"source,omitempty"`
	LandedBank   *string       `json:"landed_bank"`
	Message      *string       `json:"message"`
}

// ReceivedInto is the account a verified payment reached.
type ReceivedInto struct {
	Bank   string `json:"bank"`
	Number string `json:"number"`
}

// Account is one of the cafe's bank accounts. BranchID is nil for the
// whole cafe.
type Account struct {
	BranchID *string `json:"branch_id"`
	Bank     string  `json:"bank"`
	Number   string  `json:"number"`
}

// Options sets up a Fake. The zero value is ready to use.
type Options struct {
	// Key is the partner key it accepts. Empty means DefaultKey.
	Key string
	// Now is its clock. Nil means time.Now.
	Now func() time.Time
}

// Fake is the fake partner API, an http.Handler.
type Fake struct {
	key string
	now func() time.Time
	mux *http.ServeMux

	mu         sync.Mutex
	down       map[string]bool
	next       []string
	refuse     string
	delay      time.Duration
	checks     []CheckRequest
	accounts   []Account
	accountsAt time.Time
}

// New returns a Fake that answers as it started: every bank working, no
// switch on.
func New(o Options) *Fake {
	f := &Fake{key: o.Key, now: o.Now, mux: http.NewServeMux()}
	if f.key == "" {
		f.key = DefaultKey
	}
	if f.now == nil {
		f.now = time.Now
	}
	f.Reset()

	f.mux.HandleFunc("POST /partner/v1/check", f.partner(f.check))
	f.mux.HandleFunc("PUT /partner/v1/accounts", f.partner(f.replaceAccounts))
	f.mux.HandleFunc("GET /partner/v1/banks", f.partner(f.listBanks))

	f.mux.HandleFunc("POST /_fake/reset", f.handleReset)
	f.mux.HandleFunc("PUT /_fake/next", f.setNext)
	f.mux.HandleFunc("PUT /_fake/refuse", f.setRefuse)
	f.mux.HandleFunc("PUT /_fake/banks/{code}", f.setBank)
	f.mux.HandleFunc("PUT /_fake/delay", f.setDelay)
	f.mux.HandleFunc("GET /_fake/checks", f.listChecks)
	f.mux.HandleFunc("GET /_fake/accounts", f.listAccounts)

	f.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return f
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mux.ServeHTTP(w, r)
}

// Reset puts the fake back as it started.
func (f *Fake) Reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = map[string]bool{}
	f.next = nil
	f.refuse = ""
	f.delay = 0
	f.checks = nil
	f.accounts = []Account{}
	f.accountsAt = f.now().UTC()
}

// partner wraps a partner API handler: the delay, a refusal switched on,
// then the key.
func (f *Fake) partner(h func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		delay, refuse := f.delay, f.refuse
		f.mu.Unlock()

		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if refuse != "" {
			refusal(w, refuse)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+f.key {
			refusal(w, KeyInvalid)
			return
		}
		h(w, r)
	}
}

func refusal(w http.ResponseWriter, code string) {
	switch code {
	case KeyInvalid:
		writeError(w, http.StatusUnauthorized, code, "No partner key, or not one Goom Verify knows.", nil)
	case ChecksOff:
		writeError(w, http.StatusForbidden, code, "Checks are switched off for this cafe.", nil)
	case AddressNotAllowed:
		writeError(w, http.StatusForbidden, code, "This key may be used only from its cafe server's address.", nil)
	case OverLimit:
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, code, "This cafe has used its checks for this hour.", nil)
	}
}

// --- The partner API ---------------------------------------------------------

var (
	uuidShape = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// A receipt number: 6 to 32 letters and digits, and an ending "-N"
	// that sets the amount in birr.
	receiptShape = regexp.MustCompile(`^([A-Z0-9]{6,32})(?:-([0-9]{1,7}))?$`)
)

// Field is one wrong field of a validation_failed.
type Field struct {
	Field string `json:"field"`
	Code  string `json:"code"`
}

func (f *Fake) check(w http.ResponseWriter, r *http.Request) {
	var req CheckRequest
	if !decode(w, r, &req) {
		return
	}
	now := f.now().UTC()

	var wrong []Field
	if !uuidShape.MatchString(req.BranchID) {
		wrong = append(wrong, Field{"branch_id", "invalid"})
	}
	if bankNamed(req.Provider) == nil {
		wrong = append(wrong, Field{"provider", "unknown_bank"})
	}
	switch req.Channel {
	case "qr", "photo", "typed":
	default:
		wrong = append(wrong, Field{"channel", "invalid"})
	}
	if strings.TrimSpace(req.QueryRef) == "" || len(req.QueryRef) > 512 {
		wrong = append(wrong, Field{"query_ref", "required"})
	}
	if len(req.OCRRef) > 512 {
		wrong = append(wrong, Field{"ocr_ref", "too_long"})
	}
	if (req.FromBank == "") != (req.ToBank == "") {
		wrong = append(wrong, Field{"to_bank", "both_or_neither"})
	} else if req.FromBank != "" && (bankNamed(req.FromBank) == nil || bankNamed(req.ToBank) == nil) {
		wrong = append(wrong, Field{"from_bank", "unknown_bank"})
	}
	if req.ScannedAt != nil && (now.Sub(*req.ScannedAt) > 30*time.Minute || req.ScannedAt.Sub(now) > time.Minute) {
		wrong = append(wrong, Field{"scanned_at", "out_of_range"})
	}
	if len(wrong) > 0 {
		writeError(w, http.StatusUnprocessableEntity, ValidationFailed, "The request is not as the contract says.", wrong)
		return
	}

	f.mu.Lock()
	f.checks = append(f.checks, req)
	var forced string
	if len(f.next) > 0 {
		forced, f.next = f.next[0], f.next[1:]
	}
	into := req.Provider
	if req.ToBank != "" {
		into = req.ToBank
	}
	downBank := f.down[req.Provider] || f.down[into] || (req.FromBank != "" && f.down[req.FromBank])
	accounts := append([]Account(nil), f.accounts...)
	f.mu.Unlock()

	writeJSON(w, http.StatusOK, decide(req, forced, downBank, accounts, now))
}

// decide is the whole of the fake's logic: what a check answers.
func decide(req CheckRequest, forced string, downBank bool, accounts []Account, now time.Time) CheckResult {
	ref := strings.ToUpper(strings.TrimSpace(req.QueryRef))
	if req.Channel == "photo" && strings.TrimSpace(req.OCRRef) != "" {
		ref = strings.ToUpper(strings.TrimSpace(req.OCRRef))
	}
	into := req.Provider
	if req.ToBank != "" {
		into = req.ToBank
	}
	bankToBank := req.FromBank != ""

	result := forced
	m := receiptShape.FindStringSubmatch(ref)
	if result == "" {
		switch {
		case downBank:
			result = BankDown
		case m == nil, strings.HasPrefix(ref, "BAD"):
			result = Invalid
		case strings.HasPrefix(ref, "NF"):
			result = NotFound
		case strings.HasPrefix(ref, "WA"):
			result = WrongAccount
		case strings.HasPrefix(ref, "OB") && !bankToBank:
			result = WrongAccount
		case strings.HasPrefix(ref, "OLD"):
			result = OldReceipt
		case strings.HasPrefix(ref, "TRY"):
			result = BankSlow
		default:
			result = Verified
		}
	}

	out := CheckResult{Result: result}
	switch result {
	case Verified:
		amount := int64(10000)
		reference := ref
		if m != nil {
			reference = m[1]
			if m[2] != "" {
				birr, _ := strconv.ParseInt(m[2], 10, 64)
				amount = birr * 100
			}
		}
		paid := now.Add(-2 * time.Minute)
		if req.ScannedAt != nil {
			paid = req.ScannedAt.UTC().Add(-2 * time.Minute)
		}
		from := req.Provider
		if bankToBank {
			from = req.FromBank
		}
		source := "bank"
		if into == "abyssinia" && req.Channel == "qr" {
			source = "abyssinia_qr"
		}
		out.AmountCents = &amount
		out.FromBank = from
		out.ReceivedInto = receivedInto(accounts, req.BranchID, into)
		out.PaidAt = &paid
		out.PayerName = "Abebe Kebede"
		out.Reference = reference
		out.Source = source
	case WrongAccount:
		if strings.HasPrefix(ref, "OB") {
			landed := otherBank(accounts, req.BranchID, into)
			out.LandedBank = &landed
		}
	case OldReceipt:
		paid := now.Add(-3 * time.Hour)
		out.PaidAt = &paid
	case Invalid:
		msg := fmt.Sprintf("That is not a %s receipt number.", bankNamed(req.Provider).Name)
		out.Message = &msg
	}
	return out
}

// receivedInto is the branch's account at the bank, else the cafe's, else
// a made-up one: the fake does not refuse a cafe that sent no accounts.
func receivedInto(accounts []Account, branch, bank string) *ReceivedInto {
	var cafe *Account
	for i, a := range accounts {
		if a.Bank != bank {
			continue
		}
		if a.BranchID != nil && strings.EqualFold(*a.BranchID, branch) {
			return &ReceivedInto{Bank: a.Bank, Number: a.Number}
		}
		if a.BranchID == nil && cafe == nil {
			cafe = &accounts[i]
		}
	}
	if cafe != nil {
		return &ReceivedInto{Bank: cafe.Bank, Number: cafe.Number}
	}
	return &ReceivedInto{Bank: bank, Number: "1000000000000"}
}

// otherBank is a bank, not this one, where the branch or the cafe has an
// account: where an "OB" payment landed.
func otherBank(accounts []Account, branch, bank string) string {
	for _, a := range accounts {
		if a.Bank != bank && (a.BranchID == nil || strings.EqualFold(*a.BranchID, branch)) {
			return a.Bank
		}
	}
	if bank == "cbe" {
		return "telebirr"
	}
	return "cbe"
}

func (f *Fake) replaceAccounts(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Accounts []Account `json:"accounts"`
	}
	if !decode(w, r, &req) {
		return
	}
	var wrong []Field
	if req.Accounts == nil {
		wrong = append(wrong, Field{"accounts", "required"})
	}
	if len(req.Accounts) > 500 {
		wrong = append(wrong, Field{"accounts", "too_many"})
	}
	for i, a := range req.Accounts {
		at := fmt.Sprintf("accounts[%d].", i)
		if a.BranchID != nil && !uuidShape.MatchString(*a.BranchID) {
			wrong = append(wrong, Field{at + "branch_id", "invalid"})
		}
		if bankNamed(a.Bank) == nil {
			wrong = append(wrong, Field{at + "bank", "unknown_bank"})
		}
		if strings.TrimSpace(a.Number) == "" || len(a.Number) > 64 {
			wrong = append(wrong, Field{at + "number", "required"})
		}
	}
	if len(wrong) > 0 {
		writeError(w, http.StatusUnprocessableEntity, ValidationFailed, "The request is not as the contract says.", wrong)
		return
	}

	f.mu.Lock()
	f.accounts = append([]Account{}, req.Accounts...)
	f.accountsAt = f.now().UTC()
	body := map[string]any{"accounts": f.accounts, "updated_at": f.accountsAt}
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, body)
}

func (f *Fake) listBanks(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	list := make([]Bank, len(banks))
	for i, b := range banks {
		b.Status = "working"
		if f.down[b.Code] {
			b.Status = "down"
		}
		list[i] = b
	}
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"banks": list, "checked_at": f.now().UTC()})
}

func bankNamed(code string) *Bank {
	for i := range banks {
		if banks[i].Code == code {
			return &banks[i]
		}
	}
	return nil
}

// --- The switches ------------------------------------------------------------

func (f *Fake) handleReset(w http.ResponseWriter, _ *http.Request) {
	f.Reset()
	w.WriteHeader(http.StatusNoContent)
}

func (f *Fake) setNext(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Results []string `json:"results"`
	}
	if !decode(w, r, &req) {
		return
	}
	for _, result := range req.Results {
		if !slices.Contains(Results, result) {
			writeError(w, http.StatusUnprocessableEntity, ValidationFailed, "Not a result: "+result, []Field{{"results", "invalid"}})
			return
		}
	}
	f.mu.Lock()
	f.next = append(f.next, req.Results...)
	f.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (f *Fake) setRefuse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Code != "" && !slices.Contains(Refusals, req.Code) {
		writeError(w, http.StatusUnprocessableEntity, ValidationFailed, "Not a refusal: "+req.Code, []Field{{"code", "invalid"}})
		return
	}
	f.mu.Lock()
	f.refuse = req.Code
	f.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (f *Fake) setBank(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")
	if bankNamed(code) == nil {
		writeError(w, http.StatusNotFound, "not_found", "No such bank: "+code, nil)
		return
	}
	var req struct {
		Down bool `json:"down"`
	}
	if !decode(w, r, &req) {
		return
	}
	f.mu.Lock()
	f.down[code] = req.Down
	f.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (f *Fake) setDelay(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MS int `json:"ms"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.MS < 0 || req.MS > 120_000 {
		writeError(w, http.StatusUnprocessableEntity, ValidationFailed, "ms is from 0 to 120000.", []Field{{"ms", "out_of_range"}})
		return
	}
	f.mu.Lock()
	f.delay = time.Duration(req.MS) * time.Millisecond
	f.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (f *Fake) listChecks(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	list := append([]CheckRequest{}, f.checks...)
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"checks": list})
}

func (f *Fake) listAccounts(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	body := map[string]any{"accounts": f.accounts, "updated_at": f.accountsAt}
	f.mu.Unlock()
	writeJSON(w, http.StatusOK, body)
}

// --- JSON ----------------------------------------------------------------------

// decode reads a JSON body with no unknown fields. On failure it has
// answered, and returns false.
func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	err := dec.Decode(dst)
	switch {
	case errors.Is(err, io.EOF):
		writeError(w, http.StatusUnprocessableEntity, ValidationFailed, "The body is empty.", nil)
	case err != nil:
		writeError(w, http.StatusUnprocessableEntity, ValidationFailed, "The body is not the JSON the contract says: "+err.Error(), nil)
	case dec.More():
		writeError(w, http.StatusUnprocessableEntity, ValidationFailed, "The body holds more than one JSON value.", nil)
	default:
		return true
	}
	return false
}

func writeError(w http.ResponseWriter, status int, code, message string, fields []Field) {
	body := map[string]any{"code": code, "message": message}
	if fields != nil {
		body["fields"] = fields
	}
	writeJSON(w, status, map[string]any{"error": body})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
