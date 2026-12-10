// Package goomverify is the client of Goom Verify's partner API
// (contract/partner-v1.yaml): checking one receipt for one branch, sending
// the cafe's bank accounts, and the banks that answer.
//
// Every call carries the cafe's partner key, read at each call (package
// keys), and a time limit. Goom Verify's answers come back as they are:
//
//   - A check answers; it does not fail. Every result, not_found included,
//     is a CheckResult with a nil error.
//   - Goom Verify refusing the call (a key it does not know, checks
//     switched off, another address, the hourly limit, a request it does
//     not take) is a *Refused, with its code.
//   - Anything else (no answer within the time limit, the network, a
//     server error, an answer that is not the contract's) wraps
//     ErrUnreachable.
//
// No error holds the key, the receipt or the payer's name: callers log
// errors as they are.
package goomverify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/logx"
)

// The time limits. A check waits for the bank behind Goom Verify, which
// answers bank_slow itself when the bank is slow; the other calls are
// Goom Verify's own.
const (
	checkLimit = 20 * time.Second
	callLimit  = 10 * time.Second
	// maxAnswer is the largest answer read. The bank list is the longest.
	maxAnswer = 256 << 10
)

// Result is what a check found.
type Result string

// The results, as the partner contract lists them.
const (
	Verified     Result = "verified"
	NotFound     Result = "not_found"
	WrongAccount Result = "wrong_account"
	OldReceipt   Result = "old_receipt"
	BankSlow     Result = "bank_slow"
	BankDown     Result = "bank_down"
	BankOff      Result = "bank_off"
	Invalid      Result = "invalid"
)

func (r Result) known() bool {
	switch r {
	case Verified, NotFound, WrongAccount, OldReceipt, BankSlow, BankDown, BankOff, Invalid:
		return true
	}
	return false
}

// The codes of a refusal, as the partner contract lists them.
const (
	KeyInvalid        = "key_invalid"
	ChecksOff         = "checks_off"
	AddressNotAllowed = "address_not_allowed"
	OverLimit         = "over_limit"
	ValidationFailed  = "validation_failed"
)

// ErrUnreachable is a call Goom Verify did not answer as its contract says.
var ErrUnreachable = errors.New("goomverify: no answer")

// Refused is Goom Verify refusing a call.
type Refused struct {
	// Status is the HTTP status: 401, 403, 422 or 429.
	Status int
	// Code is one of KeyInvalid, ChecksOff, AddressNotAllowed, OverLimit
	// and ValidationFailed.
	Code string
	// RetryAfter is, for OverLimit, when the cafe may call again.
	RetryAfter time.Duration
}

func (e *Refused) Error() string {
	return fmt.Sprintf("goomverify: refused (%d %s)", e.Status, e.Code)
}

// Client calls Goom Verify's partner API.
type Client struct {
	base       string
	key        func(context.Context) (logx.Secret, error)
	http       *http.Client
	checkLimit time.Duration
	callLimit  time.Duration
}

// New returns the client of Goom Verify at base ("https://api.goomverify.et",
// or the fake's address). key gives the cafe's partner key at each call.
func New(base string, key func(context.Context) (logx.Secret, error)) *Client {
	return &Client{
		base: strings.TrimSuffix(base, "/") + "/partner/v1",
		key:  key,
		// The time limits are per call, from its context.
		http:       &http.Client{},
		checkLimit: checkLimit,
		callLimit:  callLimit,
	}
}

// CheckRequest is one receipt to check, for one branch.
type CheckRequest struct {
	BranchID uuid.UUID `json:"branch_id"`
	// FromBank is the receipt's bank, where the payer paid from: a Bank's
	// Code. Goom Verify asks it.
	FromBank string `json:"from_bank"`
	// ToBank is "Bank to bank": the bank of the cafe's account the money
	// went into, when the waiter says so. Without it, Goom Verify looks
	// through the cafe's accounts.
	ToBank string `json:"to_bank,omitempty"`
	// Channel is qr, photo or typed.
	Channel  string `json:"channel"`
	QueryRef string `json:"query_ref"`
	// ScannedAt is the time of the receipt's first try, when this is not
	// it. The 2-hour rule counts from it.
	ScannedAt *time.Time `json:"scanned_at,omitempty"`
}

// CheckResult is what Goom Verify found. The fields after Result are set
// for the results the partner contract names.
type CheckResult struct {
	Result Result `json:"result"`
	// Verified: what was paid, the payer's bank, the cafe's account it
	// reached, the payer's name and the bank's reference, and the same
	// payment's number at another bank when it has two.
	AmountCents  int64    `json:"amount_cents"`
	FromBank     string   `json:"from_bank"`
	ReceivedInto *Account `json:"received_into"`
	PayerName    string   `json:"payer_name"`
	Reference    string   `json:"reference"`
	Twin         *Twin    `json:"twin"`
	Source       string   `json:"source"`
	// PaidAt is set for Verified and OldReceipt.
	PaidAt *time.Time `json:"paid_at"`
	// LandedBank is, for WrongAccount, the bank of the branch's or the
	// cafe's account the money reached instead; nil when it went to
	// someone else.
	LandedBank *string `json:"landed_bank"`
	// Reason and Message are, for Invalid, why (an InvalidReason) and what
	// is wrong, in plain words.
	Reason  *string `json:"reason"`
	Message *string `json:"message"`
}

// Twin is the same payment's number at another bank: a CBE Birr payment
// into CBE also has CBE's.
type Twin struct {
	Bank      string `json:"bank"`
	Reference string `json:"reference"`
}

// The reasons of an Invalid check, as the partner contract lists them.
const (
	WrongShape        = "wrong_shape"
	Unreadable        = "unreadable"
	OtherBanksReceipt = "other_banks_receipt"
	PhoneNeeded       = "phone_needed"
	QRNeeded          = "qr_needed"
	PairNotSupported  = "pair_not_supported"
	TimeUnknown       = "time_unknown"
	NoAccount         = "no_account"
)

// Account is one of the cafe's bank accounts.
type Account struct {
	// BranchID is the branch's, or nil (null) for an account of the whole
	// cafe.
	BranchID *uuid.UUID `json:"branch_id"`
	Bank     string     `json:"bank"`
	Number   string     `json:"number"`
}

// Bank is a bank or a wallet Goom Verify checks.
type Bank struct {
	Code string `json:"code"`
	Name string `json:"name"`
	// Kind is bank or wallet.
	Kind string `json:"kind"`
	// Status is working, down (not answering Goom Verify now) or off (its
	// receipts are no longer checked).
	Status string `json:"status"`
}

// Banks is every bank Goom Verify checks, as it last heard them.
type Banks struct {
	Banks     []Bank    `json:"banks"`
	CheckedAt time.Time `json:"checked_at"`
}

// Check asks Goom Verify about one receipt.
func (c *Client) Check(ctx context.Context, req CheckRequest) (CheckResult, error) {
	var out CheckResult
	if err := c.call(ctx, c.checkLimit, http.MethodPost, "/check", req, &out); err != nil {
		return CheckResult{}, err
	}
	if !out.Result.known() {
		return CheckResult{}, fmt.Errorf("%w: a check answered an unknown result", ErrUnreachable)
	}
	if out.Result == Verified && (out.AmountCents <= 0 || out.Reference == "" || out.PaidAt == nil || out.ReceivedInto == nil ||
		(out.Twin != nil && (out.Twin.Bank == "" || out.Twin.Reference == ""))) {
		return CheckResult{}, fmt.Errorf("%w: a verified check without its amount, reference, time or account", ErrUnreachable)
	}
	return out, nil
}

// ReplaceAccounts sends the cafe's whole list of accounts, which replaces
// the one Goom Verify holds. It returns when Goom Verify took it.
func (c *Client) ReplaceAccounts(ctx context.Context, accounts []Account) (time.Time, error) {
	if accounts == nil {
		accounts = []Account{}
	}
	var out struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := c.call(ctx, c.callLimit, http.MethodPut, "/accounts", map[string][]Account{"accounts": accounts}, &out); err != nil {
		return time.Time{}, err
	}
	return out.UpdatedAt, nil
}

// Banks asks which banks Goom Verify checks, and which are down.
func (c *Client) Banks(ctx context.Context) (Banks, error) {
	var out Banks
	if err := c.call(ctx, c.callLimit, http.MethodGet, "/banks", nil, &out); err != nil {
		return Banks{}, err
	}
	if out.Banks == nil {
		return Banks{}, fmt.Errorf("%w: the banks answered no list", ErrUnreachable)
	}
	return out, nil
}

// call sends one request with the key and the time limit, and reads a 200
// answer into out.
func (c *Client) call(ctx context.Context, limit time.Duration, method, path string, in, out any) error {
	key, err := c.key(ctx)
	if err != nil {
		return fmt.Errorf(`goomverify: the partner key ("goomcafe keys set goomverify"): %w`, err)
	}
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return fmt.Errorf("goomverify: the address: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+key.Reveal())
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The error names the address and the cause, never the key.
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return fmt.Errorf("%w: reading the answer: %w", ErrUnreachable, err)
	}
	if len(raw) > maxAnswer {
		return fmt.Errorf("%w: an answer longer than %d bytes", ErrUnreachable, maxAnswer)
	}

	switch resp.StatusCode {
	case http.StatusOK:
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%w: an answer that is not the contract's", ErrUnreachable)
		}
		return nil
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		var e struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &e) != nil || e.Error.Code == "" {
			return fmt.Errorf("%w: a refusal with no code (%d)", ErrUnreachable, resp.StatusCode)
		}
		r := &Refused{Status: resp.StatusCode, Code: e.Error.Code}
		if r.Code == OverLimit {
			r.RetryAfter = retryAfter(resp.Header.Get("Retry-After"))
		}
		return r
	}
	return fmt.Errorf("%w: status %d", ErrUnreachable, resp.StatusCode)
}

// retryAfter reads Retry-After in seconds. Without one, a minute.
func retryAfter(v string) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	return time.Minute
}
