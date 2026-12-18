package auth

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/clock"
)

var testKey = []byte("a test key that is long enough..")

func testTokens() (*tokens, *clock.Fake) {
	clk := clock.NewFake(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC))
	return newTokens(testKey, 12*time.Hour, 30*24*time.Hour, clk), clk
}

func TestTokenRoundTrip(t *testing.T) {
	tok, clk := testTokens()
	for _, d := range []tokenData{
		{StaffID: uuid.New(), Role: actor.RoleOwner, Version: 1},
		{StaffID: uuid.New(), Role: actor.RoleManager, BranchID: uuid.New(), Version: 3},
		{StaffID: uuid.New(), Role: actor.RoleWaiter, BranchID: uuid.New(), Version: 1, Device: uuid.New()},
	} {
		raw, expires, err := tok.issue(d)
		if err != nil {
			t.Fatal(err)
		}
		// A waiter app's login lasts longer than the staff pages' one.
		want := clk.Now().Add(12 * time.Hour)
		if d.Role == actor.RoleWaiter {
			want = clk.Now().Add(30 * 24 * time.Hour)
		}
		if !expires.Equal(want) {
			t.Errorf("%s: expires %v, want %v", d.Role, expires, want)
		}
		got, err := tok.parse(raw)
		if err != nil || got != d {
			t.Errorf("parse = %+v, %v; want %+v", got, err, d)
		}
	}
}

// A waiter's token works for its whole time, then stops.
func TestWaiterTokenLastsItsOwnTime(t *testing.T) {
	tok, clk := testTokens()
	raw, _, _ := tok.issue(tokenData{StaffID: uuid.New(), Role: actor.RoleWaiter, BranchID: uuid.New(), Version: 1, Device: uuid.New()})
	clk.Advance(30*24*time.Hour - time.Second)
	if _, err := tok.parse(raw); err != nil {
		t.Errorf("one second before 30 days: %v", err)
	}
	clk.Advance(2 * time.Second)
	if _, err := tok.parse(raw); err == nil {
		t.Error("a waiter's token worked past 30 days")
	}
}

func TestTokenExpires(t *testing.T) {
	tok, clk := testTokens()
	raw, _, _ := tok.issue(tokenData{StaffID: uuid.New(), Role: actor.RoleOwner, Version: 1})

	clk.Advance(12*time.Hour - time.Second)
	if _, err := tok.parse(raw); err != nil {
		t.Errorf("one second before the end: %v", err)
	}
	clk.Advance(2 * time.Second)
	if _, err := tok.parse(raw); err == nil {
		t.Error("an expired token was accepted")
	}
	// A token from the future is not ours either.
	clk.Advance(-48 * time.Hour)
	if _, err := tok.parse(raw); err == nil {
		t.Error("a token made in the future was accepted")
	}
}

// sign makes a token the way an attacker with the key, or without it, would.
func sign(t *testing.T, method jwt.SigningMethod, key any, c claims) string {
	t.Helper()
	raw, err := jwt.NewWithClaims(method, c).SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func goodClaims(clk clock.Clock) claims {
	now := clk.Now()
	return claims{
		Role: "manager", Branch: uuid.NewString(), Ver: 1,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer: issuer, Subject: uuid.NewString(),
			IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
		},
	}
}

func TestForgedTokensAreRefused(t *testing.T) {
	tok, clk := testTokens()

	good := sign(t, jwt.SigningMethodHS256, testKey, goodClaims(clk))
	if _, err := tok.parse(good); err != nil {
		t.Fatalf("the reference token should be accepted: %v", err)
	}

	edit := func(f func(*claims)) claims { c := goodClaims(clk); f(&c); return c }
	cases := map[string]string{
		"empty":                   "",
		"not a token":             "hello",
		"too long":                good + strings.Repeat("A", maxTokenLen),
		"signed with another key": sign(t, jwt.SigningMethodHS256, []byte("another key that is long enough.."), goodClaims(clk)),
		"signed in another way":   sign(t, jwt.SigningMethodHS512, testKey, goodClaims(clk)),
		"not signed at all":       sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, goodClaims(clk)),
		"no expiry":               sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.ExpiresAt = nil })),
		"another issuer":          sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Issuer = "someone-else" })),
		"no issuer":               sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Issuer = "" })),
		"no subject":              sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Subject = "" })),
		"a subject that is no ID": sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Subject = "1042" })),
		"the zero ID":             sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Subject = uuid.Nil.String() })),
		"an unknown role":         sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Role = "admin" })),
		"no role":                 sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Role = "" })),
		"version zero":            sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Ver = 0 })),
		"a branch that is no ID":  sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Branch = "bole" })),
		"a manager of no branch":  sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Branch = "" })),
		"an owner of a branch":    sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Role = "owner" })),
		"a waiter with no phone":  sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Role = "waiter" })),
		"a manager with a phone":  sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) { c.Device = uuid.NewString() })),
		"a phone that is no ID": sign(t, jwt.SigningMethodHS256, testKey, edit(func(c *claims) {
			c.Role, c.Device = "waiter", "samsung"
		})),
	}

	// The body changed after signing: a waiter who makes himself the owner.
	parts := strings.Split(good, ".")
	body, _ := base64.RawURLEncoding.DecodeString(parts[1])
	forged := strings.Replace(string(body), `"role":"manager"`, `"role":"owner"`, 1)
	if forged == string(body) {
		t.Fatal("the test did not change the token's body")
	}
	cases["the body changed after signing"] = parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(forged)) + "." + parts[2]
	cases["the signature cut off"] = parts[0] + "." + parts[1] + "."

	for name, raw := range cases {
		if d, err := tok.parse(raw); err == nil {
			t.Errorf("%s: accepted as %+v", name, d)
		} else if err != errBadToken {
			t.Errorf("%s: err = %v, want the one answer for every bad token", name, err)
		}
	}
}
