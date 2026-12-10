package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/logx"
	"goomcafe.et/server/internal/platform/photos"
	"goomcafe.et/server/internal/setup"
)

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

// startServer runs the real server on a free port, the way main does, with a
// database of its own. It returns the server's address, its log and a
// function that stops it.
func startServer(t *testing.T) (base string, logs *syncBuffer, stop func() error) {
	t.Helper()
	base, logs, stop, _ = startServerWithDB(t)
	return base, logs, stop
}

// emptyPhotos is a photo folder of the test's own, removed after it.
func emptyPhotos(t *testing.T) *photos.Store {
	t.Helper()
	store, err := photos.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func startServerWithDB(t *testing.T) (base string, logs *syncBuffer, stop func() error, database *db.DB) {
	t.Helper()
	return startServerWith(t, nil)
}

// startServerWith is startServerWithDB, with settings that change changes.
// change also gets the database, for what must be there before the server
// starts.
func startServerWith(t *testing.T, change func(*config.Config, *db.DB)) (base string, logs *syncBuffer, stop func() error, database *db.DB) {
	t.Helper()
	database = dbtest.New(t)
	cfg, err := config.Load(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	cfg.ShutdownTimeout = 5 * time.Second
	if change != nil {
		change(&cfg, database)
	}

	logs = &syncBuffer{}
	log := logx.New(logs, logx.Options{Level: slog.LevelDebug, Format: logx.FormatJSON})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := New(cfg, log, Deps{DB: database, Photos: emptyPhotos(t)})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx, ln) }()

	var once sync.Once
	var stopErr error
	stop = func() error {
		once.Do(func() {
			cancel()
			select {
			case stopErr = <-done:
			case <-time.After(10 * time.Second):
				t.Error("the server did not stop")
			}
		})
		return stopErr
	}
	t.Cleanup(func() { _ = stop() })
	return "http://" + ln.Addr().String(), logs, stop, database
}

func get(t *testing.T, url string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, body
}

// The task's "done when": the server starts, and errors come back in the
// agreed format.
func TestServerStartsAndAnswers(t *testing.T) {
	base, logs, stop := startServer(t)

	t.Run("healthz", func(t *testing.T) {
		resp, body := get(t, base+"/healthz")
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"status":"ok"}` {
			t.Errorf("status %d body %s", resp.StatusCode, body)
		}
	})

	t.Run("readyz", func(t *testing.T) {
		resp, body := get(t, base+"/readyz")
		if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"status":"ready","checks":{"db":"ok"}}` {
			t.Errorf("status %d body %s", resp.StatusCode, body)
		}
	})

	t.Run("meta says hello", func(t *testing.T) {
		resp, body := get(t, base+"/api/v1/meta")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d body %s", resp.StatusCode, body)
		}
		var meta struct {
			Service string `json:"service"`
			API     string `json:"api"`
		}
		if err := json.Unmarshal(body, &meta); err != nil {
			t.Fatal(err)
		}
		if meta.Service != "goomcafe-server" || meta.API != "v1" {
			t.Errorf("meta = %+v", meta)
		}
		if resp.Header.Get("Cache-Control") != "no-store" {
			t.Error("API answers must not be cached")
		}
		if resp.Header.Get("X-Request-ID") == "" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("headers = %v", resp.Header)
		}
	})

	t.Run("errors come back in the agreed format", func(t *testing.T) {
		for target, want := range map[string]struct {
			status int
			code   apierr.Code
		}{
			"/api/v1/does-not-exist": {http.StatusNotFound, apierr.CodeNotFound},
			"/somewhere/else":        {http.StatusNotFound, apierr.CodeNotFound},
		} {
			resp, body := get(t, base+target)
			var e apierr.Body
			dec := json.NewDecoder(bytes.NewReader(body))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&e); err != nil {
				t.Fatalf("%s: not the error format: %v\n%s", target, err, body)
			}
			if resp.StatusCode != want.status || e.Error.Code != want.code {
				t.Errorf("%s: status %d code %s", target, resp.StatusCode, e.Error.Code)
			}
			if e.Error.RequestID == "" || e.Error.RequestID != resp.Header.Get("X-Request-ID") {
				t.Errorf("%s: request_id %q, header %q", target, e.Error.RequestID, resp.Header.Get("X-Request-ID"))
			}
			if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
				t.Errorf("%s: Content-Type = %q", target, ct)
			}
		}

		req, _ := http.NewRequest(http.MethodPost, base+"/api/v1/meta", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var e apierr.Body
		if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusMethodNotAllowed || e.Error.Code != apierr.CodeMethodNotAllowed {
			t.Errorf("POST meta: status %d code %s", resp.StatusCode, e.Error.Code)
		}
	})

	if err := stop(); err != nil {
		t.Errorf("the server did not stop cleanly: %v", err)
	}
	out := logs.String()
	for _, want := range []string{"server started", "server stopping", "server stopped"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log has no %q line:\n%s", want, out)
		}
	}
}

// A request that is being answered when the server is told to stop must
// still get its answer.
func TestShutdownLetsRequestsFinish(t *testing.T) {
	cfg, err := config.Load(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	a := New(cfg, logx.New(io.Discard, logx.Options{}), Deps{DB: dbtest.New(t), Photos: emptyPhotos(t)})

	started := make(chan struct{})
	release := make(chan struct{})
	inner := a.handler
	a.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(started)
			<-release
			_, _ = io.WriteString(w, "finished")
			return
		}
		inner.ServeHTTP(w, r)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx, ln) }()

	type result struct {
		body string
		err  error
	}
	got := make(chan result, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/slow")
		if err != nil {
			got <- result{err: err}
			return
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		got <- result{body: string(b), err: err}
	}()

	<-started
	cancel() // "stop", while /slow is still being answered
	select {
	case err := <-done:
		t.Fatalf("the server stopped before the request finished: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)

	if r := <-got; r.err != nil || r.body != "finished" {
		t.Errorf("the request in flight got %q, %v", r.body, r.err)
	}
	if err := <-done; err != nil {
		t.Errorf("Serve returned %v", err)
	}
}

func TestRunFailsWhenThePortIsTaken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	cfg, _ := config.Load(func(string) (string, bool) { return "", false })
	cfg.HTTPAddr = ln.Addr().String()
	err = New(cfg, logx.New(io.Discard, logx.Options{}), Deps{DB: dbtest.New(t), Photos: emptyPhotos(t)}).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "listen on") {
		t.Errorf("Run = %v, want a listen error", err)
	}
}

// When the database stops answering, the server stays alive (so that it is
// not restarted for nothing) but says it cannot serve, and says why only in
// its own log.
func TestNotReadyWhenTheDatabaseIsDown(t *testing.T) {
	base, logs, _, database := startServerWithDB(t)

	database.Close() // the database goes away

	resp, body := get(t, base+"/readyz")
	if resp.StatusCode != http.StatusServiceUnavailable ||
		strings.TrimSpace(string(body)) != `{"status":"not_ready","checks":{"db":"failed"}}` {
		t.Errorf("readyz: status %d body %s", resp.StatusCode, body)
	}
	if resp, body := get(t, base+"/healthz"); resp.StatusCode != http.StatusOK {
		t.Errorf("healthz: status %d body %s; the server itself is still alive", resp.StatusCode, body)
	}
	if !strings.Contains(logs.String(), "readiness check failed") {
		t.Errorf("the log does not say why:\n%s", logs.String())
	}
}

func TestNewNeedsADatabase(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("New without a database should panic: it is a mistake in the program")
		}
	}()
	cfg, _ := config.Load(func(string) (string, bool) { return "", false })
	New(cfg, logx.New(io.Discard, logx.Options{}), Deps{})
}

func postJSON(t *testing.T, url, body string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, b
}

// The whole way, through the real server: an empty installation is set up,
// and its owner logs in with the password that setup handed out.
func TestSetUpThenLogIn(t *testing.T) {
	base, logs, _, database := startServerWithDB(t)

	// Nobody can log in to an empty installation.
	resp, body := postJSON(t, base+"/api/v1/auth/login/owner", `{"phone":"0911234567","password":"anything at all"}`)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"invalid_credentials"`) {
		t.Fatalf("before setup: status %d body %s", resp.StatusCode, body)
	}

	res, err := setup.Run(context.Background(), database, setup.Input{
		CafeName: "Entoto Cafe", Calendar: "ethiopian", VATRateBP: 1500,
		OwnerName: "Almaz Tesfaye", OwnerPhone: "0911234567",
	})
	if err != nil {
		t.Fatal(err)
	}

	resp, body = postJSON(t, base+"/api/v1/auth/login/owner", `{"phone":"0911234567","password":"`+res.Password+`"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("after setup: status %d body %s", resp.StatusCode, body)
	}
	var login struct {
		Token string `json:"token"`
		Me    struct {
			ID   string `json:"id"`
			Role string `json:"role"`
		} `json:"me"`
	}
	if err := json.Unmarshal(body, &login); err != nil {
		t.Fatal(err)
	}
	if login.Token == "" || login.Me.Role != "owner" || login.Me.ID != res.OwnerID.String() {
		t.Errorf("login = %s", body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Error("a login answer must never be cached")
	}

	// With the token, the two first endpoints answer.
	authGet := func(path string) (int, string) {
		req, err := http.NewRequest("GET", base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+login.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if status, body := authGet("/api/v1/me"); status != http.StatusOK || !strings.Contains(body, `"role":"owner"`) || !strings.Contains(body, `"branch_id":null`) {
		t.Errorf("GET /me: status %d body %s", status, body)
	}
	// A new installation has no branch yet.
	if status, body := authGet("/api/v1/branches"); status != http.StatusOK || strings.TrimSpace(body) != `{"branches":[]}` {
		t.Errorf("GET /branches: status %d body %s", status, body)
	}
	// Without the token, neither does.
	for _, path := range []string{"/api/v1/me", "/api/v1/branches"} {
		if resp, _ := get(t, base+path); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s without a token: status %d, want 401", path, resp.StatusCode)
		}
	}

	// Nothing of it reaches the log but the owner's ID.
	out := logs.String()
	for _, secret := range []string{res.Password, login.Token, "Almaz", "0911234567", "251911234567"} {
		if strings.Contains(out, secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
	if !strings.Contains(out, res.OwnerID.String()) {
		t.Errorf("the log does not say who logged in, by ID:\n%s", out)
	}
}

// Every route with no login is limited per address (the contract, "Who may
// call what"), and only those: the health checks are not, nor is anyone
// logged in.
func TestRoutesWithNoLoginAreLimitedPerAddress(t *testing.T) {
	cfg, err := config.Load(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC))
	h := New(cfg, logx.New(io.Discard, logx.Options{}), Deps{DB: dbtest.New(t), Photos: emptyPhotos(t), Clock: clk}).Handler()
	get := func(path, from string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = from
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		return rr
	}

	for i := range publicBurst {
		if rr := get("/api/v1/meta", "196.188.1.5:1"); rr.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i+1, rr.Code)
		}
	}
	rr := get("/api/v1/guest/tables/AAAAAAAAAAAAAAAAAAAAAAAAAA", "196.188.1.5:1")
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("Retry-After") != "1" {
		t.Errorf("one more: %d, Retry-After %q; want 429 and 1", rr.Code, rr.Header().Get("Retry-After"))
	}
	if rr := get("/api/v1/meta", "196.188.1.6:1"); rr.Code != http.StatusOK {
		t.Errorf("another address: %d", rr.Code)
	}
	if rr := get("/healthz", "196.188.1.5:1"); rr.Code != http.StatusOK {
		t.Errorf("the health check: %d", rr.Code)
	}
	// A route with a login is not limited this way: it answers 401, not 429.
	if rr := get("/api/v1/me", "196.188.1.5:1"); rr.Code != http.StatusUnauthorized {
		t.Errorf("a route with a login: %d", rr.Code)
	}
	clk.Advance(time.Second)
	if rr := get("/api/v1/meta", "196.188.1.5:1"); rr.Code != http.StatusOK {
		t.Errorf("a second later: %d", rr.Code)
	}
}
