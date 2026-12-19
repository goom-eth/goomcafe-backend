package app

import (
	"net/http"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe"
	"goomcafe.et/server/internal/devices"
	"goomcafe.et/server/internal/guest"
	"goomcafe.et/server/internal/liveboard"
	"goomcafe.et/server/internal/menus"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/ratelimit"
	"goomcafe.et/server/internal/ratings"
	"goomcafe.et/server/internal/releases"
	"goomcafe.et/server/internal/staff"
	"goomcafe.et/server/internal/system"
	"goomcafe.et/server/internal/tables"
	"goomcafe.et/server/internal/waiterapp"
)

// routes builds the whole route table. The address space of one
// installation (technical design, section 3):
//
//	/healthz, /readyz   this server's health                  (here)
//	/api/v1/…           the API, described in contract/       (here)
//	/api/v1/events      the open lines (Server-Sent Events): API routes,
//	                    with no time limit                    (here)
//	/t/<sticker code>   the guest pages                       (reserved)
//	/join/<code>        what a phone's join QR holds; the app reads the code
//	                    from it, and nothing is served there
//	/staff/…            the staff pages                       (reserved)
//	/app/<file>         the waiter app's APK (package releases) (here)
//
// A feature adds itself with one line below. Keep the lines sorted by
// feature name, so that two people adding features rarely touch the same
// line.
//
// Every API route is registered with its level (access.Public, Guest,
// Staff, Manager, Owner): who may call it. Routes lists them all.
//
// Every route of level public is limited per address (the contract, "Who
// may call what"): publicPerMinute requests a minute, publicBurst at once.
// A guest's page or a login makes a few requests, and many guests of one
// cafe may share an address.
func (a *App) routes() http.Handler {
	root := httpx.NewRouter()
	public := ratelimit.NewLimiter(a.clock, publicPerMinute, publicBurst).PerAddress(a.cfg.TrustedProxies)
	// A guest's phone is guarded by live service, a person by the login.
	guard := func(level access.Level) httpx.Middleware {
		switch level {
		case access.Guest:
			return a.service.Guard()
		case access.Public:
			check := a.auth.Guard(level)
			return func(next http.Handler) http.Handler { return public(check(next)) }
		}
		return a.auth.Guard(level)
	}

	// Every normal API route: never cached, and limited in time. The
	// streaming routes are registered on root, without the time limit.
	api := access.NewRouter(
		root.Group("/api/"+system.APIVersion,
			httpx.NoStore(),
			httpx.Timeout(a.cfg.RequestTimeout),
		),
		guard,
	)
	a.api = api
	// The open lines stay open for hours: the same prefix and checks,
	// without the time limit.
	stream := api.On(root.Group("/api/"+system.APIVersion, httpx.NoStore()))

	audit.Register(api, a.db)
	a.auth.Register(api)
	a.banks.Register(api)
	a.buzz.Register(api)
	cafe.RegisterWith(api, a.db, a.audit, a.newBranch, a.photos, a.auth.ConfirmOwner)
	devices.Register(api, a.db, a.audit, a.clock)
	a.hub.Register(stream, a.auth.Recheck)
	guest.Register(api, a.db)
	liveboard.New(a.db, a.hub, a.clock, liveMoney{a.payments}, a.service, a.shifts, a.forward, a.auth.Recheck, liveDays{a.reports}).WithStock(liveStock{a.stock}).Register(api, stream)
	menus.Register(api, a.db, a.audit, a.photos)
	menus.RegisterManage(api, a.db, a.audit, a.events, a.photos, menuStock{a.stock})
	a.payments.Register(api)
	ratings.New(a.db, a.clock).Register(api)
	// The waiter app: an APK of the data folder, a post in the cafe's
	// Telegram channel, or both.
	posted := a.cfg.AppRelease
	releases.New(a.cfg.DataDir, a.cfg.PublicURL, a.log).
		WithChannel(releases.Channel{Version: posted.Version, Build: posted.Build, Notes: posted.Notes, URL: posted.ChannelURL}).
		Register(api, root)
	a.service.Register(api, stream)
	// Switching a table or a person off takes it off the shifts.
	rota := a.shifts
	rota.Register(api)
	rota.RegisterManage(api)
	staff.Register(api, a.db, a.audit, rota)
	a.reports.Register(api)
	a.stock.Register(api)
	system.Register(root, api, a.health, a.build)
	tables.Register(api, a.db, a.audit, a.cfg.PublicURL, rota)
	waiterapp.New(a.db, owed{a.payments}, stockLevels{a.stock}).Register(api)
	a.photos.Register(root)

	// Outermost first: every request is observed, a panic becomes a 500
	// that is still logged, and every response gets the security headers.
	return httpx.Chain(root,
		httpx.Observe(a.log),
		httpx.Recover(),
		httpx.SecurityHeaders(),
	)
}

// The limit on the routes with no login, per address.
const (
	publicPerMinute = 120
	publicBurst     = 120
)

// Routes returns every API route with its level: the list that is compared
// with the API contract, and read in a security review.
func (a *App) Routes() []access.Route { return a.api.Routes() }
