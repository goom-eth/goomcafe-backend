package httpx

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/logx"
)

// syncBuffer lets the test read the log while the server writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lines returns the log as one decoded JSON object per line.
func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %v\n%s", err, line)
		}
		out = append(out, m)
	}
	return out
}

// newStack builds the same middleware stack as the real server around a
// router the test fills in.
func newStack(t *testing.T, register func(root *Router)) (http.Handler, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	log := logx.New(logs, logx.Options{Level: slog.LevelDebug, Format: logx.FormatJSON})
	root := NewRouter()
	register(root)
	return Chain(root, Observe(log), Recover(), SecurityHeaders()), logs
}

func do(h http.Handler, method, target string, body io.Reader, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func errorOf(t *testing.T, rr *httptest.ResponseRecorder) apierr.Payload {
	t.Helper()
	if ct := rr.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	var body apierr.Body
	dec := json.NewDecoder(rr.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		t.Fatalf("the response is not in the error format: %v", err)
	}
	if body.Error.RequestID == "" || body.Error.RequestID != rr.Header().Get("X-Request-ID") {
		t.Errorf("request_id %q does not match X-Request-ID %q", body.Error.RequestID, rr.Header().Get("X-Request-ID"))
	}
	return body.Error
}

func TestUnknownAddressIs404InTheErrorFormat(t *testing.T) {
	h, _ := newStack(t, func(root *Router) {
		root.Get("/api/v1/things", func(w http.ResponseWriter, r *http.Request) error { return NoContent(w) })
	})
	rr := do(h, "GET", "/api/v1/nothing-here", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rr.Code)
	}
	if e := errorOf(t, rr); e.Code != apierr.CodeNotFound {
		t.Errorf("code = %s", e.Code)
	}
}

func TestWrongMethodIs405WithAllow(t *testing.T) {
	h, _ := newStack(t, func(root *Router) {
		root.Get("/api/v1/things", func(w http.ResponseWriter, r *http.Request) error { return NoContent(w) })
	})
	rr := do(h, "DELETE", "/api/v1/things", nil)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", rr.Code)
	}
	if e := errorOf(t, rr); e.Code != apierr.CodeMethodNotAllowed {
		t.Errorf("code = %s", e.Code)
	}
	if allow := rr.Header().Get("Allow"); !strings.Contains(allow, "GET") {
		t.Errorf("Allow = %q", allow)
	}
}

func TestHandlerErrorsUseTheErrorFormat(t *testing.T) {
	h, logs := newStack(t, func(root *Router) {
		root.Get("/known", func(w http.ResponseWriter, r *http.Request) error {
			return apierr.Conflict("receipt_already_used", "This receipt has already paid a table.")
		})
		root.Get("/broken", func(w http.ResponseWriter, r *http.Request) error {
			return errors.New("dial tcp 10.0.0.5:5432: connection refused")
		})
	})

	rr := do(h, "GET", "/known", nil)
	if e := errorOf(t, rr); rr.Code != 409 || e.Code != "receipt_already_used" {
		t.Errorf("known error: status %d code %s", rr.Code, e.Code)
	}

	rr = do(h, "GET", "/broken", nil)
	e := errorOf(t, rr)
	if rr.Code != 500 || e.Code != apierr.CodeInternal {
		t.Errorf("unknown error: status %d code %s", rr.Code, e.Code)
	}
	if strings.Contains(rr.Body.String(), "10.0.0.5") || strings.Contains(e.Message, "refused") {
		t.Errorf("the response leaks the cause: %s", e.Message)
	}
	// The cause is in the log, under the same request ID.
	var found bool
	for _, l := range logs.lines(t) {
		if l["msg"] == "request failed" && l["request_id"] == e.RequestID && strings.Contains(l["err"].(string), "connection refused") {
			found = true
		}
	}
	if !found {
		t.Errorf("the cause was not logged with the request ID:\n%s", logs.String())
	}
}

func TestPanicIs500InTheErrorFormat(t *testing.T) {
	h, logs := newStack(t, func(root *Router) {
		root.Get("/panic", func(w http.ResponseWriter, r *http.Request) error { panic("boom") })
	})
	rr := do(h, "GET", "/panic", nil)
	if e := errorOf(t, rr); rr.Code != 500 || e.Code != apierr.CodeInternal {
		t.Errorf("status %d code %s", rr.Code, e.Code)
	}
	out := logs.String()
	if !strings.Contains(out, "panic in handler") || !strings.Contains(out, "boom") {
		t.Errorf("the panic was not logged:\n%s", out)
	}
}

func TestAccessLogHoldsTheRouteNeverThePath(t *testing.T) {
	h, logs := newStack(t, func(root *Router) {
		root.Get("/t/{code}", func(w http.ResponseWriter, r *http.Request) error {
			AddLogAttrs(r.Context(), slog.String("table_id", "tbl_1"))
			return JSON(w, http.StatusOK, map[string]string{"code": r.PathValue("code")})
		})
	})

	do(h, "GET", "/t/STICKERSECRET?ref=FT24123ABCDE", nil, "Authorization", "Bearer TOKENSECRET", "Cookie", "device=DEVICESECRET")
	do(h, "GET", "/nowhere/STICKERSECRET?ref=FT24123ABCDE", nil)

	out := logs.String()
	for _, secret := range []string{"STICKERSECRET", "FT24123ABCDE", "TOKENSECRET", "DEVICESECRET"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log contains %q:\n%s", secret, out)
		}
	}

	lines := logs.lines(t)
	if len(lines) != 2 {
		t.Fatalf("want 2 access log lines, got %d:\n%s", len(lines), out)
	}
	matched, unmatched := lines[0], lines[1]
	if matched["route"] != "GET /t/{code}" || matched["status"] != float64(200) || matched["method"] != "GET" || matched["table_id"] != "tbl_1" {
		t.Errorf("matched line = %v", matched)
	}
	if _, ok := matched["duration_ms"]; !ok {
		t.Errorf("matched line has no duration_ms: %v", matched)
	}
	if unmatched["route"] != "unmatched" || unmatched["status"] != float64(404) || unmatched["error_code"] != "not_found" {
		t.Errorf("unmatched line = %v", unmatched)
	}
}

func TestClientRequestIDIsNotTrusted(t *testing.T) {
	h, logs := newStack(t, func(root *Router) {
		root.Get("/x", func(w http.ResponseWriter, r *http.Request) error { return NoContent(w) })
	})
	rr := do(h, "GET", "/x", nil, "X-Request-ID", "FT24123ABCDE")
	id := rr.Header().Get("X-Request-ID")
	if len(id) != 32 || id == "FT24123ABCDE" {
		t.Errorf("X-Request-ID = %q, want a fresh 32-character ID", id)
	}
	if strings.Contains(logs.String(), "FT24123ABCDE") {
		t.Error("the client's request ID reached the log")
	}
}

func TestQuietLogMovesTheLineToDebug(t *testing.T) {
	h, logs := newStack(t, func(root *Router) {
		root.Get("/healthz", func(w http.ResponseWriter, r *http.Request) error {
			QuietLog(r.Context())
			return NoContent(w)
		})
	})
	do(h, "GET", "/healthz", nil)
	lines := logs.lines(t)
	if len(lines) != 1 || lines[0]["level"] != "DEBUG" {
		t.Errorf("lines = %v, want one DEBUG line", lines)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h, _ := newStack(t, func(root *Router) {
		root.Get("/x", func(w http.ResponseWriter, r *http.Request) error { return NoContent(w) })
	})
	for _, target := range []string{"/x", "/missing"} {
		hd := do(h, "GET", target, nil).Header()
		if hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "no-referrer" || hd.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: security headers missing: %v", target, hd)
		}
	}
}

func TestGroupsAddPrefixAndMiddlewareInOrder(t *testing.T) {
	var order []string
	mark := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}

	h, _ := newStack(t, func(root *Router) {
		api := root.Group("/api/v1", mark("api"), NoStore())
		staff := api.Group("/staff", mark("staff"))
		staff.Get("/{id}", func(w http.ResponseWriter, r *http.Request) error {
			order = append(order, "handler:"+r.PathValue("id"))
			return NoContent(w)
		})
		root.Get("/outside", func(w http.ResponseWriter, r *http.Request) error { return NoContent(w) })
	})

	rr := do(h, "GET", "/api/v1/staff/42", nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rr.Code)
	}
	if got := strings.Join(order, ","); got != "api,staff,handler:42" {
		t.Errorf("order = %s", got)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		t.Error("the group's NoStore did not run")
	}
	if got := do(h, "GET", "/outside", nil).Header().Get("Cache-Control"); got != "" {
		t.Errorf("group middleware ran outside the group: Cache-Control = %q", got)
	}
}

func TestMountServesASubtree(t *testing.T) {
	h, _ := newStack(t, func(root *Router) {
		root.Mount("/staff/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "page:"+r.URL.Path)
		}))
	})
	if got := do(h, "GET", "/staff/reports/today", nil).Body.String(); got != "page:/staff/reports/today" {
		t.Errorf("body = %q", got)
	}
}

func TestBadRoutesPanicAtStart(t *testing.T) {
	for name, register := range map[string]func(r *Router){
		"path without slash":  func(r *Router) { r.Get("things", nil) },
		"group ending in /":   func(r *Router) { r.Group("/api/") },
		"group without slash": func(r *Router) { r.Group("api") },
		"same route twice": func(r *Router) {
			h := func(w http.ResponseWriter, r *http.Request) error { return nil }
			r.Get("/a", h)
			r.Get("/a", h)
		},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("want a panic")
				}
			}()
			register(NewRouter())
		})
	}
}

func TestErrorAfterTheResponseStartedIsNotWrittenTwice(t *testing.T) {
	h, _ := newStack(t, func(root *Router) {
		root.Get("/half", func(w http.ResponseWriter, r *http.Request) error {
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "partial")
			return errors.New("failed halfway")
		})
	})
	rr := do(h, "GET", "/half", nil)
	if rr.Code != http.StatusOK || rr.Body.String() != "partial" {
		t.Errorf("status %d body %q, want the response left as it was", rr.Code, rr.Body.String())
	}
}

func TestTimeoutAnswersTimeout(t *testing.T) {
	h, _ := newStack(t, func(root *Router) {
		api := root.Group("/api", Timeout(20*time.Millisecond))
		api.Get("/slow", func(w http.ResponseWriter, r *http.Request) error {
			select {
			case <-r.Context().Done():
				return r.Context().Err()
			case <-time.After(5 * time.Second):
				return NoContent(w)
			}
		})
	})
	rr := do(h, "GET", "/api/slow", nil)
	if e := errorOf(t, rr); rr.Code != http.StatusServiceUnavailable || e.Code != apierr.CodeTimeout {
		t.Errorf("status %d code %s", rr.Code, e.Code)
	}
}

// An open line must reach the client piece by piece, through every wrapper.
func TestStreamingWorksThroughTheStack(t *testing.T) {
	release := make(chan struct{})
	h, _ := newStack(t, func(root *Router) {
		root.Get("/events", func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: first\n\n")
			if err := http.NewResponseController(w).Flush(); err != nil {
				return err
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			_, _ = io.WriteString(w, "data: second\n\n")
			return nil
		})
	})
	srv := httptest.NewServer(h)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/events", nil)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	br := bufio.NewReader(resp.Body)
	first, err := br.ReadString('\n')
	if err != nil || first != "data: first\n" {
		t.Fatalf("first event = %q, %v; it should arrive before the handler ends", first, err)
	}
	close(release)
	rest, _ := io.ReadAll(br)
	if !strings.Contains(string(rest), "data: second") {
		t.Errorf("rest = %q", rest)
	}
}

func TestDecodeJSON(t *testing.T) {
	type login struct {
		Code string `json:"code"`
		PIN  string `json:"pin"`
	}
	const jsonType = "application/json"

	cases := []struct {
		name        string
		contentType string
		body        string
		wantStatus  int
		wantCode    apierr.Code
	}{
		{"valid", jsonType, `{"code":"W12","pin":"4821"}`, 0, ""},
		{"valid with charset", "application/json; charset=utf-8", `{"code":"W12","pin":"4821"}`, 0, ""},
		{"valid with trailing space", jsonType, `{"code":"W12","pin":"4821"}` + "\n  ", 0, ""},
		{"no content type", "", `{"code":"W12"}`, 415, apierr.CodeUnsupportedMediaType},
		{"form post", "application/x-www-form-urlencoded", `code=W12`, 415, apierr.CodeUnsupportedMediaType},
		{"empty", jsonType, ``, 400, apierr.CodeInvalidJSON},
		{"cut short", jsonType, `{"code":"W1`, 400, apierr.CodeInvalidJSON},
		{"not json", jsonType, `code=W12`, 400, apierr.CodeInvalidJSON},
		{"wrong type", jsonType, `{"code":12}`, 400, apierr.CodeInvalidJSON},
		{"unknown field", jsonType, `{"code":"W12","role":"owner"}`, 400, apierr.CodeInvalidJSON},
		{"two values", jsonType, `{"code":"W12"}{"code":"W13"}`, 400, apierr.CodeInvalidJSON},
		{"junk after", jsonType, `{"code":"W12"} x`, 400, apierr.CodeInvalidJSON},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/login", strings.NewReader(c.body))
			if c.contentType != "" {
				req.Header.Set("Content-Type", c.contentType)
			}
			var got login
			err := DecodeJSON(httptest.NewRecorder(), req, &got)
			if c.wantStatus == 0 {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if got.Code != "W12" || got.PIN != "4821" {
					t.Errorf("decoded %+v", got)
				}
				return
			}
			e := apierr.From(err)
			if err == nil || e.Status != c.wantStatus || e.Code != c.wantCode {
				t.Errorf("got %v, want %d %s", err, c.wantStatus, c.wantCode)
			}
			// The message helps, but never repeats a value from the body.
			if strings.Contains(e.Message, "W12") || strings.Contains(e.Message, "owner") {
				t.Errorf("the message repeats the body: %s", e.Message)
			}
		})
	}
}

func TestDecodeJSONRefusesALargeBody(t *testing.T) {
	body := `{"code":"` + strings.Repeat("a", 200) + `"}`
	req := httptest.NewRequest("POST", "/login", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	var dst struct {
		Code string `json:"code"`
	}
	err := DecodeJSONLimit(httptest.NewRecorder(), req, &dst, 64)
	if e := apierr.From(err); err == nil || e.Status != http.StatusRequestEntityTooLarge || e.Code != apierr.CodeBodyTooLarge {
		t.Errorf("got %v, want 413 body_too_large", err)
	}
}

func TestJSONThatCannotBeEncodedIsAnInternalError(t *testing.T) {
	rr := httptest.NewRecorder()
	err := JSON(rr, http.StatusOK, map[string]any{"bad": make(chan int)})
	if e := apierr.From(err); err == nil || e.Code != apierr.CodeInternal {
		t.Errorf("got %v", err)
	}
	if rr.Body.Len() != 0 {
		t.Error("nothing should be written when encoding fails")
	}
}

func TestRequestIDOutsideARequestIsEmpty(t *testing.T) {
	if RequestID(context.Background()) != "" {
		t.Error("want an empty ID")
	}
	// These must not panic outside a request.
	AddLogAttrs(context.Background(), slog.String("a", "b"))
	QuietLog(context.Background())
}

func TestCrossSite(t *testing.T) {
	for site, want := range map[string]bool{
		"":            false, // an old browser, or a program
		"same-origin": false,
		"Same-Origin": false,
		"same-site":   true,
		"cross-site":  true,
		"none":        true, // typed into the address bar: not a page's own request
	} {
		r := httptest.NewRequest("GET", "/", nil)
		if site != "" {
			r.Header.Set("Sec-Fetch-Site", site)
		}
		if got := CrossSite(r); got != want {
			t.Errorf("Sec-Fetch-Site %q: CrossSite = %v, want %v", site, got, want)
		}
	}
}
