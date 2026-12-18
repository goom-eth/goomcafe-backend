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
	"math"
	"net"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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

// DevAuthKey signs tokens on a developer's machine only. It is public, so a
// token signed with it proves nothing anywhere else.
const DevAuthKey = "dev-only-signing-key-do-not-use-outside-dev"

// DevPublicURL is the server's own address on a developer's machine.
const DevPublicURL = "http://localhost:8080"

// DevDataDir is the server's data folder on a developer's machine: "data" in
// the folder the server is started from.
const DevDataDir = "data"

// DevSecretKey seals the stored keys on a developer's machine only. It is
// public, so what it seals is not secret anywhere else.
const DevSecretKey = "dev-only-secret-key-do-not-use-outside-dev"

// MinAuthKeyLen is the shortest signing key accepted.
const MinAuthKeyLen = 32

// MinSecretKeyLen is the shortest key accepted for sealing the stored keys.
const MinSecretKeyLen = 32

// Config is every setting of the server.
//
// A secret has the type logx.Secret, so that it cannot be printed, and is
// left out of LogValue.
type Config struct {
	Env      Env
	HTTPAddr string
	// PublicURL is the cafe's own address, as guests' phones reach it: the
	// start of the address that every table's sticker opens. A scheme and a
	// name, with no "/" at the end: https://entoto.goomcafe.et.
	PublicURL string
	// TrustedProxies are where Caddy is: the only senders believed when they
	// name the client's address (in X-Real-IP). The limits per address need
	// it; behind Caddy without it, every client would share Caddy's address.
	TrustedProxies []netip.Prefix
	// DataDir is the folder of the files the server keeps: the menu's
	// photos. It must outlive the server: in Docker, a volume.
	DataDir         string
	LogLevel        slog.Level
	LogFormat       logx.Format
	RequestTimeout  time.Duration
	ShutdownTimeout time.Duration

	// DatabaseURL is the PostgreSQL address, password included: a secret.
	DatabaseURL logx.Secret
	// DBMaxConns is the largest number of database connections kept open.
	DBMaxConns int

	// AuthKey signs the login tokens: a secret. Whoever has it can log in
	// as anyone, and changing it logs everyone out.
	AuthKey logx.Secret
	// AuthTokenTTL is how long a staff pages' login (owner, managers) lasts
	// by itself.
	AuthTokenTTL time.Duration
	// WaiterTokenTTL is how long a waiter app's login lasts by itself.
	WaiterTokenTTL time.Duration

	// SecretKey seals the keys stored in the database: the cafe's keys at
	// Goom Verify and at the buzz relay (package keys). Changing it makes
	// them unreadable: store them again with "goomcafe keys set".
	SecretKey logx.Secret

	// BuzzURL is the buzz relay's address. Empty, buzzes are off; the
	// waiters' settings and phones' tokens are still kept. The cafe's key
	// there is stored with "goomcafe keys set buzz".
	BuzzURL string

	// GoomVerifyURL is Goom Verify's address, before /partner/v1. Empty,
	// payment checks are off: there are no bank tiles, and the accounts are
	// kept but not sent. The cafe's partner key there is stored with
	// "goomcafe keys set goomverify".
	GoomVerifyURL string

	// AppRelease is the newest waiter app as posted in the cafe's Telegram
	// channel (APP_VERSION, APP_BUILD, APP_NOTES, APP_CHANNEL_URL). The
	// zero value, when none of them is set, is no such post.
	AppRelease AppRelease
}

// AppRelease is a build of the waiter app posted in the cafe's Telegram
// channel: the phones offer it, and open the post to get it.
type AppRelease struct {
	Version string
	Build   int
	Notes   string
	// ChannelURL is the post: https://t.me/<channel>/<post>, or a private
	// channel's https://t.me/c/<id>/<post>.
	ChannelURL string
}

// Keys lists every variable Load reads, without the prefix.
func Keys() []string {
	return []string{
		"ENV",
		"HTTP_ADDR",
		"PUBLIC_URL",
		"TRUSTED_PROXY",
		"DATA_DIR",
		"LOG_LEVEL",
		"LOG_FORMAT",
		"REQUEST_TIMEOUT",
		"SHUTDOWN_TIMEOUT",
		"DATABASE_URL",
		"DB_MAX_CONNS",
		"AUTH_KEY",
		"AUTH_TOKEN_TTL",
		"WAITER_TOKEN_TTL",
		"SECRET_KEY",
		"BUZZ_URL",
		"GOOMVERIFY_URL",
		"APP_VERSION",
		"APP_BUILD",
		"APP_NOTES",
		"APP_CHANNEL_URL",
	}
}

// notSettings are variables that start with Prefix and are read by something
// other than the server: the tests and compose.yaml. They are not mistakes.
var notSettings = []string{
	"TEST_DATABASE_URL",
	"TEST_GOOMVERIFY_URL",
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

// Database is the part of the settings that the commands which only touch
// the database need: "migrate" and "setup". They are not given the key that
// signs tokens, because they have no use for it.
type Database struct {
	Env Env
	// URL is the PostgreSQL address, password included: a secret.
	URL logx.Secret
}

// DatabaseFromEnv is FromEnv for a command that only touches the database.
func DatabaseFromEnv() (Database, error) {
	if err := LoadDotEnv(".env"); err != nil {
		return Database{}, err
	}
	return LoadDatabase(os.LookupEnv)
}

// LoadDatabase reads and checks only ENV and DATABASE_URL.
func LoadDatabase(lookup LookupFunc) (Database, error) {
	r := reader{lookup: lookup}
	env, address := r.database()
	if err := r.err(); err != nil {
		return Database{}, err
	}
	return Database{Env: env, URL: logx.Secret(address)}, nil
}

// Secrets is the part of the settings that "goomcafe keys" needs: the
// database, and the key that seals what is stored there.
type Secrets struct {
	Database
	SecretKey logx.Secret
}

// SecretsFromEnv is FromEnv for "goomcafe keys".
func SecretsFromEnv() (Secrets, error) {
	if err := LoadDotEnv(".env"); err != nil {
		return Secrets{}, err
	}
	return LoadSecrets(os.LookupEnv)
}

// LoadSecrets reads and checks only ENV, DATABASE_URL and SECRET_KEY.
func LoadSecrets(lookup LookupFunc) (Secrets, error) {
	r := reader{lookup: lookup}
	env, address := r.database()
	key := r.secretKey(env)
	if err := r.err(); err != nil {
		return Secrets{}, err
	}
	return Secrets{Database: Database{Env: env, URL: logx.Secret(address)}, SecretKey: logx.Secret(key)}, nil
}

// secretKey reads the key that seals the stored keys. Like the database, it
// has a default in dev only: a public one.
func (r *reader) secretKey(env Env) string {
	def := ""
	if env == EnvDev {
		def = DevSecretKey
	}
	return r.secret("SECRET_KEY", def, MinSecretKeyLen)
}

// database reads where the program runs and which database it uses.
func (r *reader) database() (Env, string) {
	env := Env(r.oneOf("ENV", string(EnvDev), string(EnvDev), string(EnvTest), string(EnvProd)))
	// Only a developer's machine has a default database. Anywhere else a
	// forgotten setting must stop the program, not point it at the wrong one.
	def := ""
	if env == EnvDev {
		def = DevDatabaseURL
	}
	return env, r.postgresURL("DATABASE_URL", def)
}

// Load reads and checks the settings. The error lists every problem.
func Load(lookup LookupFunc) (Config, error) {
	r := reader{lookup: lookup}
	env, databaseURL := r.database()

	cfg := Config{
		Env:             env,
		DatabaseURL:     logx.Secret(databaseURL),
		HTTPAddr:        r.addr("HTTP_ADDR", ":8080"),
		RequestTimeout:  r.duration("REQUEST_TIMEOUT", 30*time.Second, time.Second, 5*time.Minute),
		ShutdownTimeout: r.duration("SHUTDOWN_TIMEOUT", 20*time.Second, time.Second, 5*time.Minute),
		DBMaxConns:      r.integer("DB_MAX_CONNS", 10, 2, 200),
		// Logins stay until the person signs out (18 December 2026): the waiter
		// app's for 10 years, which is never; the staff pages' for a year, as a
		// browser keeps a cookie at most 400 days (Chrome). Either still ends at
		// once on sign-out, a new PIN or password, a move or a switch-off.
		AuthTokenTTL:   r.duration("AUTH_TOKEN_TTL", 365*24*time.Hour, 5*time.Minute, 400*24*time.Hour),
		WaiterTokenTTL: r.duration("WAITER_TOKEN_TTL", 3650*24*time.Hour, 5*time.Minute, 3650*24*time.Hour),
	}

	// Like the database, the key that signs tokens has a default in dev
	// only: a public one.
	defaultKey := ""
	if cfg.Env == EnvDev {
		defaultKey = DevAuthKey
	}
	cfg.AuthKey = logx.Secret(r.secret("AUTH_KEY", defaultKey, MinAuthKeyLen))
	cfg.SecretKey = logx.Secret(r.secretKey(cfg.Env))

	// The public address too: a wrong one prints stickers that open nothing.
	defaultURL := ""
	if cfg.Env == EnvDev {
		defaultURL = DevPublicURL
	}
	cfg.PublicURL = r.siteURL("PUBLIC_URL", defaultURL, "https://entoto.goomcafe.et")
	// So is the proxy: forgotten, one client's wrong logins would lock out
	// every client behind Caddy. "none" says that nothing is in front.
	cfg.TrustedProxies = r.proxies("TRUSTED_PROXY", cfg.Env != EnvDev)
	// And the data folder: in a container, a folder that is not a volume
	// loses every photo with the next version of the program.
	defaultDir := ""
	if cfg.Env == EnvDev {
		defaultDir = DevDataDir
	}
	cfg.DataDir = r.folder("DATA_DIR", defaultDir)

	// The cafe's keys go to these two with every request: in prod, never in
	// the clear. Dev and test may use plain http on their own network.
	if _, ok := r.get("BUZZ_URL"); ok {
		cfg.BuzzURL = r.keyedURL("BUZZ_URL", "https://buzz.goomcafe.et", cfg.Env)
	}
	if _, ok := r.get("GOOMVERIFY_URL"); ok {
		cfg.GoomVerifyURL = r.keyedURL("GOOMVERIFY_URL", "https://api.goomverify.et", cfg.Env)
	}
	cfg.AppRelease = r.appRelease()
	// The buzz key was a setting until phase 4. Still set, it would be
	// ignored while buzzes fail for want of a stored key.
	if _, ok := r.get("BUZZ_KEY"); ok {
		r.fail("BUZZ_KEY", errors.New(`is no longer a setting: store the key with "goomcafe keys set buzz", then remove it`))
	}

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

	if err := r.err(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// LogValue is what the log shows for a Config: the safe settings only.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("env", string(c.Env)),
		slog.String("http_addr", c.HTTPAddr),
		slog.String("public_url", c.PublicURL),
		slog.String("trusted_proxy", proxiesText(c.TrustedProxies)),
		slog.String("data_dir", c.DataDir),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("log_format", string(c.LogFormat)),
		slog.Duration("request_timeout", c.RequestTimeout),
		slog.Duration("shutdown_timeout", c.ShutdownTimeout),
		slog.Int("db_max_conns", c.DBMaxConns),
		slog.Duration("auth_token_ttl", c.AuthTokenTTL),
		slog.Duration("waiter_token_ttl", c.WaiterTokenTTL),
		slog.String("buzz_url", c.BuzzURL),
		slog.String("goomverify_url", c.GoomVerifyURL),
		slog.Int("app_build", c.AppRelease.Build),
		slog.String("app_channel_url", c.AppRelease.ChannelURL),
	)
}

// telegramLink is a post in a Telegram channel: t.me/<channel>/<post>, or a
// private channel's t.me/c/<id>/<post>. The waiter app opens nothing else
// but its own server for an update.
var telegramLink = regexp.MustCompile(`^https://(t\.me|telegram\.me)/[A-Za-z0-9_]{1,64}(/[0-9]{1,20}){1,2}$`)

// appVersion is a version as the build names it, such as 1.1.0.
var appVersion = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,31}$`)

// maxAppNotes is the most characters of what is new, as the app shows it.
const maxAppNotes = 500

// appRelease reads the build posted in the cafe's Telegram channel. The
// version, the build and the post come together, or not at all; the notes
// are optional, but only with them.
func (r *reader) appRelease() AppRelease {
	_, hasVersion := r.get("APP_VERSION")
	_, hasBuild := r.get("APP_BUILD")
	_, hasURL := r.get("APP_CHANNEL_URL")
	notes, hasNotes := r.get("APP_NOTES")
	if !hasVersion && !hasBuild && !hasURL && !hasNotes {
		return AppRelease{}
	}
	var out AppRelease
	for _, s := range []struct {
		key string
		has bool
	}{{"APP_VERSION", hasVersion}, {"APP_BUILD", hasBuild}, {"APP_CHANNEL_URL", hasURL}} {
		if !s.has {
			r.fail(s.key, errors.New("is required with the other APP_ settings: the version, the build and the channel's post go together"))
		}
	}
	if v, ok := r.get("APP_VERSION"); ok {
		if !appVersion.MatchString(v) {
			r.fail("APP_VERSION", fmt.Errorf("%q is not a version such as 1.1.0", v))
		}
		out.Version = v
	}
	if hasBuild {
		out.Build = r.integer("APP_BUILD", 0, 1, math.MaxInt32)
	}
	if v, ok := r.get("APP_CHANNEL_URL"); ok {
		if !telegramLink.MatchString(v) {
			r.fail("APP_CHANNEL_URL", fmt.Errorf("%q is not a Telegram post such as https://t.me/goomcafe/12", v))
		}
		out.ChannelURL = v
	}
	if utf8.RuneCountInString(notes) > maxAppNotes {
		r.fail("APP_NOTES", fmt.Errorf("is longer than %d characters", maxAppNotes))
	}
	out.Notes = notes
	return out
}

// proxiesText is the proxies as the setting writes them: "none" for none.
func proxiesText(list []netip.Prefix) string {
	if len(list) == 0 {
		return "none"
	}
	parts := make([]string, len(list))
	for i, p := range list {
		parts[i] = p.String()
	}
	return strings.Join(parts, ",")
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
// err returns every problem found so far, as one error.
func (r *reader) err() error {
	if len(r.errs) > 0 {
		return errors.Join(r.errs...)
	}
	return nil
}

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

// secret reads a secret of at least minLen characters. No message repeats
// it, not even in part.
func (r *reader) secret(key, def string, minLen int) string {
	v, ok := r.get(key)
	if !ok {
		if def == "" {
			r.fail(key, fmt.Errorf("is required outside dev; make one with: openssl rand -base64 48"))
		}
		return def
	}
	if len(v) < minLen {
		r.fail(key, fmt.Errorf("is too short: it needs at least %d characters", minLen))
		return def
	}
	return v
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

// siteURL reads the address of a site: http or https and a name, with
// nothing after it, such as shape. It is returned without a "/" at the end.
func (r *reader) siteURL(key, def, shape string) string {
	v, ok := r.get(key)
	if !ok {
		if def == "" {
			r.fail(key, fmt.Errorf("is required outside dev; it looks like %s", shape))
		}
		return def
	}
	u, err := url.Parse(v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		r.fail(key, fmt.Errorf("%q is not an address such as %s, with nothing after the name", v, shape))
		return def
	}
	return u.Scheme + "://" + u.Host
}

// keyedURL reads the address of a service the cafe sends its key to, as
// siteURL. In prod it must be https: plain http would send the key in the
// clear.
func (r *reader) keyedURL(key, shape string, env Env) string {
	v := r.siteURL(key, "", shape)
	if env == EnvProd && strings.HasPrefix(v, "http://") {
		r.fail(key, fmt.Errorf("%q is plain http: in prod it must be https, or the cafe's key would be sent in the clear", v))
		return ""
	}
	return v
}

// folder reads the path of a folder. Whether the folder can be used is
// checked when the server opens it.
func (r *reader) folder(key, def string) string {
	v, ok := r.get(key)
	if !ok && def == "" {
		r.fail(key, fmt.Errorf("is required outside dev; it looks like /data"))
	}
	if !ok {
		return def
	}
	return v
}

// proxies reads addresses and ranges, separated by commas:
// "172.29.68.10" or "10.0.0.0/8". "none" is an empty list. Not set is an
// empty list too, unless the setting is required.
func (r *reader) proxies(key string, required bool) []netip.Prefix {
	v, ok := r.get(key)
	if !ok {
		if required {
			r.fail(key, fmt.Errorf(`is required outside dev: Caddy's address, such as 172.29.68.10, or "none" when nothing is in front`))
		}
		return nil
	}
	if v == "none" {
		return nil
	}
	var list []netip.Prefix
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		p, err := netip.ParsePrefix(part)
		if err != nil {
			a, aerr := netip.ParseAddr(part)
			if aerr != nil {
				r.fail(key, fmt.Errorf("%q is not an address or a range such as 172.29.68.10 or 10.0.0.0/8", part))
				return nil
			}
			p = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		list = append(list, p.Masked())
	}
	return list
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
