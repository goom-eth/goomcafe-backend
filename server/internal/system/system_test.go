package system

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/buildinfo"
	"goomcafe.et/server/internal/platform/httpx"
)

func newHandler(health *Health) http.Handler {
	root := httpx.NewRouter()
	// Nobody is logged in: the system routes must answer anyway.
	api := access.NewRouter(root.Group("/api/"+APIVersion), accesstest.As(nil))
	Register(root, api, health, buildinfo.Info{Service: "goomcafe-server", Version: "1.2.3", Commit: "abc123"})
	return root
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", target, nil))
	return rr
}

func TestHealthz(t *testing.T) {
	rr := get(newHandler(NewHealth()), "/healthz")
	if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != `{"status":"ok"}` {
		t.Errorf("status %d body %s", rr.Code, rr.Body)
	}
}

func TestReadyzWithNoChecksIsReady(t *testing.T) {
	rr := get(newHandler(NewHealth()), "/readyz")
	if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != `{"status":"ready"}` {
		t.Errorf("status %d body %s", rr.Code, rr.Body)
	}
}

func TestReadyzReportsEachCheck(t *testing.T) {
	health := NewHealth()
	health.Add("db", func(ctx context.Context) error { return nil })
	h := newHandler(health)

	rr := get(h, "/readyz")
	if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != `{"status":"ready","checks":{"db":"ok"}}` {
		t.Errorf("status %d body %s", rr.Code, rr.Body)
	}

	health.Add("relay", func(ctx context.Context) error {
		return errors.New("dial tcp 10.0.0.9:443: connection refused")
	})
	rr = get(h, "/readyz")
	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", rr.Code)
	}
	body := strings.TrimSpace(rr.Body.String())
	if body != `{"status":"not_ready","checks":{"db":"ok","relay":"failed"}}` {
		t.Errorf("body = %s", body)
	}
	if strings.Contains(body, "10.0.0.9") {
		t.Error("the reason of a failed check must stay in the log")
	}
}

func TestReadyzGivesEachCheckADeadline(t *testing.T) {
	health := NewHealth()
	health.Add("db", func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the check got no deadline")
		}
		return nil
	})
	get(newHandler(health), "/readyz")
}

func TestMeta(t *testing.T) {
	before := time.Now().UTC().Add(-time.Second)
	rr := get(newHandler(NewHealth()), "/api/v1/meta")
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}

	var fields map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"service", "version", "commit", "api", "time"} {
		if _, ok := fields[key]; !ok {
			t.Errorf("meta has no %q: %s", key, rr.Body)
		}
	}
	if len(fields) != 5 {
		t.Errorf("meta has fields the contract does not describe: %s", rr.Body)
	}

	var m MetaResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m.Service != "goomcafe-server" || m.Version != "1.2.3" || m.Commit != "abc123" || m.API != "v1" {
		t.Errorf("meta = %+v", m)
	}
	if m.Time.Before(before) || m.Time.Location() != time.UTC {
		t.Errorf("time = %v, want now, in UTC", m.Time)
	}
}
