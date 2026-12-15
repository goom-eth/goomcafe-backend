package ratelimit_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/ratelimit"
)

var start = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

func TestTheClientsAddress(t *testing.T) {
	caddy := ratelimit.Proxies{netip.MustParsePrefix("172.29.68.10/32")}
	cases := []struct {
		name, remote, realIP string
		proxies              ratelimit.Proxies
		want                 string
	}{
		{"no proxy", "196.188.1.5:40000", "", nil, "196.188.1.5"},
		{"a client cannot name itself", "196.188.1.5:40000", "10.9.9.9", caddy, "196.188.1.5"},
		{"Caddy names the client", "172.29.68.10:50000", "196.188.1.5", caddy, "196.188.1.5"},
		{"Caddy names nobody", "172.29.68.10:50000", "", caddy, "172.29.68.10"},
		{"Caddy names nonsense", "172.29.68.10:50000", "somebody", caddy, "172.29.68.10"},
		{"an IPv4 client over IPv6", "[::ffff:196.188.1.5]:40000", "", nil, "196.188.1.5"},
		{"an IPv6 client counts as its /64", "[2001:db8:1:2:aa:bb:cc:dd]:40000", "", nil, "2001:db8:1:2::/64"},
		{"Caddy names an IPv6 client", "172.29.68.10:50000", "2001:db8:1:2::7", caddy, "2001:db8:1:2::/64"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = c.remote
			if c.realIP != "" {
				r.Header.Set("X-Real-IP", c.realIP)
			}
			if got := c.proxies.Addr(r); got != c.want {
				t.Errorf("Addr = %q, want %q", got, c.want)
			}
		})
	}
}

func TestALimiterLetsABurstThroughAndThenASteadyRate(t *testing.T) {
	clk := clock.NewFake(start)
	l := ratelimit.NewLimiter(clk, 60, 3) // one a second, three at once

	for i := range 3 {
		if _, ok := l.Allow("a"); !ok {
			t.Fatalf("request %d of the burst was refused", i+1)
		}
	}
	wait, ok := l.Allow("a")
	if ok || wait != time.Second {
		t.Fatalf("the fourth: ok %v, wait %v; want refused, wait 1s", ok, wait)
	}
	// Another key has its own allowance.
	if _, ok := l.Allow("b"); !ok {
		t.Error("another key was refused")
	}
	clk.Advance(time.Second)
	if _, ok := l.Allow("a"); !ok {
		t.Error("after a second, one more should pass")
	}
	if _, ok := l.Allow("a"); ok {
		t.Error("only one more should pass")
	}
	// The bucket never holds more than the burst.
	clk.Advance(time.Hour)
	for range 3 {
		l.Allow("a")
	}
	if _, ok := l.Allow("a"); ok {
		t.Error("an hour's rest gave more than the burst")
	}
}

func TestPerAddressAnswers429(t *testing.T) {
	l := ratelimit.NewLimiter(clock.NewFake(start), 1, 1)
	h := httpx.Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }),
		l.PerAddress(nil))
	call := func(remote string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		return rr
	}
	if rr := call("196.188.1.5:1"); rr.Code != 204 {
		t.Fatalf("first: %d", rr.Code)
	}
	rr := call("196.188.1.5:2")
	if rr.Code != 429 || rr.Header().Get("Retry-After") != "60" {
		t.Errorf("second: %d, Retry-After %q; want 429 and 60", rr.Code, rr.Header().Get("Retry-After"))
	}
	if rr := call("196.188.1.6:1"); rr.Code != 204 {
		t.Errorf("another address: %d", rr.Code)
	}
}

func TestABackoffWaitsLongerAfterEachFailure(t *testing.T) {
	clk := clock.NewFake(start)
	b := ratelimit.NewBackoff(clk, ratelimit.Rule{Free: 3, First: time.Second, Max: 4 * time.Second, Forget: time.Hour})

	for range 2 {
		b.Fail("1042")
	}
	if w := b.Wait("1042"); w != 0 {
		t.Fatalf("after 2 failures: wait %v, want none", w)
	}
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second} {
		b.Fail("1042")
		if w := b.Wait("1042"); w != want {
			t.Errorf("after %d failures: wait %v, want %v", i+3, w, want)
		}
		clk.Advance(want)
		if w := b.Wait("1042"); w != 0 {
			t.Errorf("after waiting %v: still %v", want, w)
		}
	}
	if w := b.Wait("2077"); w != 0 {
		t.Errorf("another key waits %v", w)
	}

	// A success forgets.
	b.Reset("1042")
	b.Fail("1042")
	if w := b.Wait("1042"); w != 0 {
		t.Errorf("after a success and one failure: wait %v", w)
	}

	// So does time.
	for range 5 {
		b.Fail("M01")
	}
	clk.Advance(time.Hour)
	b.Fail("M01")
	if w := b.Wait("M01"); w != 0 {
		t.Errorf("an hour after the last failure, one more: wait %v, want none", w)
	}
}

func TestRulesThatMakeNoSenseStopTheProgram(t *testing.T) {
	for name, f := range map[string]func(){
		"a limiter of 0": func() { ratelimit.NewLimiter(clock.System(), 0, 1) },
		"no first wait":  func() { ratelimit.NewBackoff(clock.System(), ratelimit.Rule{Max: time.Second, Forget: time.Hour}) },
		"forgotten too soon": func() {
			ratelimit.NewBackoff(clock.System(), ratelimit.Rule{First: time.Second, Max: time.Hour, Forget: time.Minute})
		},
		"a longest wait short": func() {
			ratelimit.NewBackoff(clock.System(), ratelimit.Rule{First: time.Minute, Max: time.Second, Forget: time.Hour})
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			f()
		}()
	}
}

func TestABackoffLetsOnlySoManyTriesOfAKeyRunAtOnce(t *testing.T) {
	clk := clock.NewFake(start)
	b := ratelimit.NewBackoff(clk, ratelimit.Rule{Free: 2, First: time.Second, Max: 4 * time.Second, Forget: time.Hour})

	// One at a time: a second try waits while the first runs.
	release, wait := b.Claim("1042", 1)
	if release == nil || wait != 0 {
		t.Fatalf("the first try: wait %v", wait)
	}
	if r, w := b.Claim("1042", 1); r != nil || w != time.Second {
		t.Errorf("a second try while the first runs: wait %v, want %v", w, time.Second)
	}
	if r, w := b.Claim("2077", 1); r == nil || w != 0 {
		t.Errorf("another key: wait %v, want none", w)
	} else {
		r()
	}
	b.Fail("1042")
	release()
	release() // twice is once
	r, w := b.Claim("1042", 1)
	if r == nil || w != 0 {
		t.Fatalf("after the first ended: wait %v, want none", w)
	}
	// The failures still decide: after the free ones, every try waits.
	b.Fail("1042")
	r()
	if r, w := b.Claim("1042", 1); r != nil || w != time.Second {
		t.Errorf("after 2 failures: wait %v, want %v", w, time.Second)
	}
	clk.Advance(time.Second)
	if r, w := b.Claim("1042", 1); r == nil || w != 0 {
		t.Errorf("after the wait: wait %v, want none", w)
	}

	// A few at a time.
	var releases []func()
	for i := range 4 {
		r, w := b.Claim("196.188.1.5", 4)
		if r == nil || w != 0 {
			t.Fatalf("try %d of 4: wait %v", i+1, w)
		}
		releases = append(releases, r)
	}
	if r, w := b.Claim("196.188.1.5", 4); r != nil || w != time.Second {
		t.Errorf("a fifth at once: wait %v, want %v", w, time.Second)
	}
	releases[0]()
	if r, w := b.Claim("196.188.1.5", 4); r == nil || w != 0 {
		t.Errorf("once one ended: wait %v, want none", w)
	}
}
