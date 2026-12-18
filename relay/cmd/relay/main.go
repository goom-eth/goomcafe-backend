// Command relay serves the buzz relay (package buzzrelay).
//
//	relay               serve
//	relay healthcheck   ask a running relay whether it is alive
//
// Settings:
//
//	RELAY_ADDR              where it listens (default :8091)
//	RELAY_SENDER            log (default): a stand-in that sends nothing; or fcm: Google
//	RELAY_GOOGLE_KEY_FILE   for fcm: our Google project's service account key file
//	RELAY_GOOGLE_KEY        or that file's contents, where a host gives settings and not files
//	RELAY_CAFES             the cafes, as JSON: [{"name", "key_sha256", "from": ["203.0.113.5/32"]}]
//	RELAY_TRUSTED_PROXY     the proxy in front, believed in X-Real-IP: "172.29.68.10/32,..."
//
// With no RELAY_CAFES, the relay serves one cafe for development, whose key
// is public (DevKey) and works only from this machine and private networks.
// It refuses to do that with RELAY_SENDER=fcm.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"goomcafe.et/relay/buzzrelay"
)

// DevKey is the development cafe's key: public, in server/.env.example.
const DevKey = "dev-buzz-key-for-this-machine-only"

// devFrom is where the development cafe may send from.
var devFrom = []string{"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stderr))
}

func run(args []string, getenv func(string) string, stderr io.Writer) int {
	addr := getenv("RELAY_ADDR")
	if addr == "" {
		addr = ":8091"
	}
	cmd := "serve"
	if len(args) > 0 {
		cmd = args[0]
	}
	switch cmd {
	case "serve":
		log := slog.New(slog.NewJSONHandler(stderr, nil))
		opts, err := options(getenv, log)
		if err != nil {
			fmt.Fprintf(stderr, "relay: %v\n", err)
			return 2
		}
		return serve(addr, opts, log)
	case "healthcheck":
		return healthcheck(addr, stderr)
	default:
		fmt.Fprintf(stderr, "relay: unknown command %q (serve, healthcheck)\n", cmd)
		return 2
	}
}

// options reads the settings.
func options(getenv func(string) string, log *slog.Logger) (buzzrelay.Options, error) {
	opts := buzzrelay.Options{Log: log}
	switch sender := getenv("RELAY_SENDER"); sender {
	case "", "log":
		// For development: a relay that serves cafes this way drops every
		// buzz, so it says so at once, loudly.
		opts.Sender = buzzrelay.LogSender{Log: log}
		log.Warn("WARNING: RELAY_SENDER is not fcm: buzzes are only logged, NOT sent to any phone. Set RELAY_SENDER=fcm and RELAY_GOOGLE_KEY_FILE (or RELAY_GOOGLE_KEY) to send them.",
			slog.String("sender", "log"))
	case "fcm":
		raw, setting, err := googleKey(getenv)
		if err != nil {
			return opts, err
		}
		if opts.Sender, err = buzzrelay.NewFCM(raw); err != nil {
			return opts, fmt.Errorf("%s: %w", setting, err)
		}
	default:
		return opts, fmt.Errorf("RELAY_SENDER: %q is not log or fcm", sender)
	}

	if raw := getenv("RELAY_CAFES"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &opts.Cafes); err != nil {
			return opts, fmt.Errorf("RELAY_CAFES: %w", err)
		}
	} else {
		if _, real := opts.Sender.(*buzzrelay.FCM); real {
			return opts, errors.New("RELAY_CAFES: is required with RELAY_SENDER=fcm")
		}
		dev := buzzrelay.Cafe{Name: "dev", KeySHA256: buzzrelay.KeySHA256(DevKey)}
		for _, p := range devFrom {
			dev.From = append(dev.From, netip.MustParsePrefix(p))
		}
		opts.Cafes = []buzzrelay.Cafe{dev}
		log.Warn("no RELAY_CAFES: serving the development cafe, whose key is public")
	}

	if raw := getenv("RELAY_TRUSTED_PROXY"); raw != "" {
		for p := range strings.SplitSeq(raw, ",") {
			prefix, err := netip.ParsePrefix(strings.TrimSpace(p))
			if err != nil {
				return opts, fmt.Errorf("RELAY_TRUSTED_PROXY: %w", err)
			}
			opts.TrustedProxies = append(opts.TrustedProxies, prefix)
		}
	}
	return opts, nil
}

// googleKey reads our Google project's service account key, from its file
// (RELAY_GOOGLE_KEY_FILE) or, where a host gives settings and not files, from
// its contents (RELAY_GOOGLE_KEY). One of them, never both: two keys would
// leave it unclear which one sends. It returns the setting it read, for the
// errors, which never hold the key.
func googleKey(getenv func(string) string) ([]byte, string, error) {
	file, inline := getenv("RELAY_GOOGLE_KEY_FILE"), getenv("RELAY_GOOGLE_KEY")
	switch {
	case file != "" && inline != "":
		return nil, "", errors.New("RELAY_GOOGLE_KEY_FILE and RELAY_GOOGLE_KEY are both set: keep one")
	case inline != "":
		return []byte(inline), "RELAY_GOOGLE_KEY", nil
	case file != "":
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil, "", fmt.Errorf("RELAY_GOOGLE_KEY_FILE: %w", err)
		}
		return raw, "RELAY_GOOGLE_KEY_FILE", nil
	}
	return nil, "", errors.New("RELAY_GOOGLE_KEY_FILE or RELAY_GOOGLE_KEY: one is required with RELAY_SENDER=fcm")
}

func serve(addr string, opts buzzrelay.Options, log *slog.Logger) int {
	relay, err := buzzrelay.New(opts)
	if err != nil {
		log.Error("cannot start", "err", err)
		return 2
	}
	srv := &http.Server{Addr: addr, Handler: relay, ReadHeaderTimeout: 5 * time.Second}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errs := make(chan error, 1)
	go func() { errs <- srv.ListenAndServe() }()
	log.Info("the buzz relay is listening", "addr", addr, "cafes", len(opts.Cafes))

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

// healthcheck asks the relay on this machine whether it is alive, for
// Docker's HEALTHCHECK: the image has no curl.
func healthcheck(addr string, stderr io.Writer) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintf(stderr, "relay: %q is not an address\n", addr)
		return 1
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		fmt.Fprintf(stderr, "relay: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "relay: /healthz answered %d\n", resp.StatusCode)
		return 1
	}
	return 0
}
