// Package faketest gives tests the fake Goom Verify (fake-goomverify/), the
// program that answers as Goom Verify's partner API does. Unlike
// partnertest's stand-in, which a test fills with answers, the fake is the
// same program the apps are tested against: its answers follow the
// receipt's number.
//
// CI starts it beside the server's tests. On a developer's machine:
//
//	cd fake-goomverify && go run ./cmd/fake-goomverify
//	GOOMCAFE_TEST_GOOMVERIFY_URL=http://127.0.0.1:8090 go test ./...
//
// It is for tests only.
package faketest

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/logx"
)

// URLVar names the fake's address.
const URLVar = "GOOMCAFE_TEST_GOOMVERIFY_URL"

// partnerKey is the partner key the fake accepts unless told another.
const partnerKey = "fake-partner-key"

// holdAddr is the port a test listens on while it holds the fake. Go runs
// the tests of several packages at once, and the fake's switches are
// shared: one test at a time holds it. The system frees the port when the
// test's process ends, even when it crashes.
const holdAddr = "127.0.0.1:18090"

// holdWait is how long a test waits for another to let the fake go.
const holdWait = 2 * time.Minute

// Fake is the fake Goom Verify, held by one test.
type Fake struct {
	t testing.TB
	// URL is its address.
	URL string
}

// Use returns the fake, reset, held by this test until it ends. Without
// its address the test is skipped, except in CI, where a skipped test
// would hide it.
func Use(t testing.TB) *Fake {
	t.Helper()
	url := os.Getenv(URLVar)
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("%s is not set: CI starts the fake Goom Verify for these tests", URLVar)
		}
		t.Skipf("no fake Goom Verify: set %s", URLVar)
	}
	hold(t)
	f := &Fake{t: t, URL: url}
	f.Do("POST", "/_fake/reset", nil, nil)
	t.Cleanup(func() { f.Do("POST", "/_fake/reset", nil, nil) })
	return f
}

// hold waits until no other test holds the fake, then holds it until t
// ends.
func hold(t testing.TB) {
	t.Helper()
	deadline := time.Now().Add(holdWait)
	for {
		l, err := net.Listen("tcp", holdAddr)
		if err == nil {
			t.Cleanup(func() { _ = l.Close() })
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("another test held the fake Goom Verify for %s: %v", holdWait, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Key is the partner key the fake accepts, in the shape the Goom Verify
// client reads it.
func (f *Fake) Key(context.Context) (logx.Secret, error) {
	return partnerKey, nil
}

// Do calls one of the fake's switches (fake-goomverify/README.md), and
// decodes its answer into out when out is not nil.
func (f *Fake) Do(method, path string, in, out any) {
	f.t.Helper()
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			f.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, f.URL+path, &body)
	if err != nil {
		f.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("the fake Goom Verify at %s: %v", f.URL, err)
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
