// Package app puts the server together. It is the only package that knows
// every other one: it builds the shared parts, hands them to the features,
// and runs the HTTP server until it is told to stop.
//
// Features never import each other and never import app. What one feature
// needs from another, it declares as a small interface, and app passes the
// implementation in. The audit log is the exception: every change writes to
// it, so every feature imports package audit (ARCHITECTURE.md, section 2.1).
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/auth"
	"goomcafe.et/server/internal/banks"
	"goomcafe.et/server/internal/buzz"
	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/keys"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/buildinfo"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/jobs"
	"goomcafe.et/server/internal/platform/photos"
	"goomcafe.et/server/internal/platform/secretbox"
	"goomcafe.et/server/internal/reports"
	"goomcafe.et/server/internal/service"
	"goomcafe.et/server/internal/shifts"
	"goomcafe.et/server/internal/stock"
	"goomcafe.et/server/internal/system"
)

// Deps are the parts of the outside world the server uses. main opens the
// real ones and closes them after the server has stopped; a test passes its
// own (dbtest.New for the database).
//
// Goom Verify is not one of them: a test names its stand-in's address in
// the settings (GoomVerifyURL), as an installation does.
type Deps struct {
	// DB is the database, open and at the version this program needs.
	DB *db.DB
	// Photos is the folder of the menu's photos (photos.Open). A test
	// passes an empty folder of its own.
	Photos *photos.Store
	// Clock tells the time. Nil means the real clock; a test passes one it
	// can set.
	Clock clock.Clock
	// Buzz takes buzzes to phones. Nil means the relay the settings name,
	// or none: buzzes are off. A test passes a stand-in.
	Buzz buzz.Sender
}

// App is the assembled server.
type App struct {
	cfg      config.Config
	log      *slog.Logger
	build    buildinfo.Info
	db       *db.DB
	photos   *photos.Store
	clock    clock.Clock
	audit    *audit.Log
	keys     *keys.Store
	auth     *auth.Service
	events   *events.Log
	hub      *events.Hub
	service  *service.Service
	buzz     *buzz.Buzzes
	banks    *banks.Banks
	payments *payments.Payments
	stock    *stock.Stock
	reports  *reports.Reports
	shifts   *shifts.Shifts
	jobs     *jobs.Runner
	health   *system.Health
	api      *access.Router
	handler  http.Handler
}

// New assembles the server around its dependencies. It opens nothing itself.
func New(cfg config.Config, log *slog.Logger, deps Deps) *App {
	if deps.DB == nil {
		// A mistake in the program, not something that can happen at run time.
		panic("app.New: Deps.DB is required")
	}
	if deps.Photos == nil {
		panic("app.New: Deps.Photos is required")
	}
	if deps.Clock == nil {
		deps.Clock = clock.System()
	}
	a := &App{
		cfg:    cfg,
		log:    log,
		build:  buildinfo.Get(),
		db:     deps.DB,
		photos: deps.Photos,
		clock:  deps.Clock,
		health: system.NewHealth(),
	}
	a.audit = audit.New(a.clock)
	a.keys = keys.New(a.db, secretbox.New(cfg.SecretKey.Reveal()))
	a.auth = auth.New(a.db, auth.Options{
		Key:            []byte(cfg.AuthKey.Reveal()),
		TokenTTL:       cfg.AuthTokenTTL,
		WaiterTokenTTL: cfg.WaiterTokenTTL,
		Clock:          a.clock,
		Audit:          a.audit,
		Proxies:        cfg.TrustedProxies,
	})
	a.events = events.New(a.clock)
	a.hub = events.NewHub(a.db, a.log, events.Options{Clock: a.clock})
	a.service = service.New(a.db, a.audit, a.events, a.hub, a.clock)
	// Confirming and cancelling lines of orders moves the stock.
	a.stock = stock.New(a.db, a.audit, a.events, a.clock)
	a.service.UseStock(a.stock)
	a.jobs = jobs.New(a.log)
	a.jobs.Add(jobs.Job{Name: "events.delete_old", Every: 10 * time.Minute, Run: a.hub.DeleteOld})
	a.jobs.Add(jobs.Job{Name: "service.end_quiet", Every: service.QuietEvery, Run: a.service.EndQuiet})
	sender := deps.Buzz
	if sender == nil && cfg.BuzzURL != "" {
		sender = buzz.NewRelay(cfg.BuzzURL, a.keys.Func(keys.Buzz))
	}
	a.buzz = buzz.New(a.db, sender, a.log, a.clock)
	if sender != nil {
		a.jobs.Add(jobs.Job{Name: "buzz.send", Every: buzz.RunEvery, Run: a.buzz.Run})
	}
	// Goom Verify, when the settings name it. Without it, payment checks are
	// off.
	var partner *goomverify.Client
	if cfg.GoomVerifyURL != "" {
		partner = goomverify.New(cfg.GoomVerifyURL, a.keys.Func(keys.GoomVerify))
	}
	a.banks = banks.New(a.db, a.audit, partner, a.log, a.clock)
	a.banks.UseEvents(a.events)
	a.payments = payments.New(a.db, a.audit, a.events, a.service, a.auth, partner, a.log, a.clock)
	a.service.UseBills(bills{a.payments})
	a.jobs.Add(jobs.Job{Name: "payments.forget_names", Every: payments.ForgetNamesEvery, Run: a.payments.ForgetNames})
	// The night reports, made at each branch's closing time, ask paying
	// what the tables owe.
	a.reports = reports.New(a.db, a.audit, reportBills{a.payments}, a.clock)
	a.jobs.Add(jobs.Job{Name: "reports.night", Every: reports.MakeEvery, Run: a.reports.MakeDue})
	// The staff pages' standing shift plans, followed by the clock.
	a.shifts = shifts.New(a.db, a.audit, a.clock, a.service)
	a.jobs.Add(jobs.Job{Name: "shifts.follow_plans", Every: shifts.FollowEvery, Run: a.shifts.FollowPlans})
	// The staff pages' Live board shows which waiters' phones hold the line.
	a.hub.OnPresence(a.presence)
	if partner != nil {
		a.jobs.Add(jobs.Job{Name: "banks.refresh", Every: banks.RefreshEvery, Run: a.banks.Refresh})
		a.jobs.Add(jobs.Job{Name: "banks.send_accounts", Every: banks.SendEvery, Run: a.banks.SendAccounts})
	}
	a.health.Add("db", a.db.Check)
	a.handler = a.routes()
	return a
}

// Handler returns the server's whole HTTP handler. Tests use it directly.
func (a *App) Handler() http.Handler { return a.handler }

// Run listens on the configured address and serves until ctx is cancelled.
func (a *App) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", a.cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", a.cfg.HTTPAddr, err)
	}
	return a.Serve(ctx, ln)
}

// Serve serves on ln until ctx is cancelled, then shuts down gracefully:
// it stops accepting, lets requests in flight finish (up to the shutdown
// timeout), and returns nil when everything stopped cleanly.
func (a *App) Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{
		Handler: a.handler,

		// There is deliberately no ReadTimeout or WriteTimeout. They apply
		// to every connection, and the open lines (/events) must stay open
		// for hours. Normal routes get their limit per route instead, from
		// httpx.Timeout on their group (see routes.go).
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,

		ErrorLog: slog.NewLogLogger(a.log.Handler(), slog.LevelWarn),
	}

	// The open lines and the jobs run beside the server, until it stops.
	// When it stops, the hub closes every open line first: otherwise
	// Shutdown would wait for them until its time is up.
	background, stopBackground := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() { _ = a.hub.Run(background) })
	running.Go(func() { a.jobs.Run(background) })
	srv.RegisterOnShutdown(a.hub.Stop)
	defer func() {
		stopBackground()
		running.Wait()
	}()

	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	a.log.LogAttrs(ctx, slog.LevelInfo, "server started",
		slog.String("addr", ln.Addr().String()),
		slog.String("version", a.build.Version),
		slog.String("commit", a.build.Commit),
		slog.Any("config", a.cfg))

	select {
	case err := <-served:
		// Serve only returns by itself when it cannot go on.
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
	}

	a.log.Info("server stopping")
	sctx, cancel := context.WithTimeout(context.Background(), a.cfg.ShutdownTimeout)
	defer cancel()

	err := srv.Shutdown(sctx)
	if err != nil {
		_ = srv.Close()
		err = fmt.Errorf("graceful shutdown: %w", err)
	}
	if serr := <-served; serr != nil && !errors.Is(serr, http.ErrServerClosed) {
		err = errors.Join(err, fmt.Errorf("http server: %w", serr))
	}

	a.log.Info("server stopped")
	return err
}
