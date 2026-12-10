// Command fake-goomverify serves the fake Goom Verify partner API (package
// fakegv) for building and testing Goom Cafe without real bank receipts.
//
//	fake-goomverify               serve
//	fake-goomverify healthcheck   ask a running fake whether it is alive
//
// Settings:
//
//	FAKEGV_ADDR   where it listens (default :8090)
//	FAKEGV_KEY    the partner key it accepts (default "fake-partner-key")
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

	"goomcafe.et/fake-goomverify/fakegv"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	addr := os.Getenv("FAKEGV_ADDR")
	if addr == "" {
		addr = ":8090"
	}
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		return serve(addr, os.Getenv("FAKEGV_KEY"), stderr)
	case "healthcheck":
		return healthcheck(addr, stderr)
	default:
		fmt.Fprintf(stderr, "fake-goomverify: unknown command %q (serve, healthcheck)\n", cmd)
		return 2
	}
}

func serve(addr, key string, stderr io.Writer) int {
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	fake := fakegv.New(fakegv.Options{Key: key})

	// One line per request: the method, the path and the status. Never the
	// body: it holds receipt numbers.
	logged := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &status{ResponseWriter: w, code: http.StatusOK}
		fake.ServeHTTP(rec, r)
		log.Info("request", "method", r.Method, "path", r.URL.Path, "status", rec.code)
	})
	srv := &http.Server{Addr: addr, Handler: logged, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errs := make(chan error, 1)
	go func() { errs <- srv.ListenAndServe() }()
	log.Info("the fake Goom Verify is listening", "addr", addr)

	select {
	case err := <-errs:
		log.Error("cannot listen", "err", err)
		return 1
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		log.Error("stopping", "err", err)
		return 1
	}
	return 0
}

type status struct {
	http.ResponseWriter
	code int
}

func (s *status) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}

func healthcheck(addr string, stderr io.Writer) int {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintf(stderr, "fake-goomverify: FAKEGV_ADDR %q: %v\n", addr, err)
		return 1
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		fmt.Fprintf(stderr, "fake-goomverify: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "fake-goomverify: /healthz answered %d\n", resp.StatusCode)
		return 1
	}
	return 0
}
