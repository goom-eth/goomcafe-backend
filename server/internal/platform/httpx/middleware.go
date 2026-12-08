package httpx

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/logx"
)

// Observe is the outermost middleware. For every request it:
//
//   - creates the request ID and returns it in X-Request-ID;
//   - puts a logger that carries the ID into the context (logx.From);
//   - writes one access log line when the request ends.
//
// The access log line holds the method, the route pattern, the status, the
// size and the time taken. It never holds the real path, the query string,
// a header or a body: sticker codes live in paths and receipt references in
// queries. An address that matches no route is logged as "unmatched".
func Observe(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &recorder{ResponseWriter: w}
			st := &state{id: newRequestID(), rec: rec}

			ctx := context.WithValue(r.Context(), stateKey{}, st)
			ctx = logx.WithContext(ctx, log.With(slog.String("request_id", st.id)))
			rec.Header().Set("X-Request-ID", st.id)

			defer func() {
				st.mu.Lock()
				route, errCode, quiet, extra := st.route, st.errCode, st.quiet, st.attrs
				st.mu.Unlock()
				if route == "" {
					route = "unmatched"
				}
				status := rec.statusOrDefault()

				attrs := make([]slog.Attr, 0, 8+len(extra))
				attrs = append(attrs,
					slog.String("request_id", st.id),
					slog.String("method", r.Method),
					slog.String("route", route),
					slog.Int("status", status),
					slog.Int64("bytes", rec.bytes),
					slog.Int64("duration_ms", time.Since(start).Milliseconds()),
				)
				if errCode != "" {
					attrs = append(attrs, slog.String("error_code", errCode))
				}
				attrs = append(attrs, extra...)

				level := slog.LevelInfo
				switch {
				case status >= http.StatusInternalServerError:
					level = slog.LevelError
				case quiet:
					level = slog.LevelDebug
				}
				log.LogAttrs(ctx, level, "request", attrs...)
			}()

			next.ServeHTTP(rec, r.WithContext(ctx))
		})
	}
}

// Recover turns a panic in a handler into a 500 in the standard format and
// logs it with its stack. Place it inside Observe.
func Recover() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if v == http.ErrAbortHandler {
					panic(v) // the standard way to abort a response; not ours to handle
				}
				ctx := r.Context()
				logx.From(ctx).LogAttrs(ctx, slog.LevelError, "panic in handler",
					slog.String("panic", fmt.Sprint(v)),
					slog.String("stack", string(debug.Stack())))
				WriteError(w, r, apierr.Internal(nil))
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// SecurityHeaders sets the headers every response needs.
//
// Referrer-Policy matters here: guest pages live at /t/<sticker code>, and
// the code must not leak to other sites through the Referer header.
// HTTPS and HSTS are Caddy's job.
func SecurityHeaders() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("X-Frame-Options", "DENY")
			next.ServeHTTP(w, r)
		})
	}
}

// NoStore tells browsers and proxies never to keep the response. Every API
// answer is live data.
func NoStore() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			next.ServeHTTP(w, r)
		})
	}
}

// timeoutGrace is how long after the deadline the connection stays usable,
// so that the timeout error itself can still be written.
const timeoutGrace = 5 * time.Second

// Timeout gives the request d to finish. The handler's context expires after
// d (a handler that returns the context's error answers "timeout"), and a
// client that reads or writes too slowly is cut off shortly after.
//
// The server has no global read or write timeout, because the open lines
// (/events) must stay open. Put Timeout on every group of normal routes and
// leave it off the streaming ones.
func Timeout(d time.Duration) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()

			// Not every writer supports deadlines (tests, HTTP/2 edge
			// cases). The context deadline still applies when it does not.
			rc := http.NewResponseController(w)
			deadline := time.Now().Add(d + timeoutGrace)
			_ = rc.SetReadDeadline(deadline)
			_ = rc.SetWriteDeadline(deadline)

			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
