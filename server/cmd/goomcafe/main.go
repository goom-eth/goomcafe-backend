// Command goomcafe is the Goom Cafe core: one program per cafe that serves
// the API, the open lines, the guest pages, the staff pages and the waiter
// app, and runs the background jobs.
//
//	goomcafe serve         run the server (the default)
//	goomcafe version       print the version
//	goomcafe healthcheck   ask a running server whether it is alive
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
	"goomcafe.et/server/internal/platform/logx"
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
  serve         run the server (the default)
  version       print the version
  healthcheck   ask a running server whether it is alive (exit code 0 = alive)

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

	if err := app.New(cfg, log).Run(ctx); err != nil {
		log.Error("server failed", slog.Any("err", err))
		return 1
	}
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
