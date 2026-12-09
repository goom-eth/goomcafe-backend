// Package config reads the server's settings from environment variables.
//
// Everything is read once, at start, and checked together: a wrong or missing
// value stops the server with a message that lists every problem. Nothing
// else in the server reads the environment.
//
// To add a setting: add a field to Config, read it in Load, add it to the
// list in Keys and to .env.example. A test fails if .env.example is missed.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"goomcafe.et/server/internal/platform/logx"
)

// Prefix starts the name of every variable the server reads.
const Prefix = "GOOMCAFE_"

// Env says where the server runs.
type Env string

const (
	// EnvDev is a developer's machine.
	EnvDev Env = "dev"
	// EnvTest is the shared test server and CI. Fake data only.
	EnvTest Env = "test"
	// EnvProd is a cafe's installation.
	EnvProd Env = "prod"
)

// DevDatabaseURL is the database of server/compose.yaml. It is the default on
// a developer's machine only: its password is public.
const DevDatabaseURL = "postgres://goomcafe:goomcafe@127.0.0.1:5432/goomcafe?sslmode=disable"

// Config is every setting of the server.
//
// When a secret is added (the key that signs tokens, the key that encrypts
// the Goom Verify and buzz keys), give it the type logx.Secret so that it
// cannot be printed, and leave it out of LogValue.
type Config struct {
	Env             Env
	HTTPAddr        string
	LogLevel        slog.Level
	LogFormat       logx.Format
	RequestTimeout  time.Duration
	ShutdownTimeout time.Duration

	// DatabaseURL is the PostgreSQL address, password included: a secret.
	DatabaseURL logx.Secret
	// DBMaxConns is the largest number of database connections kept open.
	DBMaxConns int
}

// Keys lists every variable Load reads, without the prefix.
func Keys() []string {
	return []string{
		"ENV",
		"HTTP_ADDR",
		"LOG_LEVEL",
		"LOG_FORMAT",
		"REQUEST_TIMEOUT",
		"SHUTDOWN_TIMEOUT",
		"DATABASE_URL",
		"DB_MAX_CONNS",
	}
}

// notSettings are variables that start with Prefix and are read by something
// other than the server: the tests and compose.yaml. They are not mistakes.
var notSettings = []string{
	"TEST_DATABASE_URL",
	"DEV_DB_PORT",
}

// LookupFunc returns the value of an environment variable and whether it is
// set. os.LookupEnv is one.
type LookupFunc func(key string) (string, bool)

// FromEnv reads the settings from the process environment. On a developer's
// machine it first reads a .env file from the working directory, if there is
// one; variables that are already set win.
func FromEnv() (Config, error) {
	if err := LoadDotEnv(".env"); err != nil {
		return Config{}, err
	}
	return Load(os.LookupEnv)
}

// Load reads and checks the settings. The error lists every problem.
func Load(lookup LookupFunc) (Config, error) {
	r := reader{lookup: lookup}

	cfg := Config{
		Env:             Env(r.oneOf("ENV", string(EnvDev), string(EnvDev), string(EnvTest), string(EnvProd))),
		HTTPAddr:        r.addr("HTTP_ADDR", ":8080"),
		RequestTimeout:  r.duration("REQUEST_TIMEOUT", 30*time.Second, time.Second, 5*time.Minute),
		ShutdownTimeout: r.duration("SHUTDOWN_TIMEOUT", 20*time.Second, time.Second, 5*time.Minute),
		DBMaxConns:      r.integer("DB_MAX_CONNS", 10, 2, 200),
	}

	// Only a developer's machine has a default database. Anywhere else a
	// forgotten setting must stop the server, not point it at the wrong one.
	defaultDB := ""
	if cfg.Env == EnvDev {
		defaultDB = DevDatabaseURL
	}
	cfg.DatabaseURL = logx.Secret(r.postgresURL("DATABASE_URL", defaultDB))

	cfg.LogLevel = slog.LevelInfo
	if v, ok := r.get("LOG_LEVEL"); ok {
		level, err := logx.ParseLevel(v)
		if err != nil {
			r.fail("LOG_LEVEL", err)
		}
		cfg.LogLevel = level
	}

	// Text is for reading in a terminal; servers log JSON.
	cfg.LogFormat = logx.FormatJSON
	if cfg.Env == EnvDev {
		cfg.LogFormat = logx.FormatText
	}
	if v, ok := r.get("LOG_FORMAT"); ok {
		format, err := logx.ParseFormat(v)
		if err != nil {
			r.fail("LOG_FORMAT", err)
		}
		cfg.LogFormat = format
	}

	if len(r.errs) > 0 {
		return Config{}, errors.Join(r.errs...)
	}
	return cfg, nil
}

// LogValue is what the log shows for a Config: the safe settings only.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("env", string(c.Env)),
		slog.String("http_addr", c.HTTPAddr),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("log_format", string(c.LogFormat)),
		slog.Duration("request_timeout", c.RequestTimeout),
		slog.Duration("shutdown_timeout", c.ShutdownTimeout),
		slog.Int("db_max_conns", c.DBMaxConns),
	)
}

// UnknownVars returns the variables in environ (as from os.Environ) that
// start with Prefix but are not settings of this server. Almost always a
// spelling mistake; the server warns about each one at start.
func UnknownVars(environ []string) []string {
	known := make(map[string]bool, len(Keys())+len(notSettings))
	for _, k := range Keys() {
		known[Prefix+k] = true
	}
	for _, k := range notSettings {
		known[Prefix+k] = true
	}
	var unknown []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, Prefix) && !known[name] {
			unknown = append(unknown, name)
		}
	}
	sort.Strings(unknown)
	return unknown
}

// reader reads variables and collects every problem instead of stopping at
// the first.
type reader struct {
	lookup LookupFunc
	errs   []error
}

// get returns the trimmed value of a variable. An empty value counts as not
// set, so that "GOOMCAFE_X=" in a .env file means "use the default".
func (r *reader) get(key string) (string, bool) {
	v, ok := r.lookup(Prefix + key)
	v = strings.TrimSpace(v)
	return v, ok && v != ""
}

// fail records a problem. Messages for secret settings must not repeat the
// value.
func (r *reader) fail(key string, err error) {
	r.errs = append(r.errs, fmt.Errorf("%s%s: %w", Prefix, key, err))
}

func (r *reader) oneOf(key, def string, allowed ...string) string {
	v, ok := r.get(key)
	if !ok {
		return def
	}
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	r.fail(key, fmt.Errorf("%q is not one of %s", v, strings.Join(allowed, ", ")))
	return def
}

func (r *reader) duration(key string, def, min, max time.Duration) time.Duration {
	v, ok := r.get(key)
	if !ok {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		r.fail(key, fmt.Errorf("%q is not a duration such as 30s or 2m", v))
		return def
	}
	if d < min || d > max {
		r.fail(key, fmt.Errorf("%s is outside %s to %s", d, min, max))
		return def
	}
	return d
}

func (r *reader) integer(key string, def, min, max int) int {
	v, ok := r.get(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		r.fail(key, fmt.Errorf("%q is not a whole number", v))
		return def
	}
	if n < min || n > max {
		r.fail(key, fmt.Errorf("%d is outside %d to %d", n, min, max))
		return def
	}
	return n
}

// postgresURL reads a PostgreSQL address. The value holds a password, so no
// message repeats it, not even in part.
func (r *reader) postgresURL(key, def string) string {
	const shape = "postgres://user:password@host:5432/database"
	v, ok := r.get(key)
	if !ok {
		if def == "" {
			r.fail(key, fmt.Errorf("is required outside dev; it looks like %s", shape))
		}
		return def
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() == "" || strings.Trim(u.Path, "/") == "" {
		r.fail(key, fmt.Errorf("is not a PostgreSQL address; it looks like %s", shape))
		return def
	}
	return v
}

func (r *reader) addr(key, def string) string {
	v, ok := r.get(key)
	if !ok {
		return def
	}
	_, port, err := net.SplitHostPort(v)
	if err != nil {
		r.fail(key, fmt.Errorf("%q is not an address such as :8080 or 127.0.0.1:8080", v))
		return def
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		r.fail(key, fmt.Errorf("%q does not end in a port between 0 and 65535", v))
		return def
	}
	return v
}
