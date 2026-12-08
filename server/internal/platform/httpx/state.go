// Package httpx is the HTTP toolkit every feature uses: the router, the
// middleware, JSON in and out, and the single place errors are written.
//
// It holds no business rules. A feature package registers its routes on a
// *Router and returns errors from its handlers; httpx does the rest.
package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"sync"
)

// state is what the server remembers about one request. Observe creates it;
// the router, the error writer and later middleware (logins) add to it; the
// access log line reads it at the end.
type state struct {
	id  string
	rec *recorder

	mu      sync.Mutex
	route   string
	errCode string
	quiet   bool
	attrs   []slog.Attr
}

type stateKey struct{}

func stateFrom(ctx context.Context) *state {
	st, _ := ctx.Value(stateKey{}).(*state)
	return st
}

// RequestID returns the ID of the current request, or "" outside a request.
// The same ID is in the X-Request-ID header, in error bodies and in the log.
func RequestID(ctx context.Context) string {
	if st := stateFrom(ctx); st != nil {
		return st.id
	}
	return ""
}

// AddLogAttrs adds attributes to this request's access log line. The login
// middleware uses it for staff_id, role and branch_id. IDs only: the logging
// rule in package logx applies.
func AddLogAttrs(ctx context.Context, attrs ...slog.Attr) {
	if st := stateFrom(ctx); st != nil {
		st.mu.Lock()
		st.attrs = append(st.attrs, attrs...)
		st.mu.Unlock()
	}
}

// QuietLog moves this request's access log line to debug level. Health
// checks use it, so that a probe every few seconds does not fill the log.
func QuietLog(ctx context.Context) {
	if st := stateFrom(ctx); st != nil {
		st.mu.Lock()
		st.quiet = true
		st.mu.Unlock()
	}
}

func (st *state) setRoute(route string) {
	st.mu.Lock()
	st.route = route
	st.mu.Unlock()
}

func (st *state) setErrCode(code string) {
	st.mu.Lock()
	st.errCode = code
	st.mu.Unlock()
}

// newRequestID returns 32 random hex characters. An ID sent by the client is
// never used: it would let anything the client chooses into the log.
func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails; see crypto/rand
	return hex.EncodeToString(b[:])
}
