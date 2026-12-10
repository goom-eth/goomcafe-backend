package app

import (
	"net/http"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe"
	"goomcafe.et/server/internal/guest"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/staff"
	"goomcafe.et/server/internal/system"
	"goomcafe.et/server/internal/tables"
)

// routes builds the whole route table. The address space of one
// installation (technical design, section 3):
//
//	/healthz, /readyz   this server's health                  (here)
//	/api/v1/…           the API, described in contract/       (here)
//	/events             the open lines (Server-Sent Events)   (reserved)
//	/t/<sticker code>   the guest pages                       (reserved)
//	/staff/…            the staff pages                       (reserved)
//	/app/…              the waiter app's APK                  (reserved)
//
// A feature adds itself with one line below. Keep the lines sorted by
// feature name, so that two people adding features rarely touch the same
// line.
//
// Every API route is registered with its level (access.Public, Staff,
// Manager, Owner): who may call it. Routes lists them all.
func (a *App) routes() http.Handler {
	root := httpx.NewRouter()

	// Every normal API route: never cached, and limited in time. The
	// streaming routes are registered on root, without the time limit.
	api := access.NewRouter(
		root.Group("/api/"+system.APIVersion,
			httpx.NoStore(),
			httpx.Timeout(a.cfg.RequestTimeout),
		),
		a.auth.Guard,
	)
	a.api = api

	audit.Register(api, a.db)
	a.auth.Register(api)
	cafe.Register(api, a.db, a.audit)
	guest.Register(api, a.db)
	staff.Register(api, a.db, a.audit)
	system.Register(root, api, a.health, a.build)
	tables.Register(api, a.db, a.audit, a.cfg.PublicURL)

	// Outermost first: every request is observed, a panic becomes a 500
	// that is still logged, and every response gets the security headers.
	return httpx.Chain(root,
		httpx.Observe(a.log),
		httpx.Recover(),
		httpx.SecurityHeaders(),
	)
}

// Routes returns every API route with its level: the list that is compared
// with the API contract, and read in a security review.
func (a *App) Routes() []access.Route { return a.api.Routes() }
