// Command goomcafe is the Goom Cafe core: one program per cafe that serves
// the API, the open lines, the guest pages, the staff pages and the waiter
// app, and runs the background jobs.
//
//	goomcafe serve            run the server (the default)
//	goomcafe migrate up       bring the database to this program's version
//	goomcafe migrate status   list the migrations and which are applied
//	goomcafe migrate down     undo the newest migration (never in prod)
//	goomcafe setup            create the cafe and its owner, once
//	goomcafe keys             store the cafe's keys to Goom Verify and the relay
//	goomcafe stickers         write a branch's sticker sheet, a PDF
//	goomcafe version          print the version
//	goomcafe healthcheck      ask a running server whether it is alive
//
// Settings come from GOOMCAFE_* environment variables; see .env.example.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"goomcafe.et/server/internal/app"
	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/platform/buildinfo"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/logx"
	"goomcafe.et/server/internal/platform/migrate"
	"goomcafe.et/server/internal/platform/photos"
	"goomcafe.et/server/migrations"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes one command and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		return serve(stdout, stderr)
	case "migrate":
		return migrateCmd(args[1:], stdout, stderr)
	case "setup":
		return setupCmd(args[1:], stdout, stderr)
	case "keys":
		return keysCmd(args[1:], os.Stdin, stdout, stderr)
	case "stickers":
		return stickersCmd(args[1:], stdout, stderr)
	case "version":
		b := buildinfo.Get()
		fmt.Fprintf(stdout, "%s %s (commit %s, built %s, %s)\n", b.Service, b.Version, b.Commit, b.Date, b.Go)
		return 0
	case "healthcheck":
		return healthcheck(stdout, stderr)
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "goomcafe: unknown command %q\n\n", cmd)
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: goomcafe [command]

Commands:
  serve            run the server (the default)
  migrate up       bring the database to this program's version
  migrate status   list the migrations and which are applied
  migrate down     undo the newest migration; it deletes data (never in prod)
  setup            create the cafe and its owner, once; "goomcafe setup -h" lists what it asks
  keys             store the cafe's keys to Goom Verify and the buzz relay; "goomcafe keys -h"
  stickers         write a branch's sticker sheet, a PDF: "goomcafe stickers BRANCH > stickers.pdf"
  version          print the version
  healthcheck      ask a running server whether it is alive (exit code 0 = alive)

Settings come from GOOMCAFE_* environment variables; see .env.example.
`)
}

func serve(stdout, stderr io.Writer) int {
	cfg, err := config.FromEnv()
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: the configuration is not valid:\n%v\n", err)
		return 1
	}

	log := logx.New(stdout, logx.Options{Level: cfg.LogLevel, Format: cfg.LogFormat})
	slog.SetDefault(log)
	for _, name := range config.UnknownVars(os.Environ()) {
		log.Warn("unknown setting, ignored; check the spelling", slog.String("variable", name))
	}

	// Ctrl+C, and the stop signal Docker sends.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(ctx, cfg.DatabaseURL.Reveal(), db.Options{MaxConns: cfg.DBMaxConns})
	if err != nil {
		log.Error("cannot use the database", slog.Any("err", err))
		return 1
	}
	// Closed last, after the server has stopped answering.
	defer database.Close()

	// The program never migrates by itself, and never runs on a database of
	// another version: its queries would fail one by one, during service.
	if err := checkDatabaseVersion(ctx, database); err != nil {
		log.Error("the database is not at this program's version", slog.Any("err", err))
		return 1
	}

	store, err := photos.Open(cfg.DataDir)
	if err != nil {
		log.Error("cannot keep the photos", slog.Any("err", err))
		return 1
	}

	if err := app.New(cfg, log, app.Deps{DB: database, Photos: store}).Run(ctx); err != nil {
		log.Error("server failed", slog.Any("err", err))
		return 1
	}
	return 0
}

func checkDatabaseVersion(ctx context.Context, database *db.DB) error {
	m, err := migrate.New(database.Pool(), migrations.FS)
	if err != nil {
		return err
	}
	defer m.Close()
	return m.Check(ctx)
}

// migrateCmd runs "goomcafe migrate up|status|down".
func migrateCmd(args []string, stdout, stderr io.Writer) int {
	action := ""
	if len(args) == 1 {
		action = args[0]
	}
	switch action {
	case "up", "status", "down":
	default:
		fmt.Fprintln(stderr, "goomcafe: use \"goomcafe migrate up\", \"goomcafe migrate status\" or \"goomcafe migrate down\"")
		return 2
	}

	// Only the database's settings: migrating needs no other secret.
	cfg, err := config.DatabaseFromEnv()
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: the configuration is not valid:\n%v\n", err)
		return 1
	}
	if action == "down" && cfg.Env == config.EnvProd {
		fmt.Fprintln(stderr, "goomcafe: \"migrate down\" is refused in prod: it deletes what the migration created, data included. To go back, restore the backup.")
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, err := db.Open(ctx, cfg.URL.Reveal(), db.Options{MaxConns: 2})
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: cannot use the database: %v\n", err)
		return 1
	}
	defer database.Close()
	m, err := migrate.New(database.Pool(), migrations.FS)
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}
	defer m.Close()

	switch action {
	case "up":
		steps, err := m.Up(ctx)
		for _, s := range steps {
			fmt.Fprintf(stdout, "applied  %s (%s)\n", s.Name, s.Duration.Round(time.Millisecond))
		}
		if err != nil {
			fmt.Fprintf(stderr, "goomcafe: %v\n", err)
			return 1
		}
		if len(steps) == 0 {
			fmt.Fprintln(stdout, "nothing to apply")
		}
	case "down":
		step, undone, err := m.Down(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "goomcafe: %v\n", err)
			return 1
		}
		if undone {
			fmt.Fprintf(stdout, "undone   %s (%s)\n", step.Name, step.Duration.Round(time.Millisecond))
		} else {
			fmt.Fprintln(stdout, "nothing to undo")
		}
	case "status":
		states, err := m.Status(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "goomcafe: %v\n", err)
			return 1
		}
		for _, s := range states {
			when := "pending"
			if s.Applied {
				when = "applied " + s.AppliedAt.Format("2006-01-02 15:04 UTC")
			}
			fmt.Fprintf(stdout, "%-28s %s\n", when, s.Name)
		}
	}

	version, err := m.Version(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "the database is at version %d; this program needs version %d\n", version, m.Latest())
	return 0
}

// healthcheck asks the server on this machine for /healthz. The Docker image
// has no shell and no curl, so the program checks itself.
func healthcheck(stdout, stderr io.Writer) int {
	cfg, err := config.FromEnv()
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: the configuration is not valid:\n%v\n", err)
		return 1
	}
	host, port, err := net.SplitHostPort(cfg.HTTPAddr)
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: %v\n", err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}

	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		fmt.Fprintf(stderr, "goomcafe: not alive: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "goomcafe: not alive: status %d\n", resp.StatusCode)
		return 1
	}
	fmt.Fprintln(stdout, "alive")
	return 0
}
