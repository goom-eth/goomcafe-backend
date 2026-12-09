// Package system holds the routes that describe the server itself:
//
//	GET /healthz       is the program running?            (Docker, Caddy)
//	GET /readyz        can it serve? (database, …)        (deploys, monitoring)
//	GET /api/v1/meta   which server and version is this?  (the app and the pages)
//
// It is also the smallest example of a feature package: it owns its routes
// and registers them itself. See ARCHITECTURE.md, "Adding a feature".
package system

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/buildinfo"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/logx"
)

// APIVersion is the version in the API's path. See ARCHITECTURE.md for when
// it may change.
const APIVersion = "v1"

// checkTimeout is how long one readiness check may take.
const checkTimeout = 2 * time.Second

// Check reports whether one part the server depends on is usable.
type Check func(ctx context.Context) error

// Health is the list of readiness checks. Each part adds its own when it is
// wired in: the database adds "db".
type Health struct {
	mu     sync.RWMutex
	checks []namedCheck
}

type namedCheck struct {
	name  string
	check Check
}

// NewHealth returns an empty list: a server with no dependencies is ready.
func NewHealth() *Health { return &Health{} }

// Add registers a readiness check under a short name such as "db".
func (h *Health) Add(name string, check Check) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checks = append(h.checks, namedCheck{name: name, check: check})
}

// run runs every check and reports each result as "ok" or "failed".
func (h *Health) run(ctx context.Context) (results map[string]string, ready bool) {
	h.mu.RLock()
	checks := append([]namedCheck(nil), h.checks...)
	h.mu.RUnlock()

	results = make(map[string]string, len(checks))
	ready = true
	for _, c := range checks {
		cctx, cancel := context.WithTimeout(ctx, checkTimeout)
		err := c.check(cctx)
		cancel()
		if err != nil {
			ready = false
			results[c.name] = "failed"
			// The reason goes to the log only. It can hold addresses.
			logx.From(ctx).LogAttrs(ctx, slog.LevelWarn, "readiness check failed",
				slog.String("check", c.name), slog.Any("err", err))
			continue
		}
		results[c.name] = "ok"
	}
	return results, ready
}

// Register adds the system routes: the health routes on root, and meta on
// the API group.
func Register(root *httpx.Router, api *access.Router, health *Health, build buildinfo.Info) {
	root.Get("/healthz", live)
	root.Get("/readyz", health.ready)
	api.Get(access.Public, "/meta", meta(build))
}

type statusResponse struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks,omitempty"`
}

func live(w http.ResponseWriter, r *http.Request) error {
	httpx.QuietLog(r.Context())
	return httpx.JSON(w, http.StatusOK, statusResponse{Status: "ok"})
}

func (h *Health) ready(w http.ResponseWriter, r *http.Request) error {
	httpx.QuietLog(r.Context())
	results, ready := h.run(r.Context())
	if !ready {
		return httpx.JSON(w, http.StatusServiceUnavailable, statusResponse{Status: "not_ready", Checks: results})
	}
	return httpx.JSON(w, http.StatusOK, statusResponse{Status: "ready", Checks: results})
}

// MetaResponse is the body of GET /api/v1/meta. It matches the Meta schema
// in contract/openapi.yaml.
type MetaResponse struct {
	Service string `json:"service"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	API     string `json:"api"`
	// Time is the server's clock, in UTC. Phones use it to notice that their
	// own clock is wrong.
	Time time.Time `json:"time"`
}

func meta(build buildinfo.Info) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		return httpx.JSON(w, http.StatusOK, MetaResponse{
			Service: build.Service,
			Version: build.Version,
			Commit:  build.Commit,
			API:     APIVersion,
			Time:    time.Now().UTC().Truncate(time.Second),
		})
	}
}
