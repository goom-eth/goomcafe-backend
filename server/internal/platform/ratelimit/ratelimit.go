// Package ratelimit slows down whoever asks too often, or guesses.
//
// Two tools, both kept in memory. One installation is one process, so the
// counts need no database, and a restart that forgets them is harmless.
//
//   - Limiter: at most so many requests a minute from one key. Every route
//     with no login has one, per address (app/routes.go).
//   - Backoff: after a few failures for one key, every further try must
//     wait, and the wait doubles with each failure, up to a longest wait. A
//     success forgets the key. Logins have one per login and one per
//     address; joining a phone has one per address. Claim also limits how
//     many tries of one key run at once, so that tries sent together cannot
//     all start before the first failure is counted.
//
// A client's address is what Proxies.Addr says: the connection's, or the one
// Caddy names, when the connection comes from Caddy.
package ratelimit

import (
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/httpx"
)

// sweepEvery is how often the keys that are as good as new are forgotten.
const sweepEvery = time.Minute

// --- The client's address -------------------------------------------------------

// Proxies are the addresses of the proxies in front of the server: Caddy.
// Only a request that comes from one of them is believed when it names the
// client.
type Proxies []netip.Prefix

// Addr returns the key of the client that sent r: its address, as text.
//
// The address is the connection's. When the connection comes from one of the
// proxies, it is the X-Real-IP header the proxy sets instead; a client cannot
// set it, because Caddy replaces it. An IPv6 address counts as its /64: one
// home or phone has a whole /64 to choose from.
func (p Proxies) Addr(r *http.Request) string {
	peer, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		// Not "address:port": not from a network listener. Keep it whole.
		return r.RemoteAddr
	}
	addr := peer.Addr().Unmap()
	if p.trusts(addr) {
		if named, err := netip.ParseAddr(strings.TrimSpace(r.Header.Get("X-Real-IP"))); err == nil {
			addr = named.Unmap()
		}
	}
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}

func (p Proxies) trusts(addr netip.Addr) bool {
	for _, prefix := range p {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// --- Requests per minute --------------------------------------------------------

// Limiter lets each key make burst requests at once, and then perMinute
// requests a minute: a bucket of burst tokens, filled again at a steady
// rate. It is safe for use by many requests at once.
type Limiter struct {
	clock clock.Clock
	rate  float64 // tokens a second
	burst float64

	mu    sync.Mutex
	keys  map[string]*bucket
	swept time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
}

// NewLimiter returns a Limiter. It panics on a limit that lets nothing
// through: that is a mistake in the program.
func NewLimiter(clk clock.Clock, perMinute, burst int) *Limiter {
	if perMinute < 1 || burst < 1 {
		panic("ratelimit.NewLimiter: the limits must be at least 1")
	}
	return &Limiter{clock: clk, rate: float64(perMinute) / 60, burst: float64(burst), keys: map[string]*bucket{}}
}

// Allow takes one request from key's allowance. When none is left, it says
// how long until there is one.
func (l *Limiter) Allow(key string) (wait time.Duration, ok bool) {
	now := l.clock.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)

	b, found := l.keys[key]
	if !found {
		b = &bucket{tokens: l.burst, at: now}
		l.keys[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()*l.rate)
	b.at = now
	if b.tokens >= 1 {
		b.tokens--
		return 0, true
	}
	return time.Duration((1 - b.tokens) / l.rate * float64(time.Second)), false
}

// sweep forgets the keys whose bucket is full again: they are as new.
func (l *Limiter) sweep(now time.Time) {
	if now.Sub(l.swept) < sweepEvery {
		return
	}
	l.swept = now
	refill := time.Duration(l.burst / l.rate * float64(time.Second))
	for k, b := range l.keys {
		if now.Sub(b.at) >= refill {
			delete(l.keys, k)
		}
	}
}

// PerAddress is middleware that answers 429 too_many, with Retry-After,
// to a client over its allowance.
func (l *Limiter) PerAddress(p Proxies) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return httpx.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			if wait, ok := l.Allow(p.Addr(r)); !ok {
				return apierr.RateLimited(wait)
			}
			next.ServeHTTP(w, r)
			return nil
		})
	}
}

// --- Failures -------------------------------------------------------------------

// Rule says how a Backoff slows a key down.
type Rule struct {
	// Free is how many failures cost nothing.
	Free int
	// First is the wait after failure number Free. Each further failure
	// doubles it.
	First time.Duration
	// Max is the longest wait.
	Max time.Duration
	// Forget is how long after its last failure a key starts again.
	Forget time.Duration
}

// Backoff counts failures per key. It is safe for use by many requests at
// once.
type Backoff struct {
	clock clock.Clock
	rule  Rule

	mu    sync.Mutex
	keys  map[string]*failures
	swept time.Time
	// busy is how many tries of each key are running now (Claim).
	busy map[string]int
}

type failures struct {
	n    int
	last time.Time
}

// NewBackoff returns a Backoff. It panics on a rule that makes no sense:
// that is a mistake in the program.
func NewBackoff(clk clock.Clock, rule Rule) *Backoff {
	if rule.Free < 0 || rule.First <= 0 || rule.Max < rule.First || rule.Forget < rule.Max {
		panic("ratelimit.NewBackoff: the rule makes no sense")
	}
	return &Backoff{clock: clk, rule: rule, keys: map[string]*failures{}, busy: map[string]int{}}
}

// Wait says how long key must still wait before its next try: 0 when it
// may try now.
func (b *Backoff) Wait(key string) time.Duration {
	now := b.clock.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	f, found := b.keys[key]
	if !found {
		return 0
	}
	if now.Sub(f.last) >= b.rule.Forget {
		delete(b.keys, key)
		return 0
	}
	return max(0, f.last.Add(b.after(f.n)).Sub(now))
}

// Claim starts one try for key, when key may try now and fewer than
// inFlight of its tries are running. It returns release, to call once the
// try's failure is counted (or forgotten), and 0. Otherwise it returns nil
// and how long to wait: the failures' wait, or rule.First while too many
// tries run.
//
// Checking the wait and starting the try are one step: tries sent at once
// cannot all pass the check before the first of them fails.
func (b *Backoff) Claim(key string, inFlight int) (release func(), wait time.Duration) {
	if inFlight < 1 {
		panic("ratelimit.Backoff.Claim: at least one try must be able to run")
	}
	now := b.clock.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if f, found := b.keys[key]; found {
		if now.Sub(f.last) >= b.rule.Forget {
			delete(b.keys, key)
		} else if wait := f.last.Add(b.after(f.n)).Sub(now); wait > 0 {
			return nil, wait
		}
	}
	if b.busy[key] >= inFlight {
		return nil, b.rule.First
	}
	b.busy[key]++
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.busy[key]--; b.busy[key] <= 0 {
				delete(b.busy, key)
			}
		})
	}, 0
}

// Fail counts one failure for key.
func (b *Backoff) Fail(key string) {
	now := b.clock.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sweep(now)
	f, found := b.keys[key]
	if !found || now.Sub(f.last) >= b.rule.Forget {
		f = &failures{}
		b.keys[key] = f
	}
	f.n++
	f.last = now
}

// Reset forgets key's failures: it succeeded.
func (b *Backoff) Reset(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.keys, key)
}

// after is the wait after n failures.
func (b *Backoff) after(n int) time.Duration {
	if n < b.rule.Free {
		return 0
	}
	wait := b.rule.First
	for i := b.rule.Free; i < n && wait < b.rule.Max; i++ {
		wait *= 2
	}
	return min(wait, b.rule.Max)
}

// sweep forgets the keys whose last failure is old enough.
func (b *Backoff) sweep(now time.Time) {
	if now.Sub(b.swept) < sweepEvery {
		return
	}
	b.swept = now
	for k, f := range b.keys {
		if now.Sub(f.last) >= b.rule.Forget {
			delete(b.keys, k)
		}
	}
}
