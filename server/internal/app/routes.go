package app

import (
	"net/http"

	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/system"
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
func (a *App) routes() http.Handler {
	root := httpx.NewRouter()

	// Every normal API route: never cached, and limited in time. The
	// streaming routes are registered on root, without the time limit.
	api := root.Group("/api/"+system.APIVersion,
		httpx.NoStore(),
		httpx.Timeout(a.cfg.RequestTimeout),
	)

	system.Register(root, api, a.health, a.build)

	// Outermost first: every request is observed, a panic becomes a 500
	// that is still logged, and every response gets the security headers.
	return httpx.Chain(root,
		httpx.Observe(a.log),
		httpx.Recover(),
		httpx.SecurityHeaders(),
	)
}
