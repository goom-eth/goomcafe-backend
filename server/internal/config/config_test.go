package config

import (
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/logx"
)

func env(vars map[string]string) LookupFunc {
	return func(key string) (string, bool) {
		v, ok := vars[key]
		return v, ok
	}
}

func TestDefaults(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Env:             EnvDev,
		HTTPAddr:        ":8080",
		PublicURL:       DevPublicURL,
		DataDir:         DevDataDir,
		LogLevel:        slog.LevelInfo,
		LogFormat:       logx.FormatText,
		RequestTimeout:  30 * time.Second,
		ShutdownTimeout: 20 * time.Second,
		DatabaseURL:     DevDatabaseURL,
		DBMaxConns:      10,
		AuthKey:         DevAuthKey,
		AuthTokenTTL:    365 * 24 * time.Hour,
		WaiterTokenTTL:  3650 * 24 * time.Hour,
		SecretKey:       DevSecretKey,
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("defaults =\n%+v\nwant\n%+v", cfg, want)
	}
}

func TestOverrides(t *testing.T) {
	dataDir := t.TempDir()
	cfg, err := Load(env(map[string]string{
		"GOOMCAFE_ENV":              "prod",
		"GOOMCAFE_HTTP_ADDR":        "127.0.0.1:9090",
		"GOOMCAFE_PUBLIC_URL":       "https://entoto.goomcafe.et/",
		"GOOMCAFE_TRUSTED_PROXY":    "172.29.68.10",
		"GOOMCAFE_DATA_DIR":         dataDir,
		"GOOMCAFE_LOG_LEVEL":        "debug",
		"GOOMCAFE_REQUEST_TIMEOUT":  "45s",
		"GOOMCAFE_SHUTDOWN_TIMEOUT": " 1m ",
		"GOOMCAFE_DATABASE_URL":     "postgresql://cafe:pw@db:5432/cafe",
		"GOOMCAFE_DB_MAX_CONNS":     "25",
		"GOOMCAFE_AUTH_KEY":         "0123456789abcdef0123456789abcdef",
		"GOOMCAFE_AUTH_TOKEN_TTL":   "8h",
		"GOOMCAFE_WAITER_TOKEN_TTL": "48h",
		"GOOMCAFE_SECRET_KEY":       "fedcba9876543210fedcba9876543210",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Env != EnvProd || cfg.HTTPAddr != "127.0.0.1:9090" || cfg.PublicURL != "https://entoto.goomcafe.et" ||
		cfg.DataDir != dataDir || cfg.LogLevel != slog.LevelDebug ||
		cfg.RequestTimeout != 45*time.Second || cfg.ShutdownTimeout != time.Minute ||
		cfg.DatabaseURL.Reveal() != "postgresql://cafe:pw@db:5432/cafe" || cfg.DBMaxConns != 25 ||
		cfg.AuthKey.Reveal() != "0123456789abcdef0123456789abcdef" || cfg.AuthTokenTTL != 8*time.Hour || cfg.WaiterTokenTTL != 48*time.Hour ||
		cfg.SecretKey.Reveal() != "fedcba9876543210fedcba9876543210" {
		t.Errorf("cfg = %+v", cfg)
	}
	if cfg.LogFormat != logx.FormatJSON {
		t.Errorf("LogFormat = %s, want json outside dev", cfg.LogFormat)
	}
	if want := []netip.Prefix{netip.MustParsePrefix("172.29.68.10/32")}; !slices.Equal(cfg.TrustedProxies, want) {
		t.Errorf("TrustedProxies = %v, want %v", cfg.TrustedProxies, want)
	}
	// The safe settings are all in the log, in a form a person reads.
	var buf strings.Builder
	logx.New(&buf, logx.Options{Format: logx.FormatJSON}).Info("settings", slog.Any("config", cfg))
	for _, want := range []string{`"public_url":"https://entoto.goomcafe.et"`, `"trusted_proxy":"172.29.68.10/32"`} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("the log does not hold %s: %s", want, buf.String())
		}
	}
}

func TestLogFormatCanBeChosen(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"GOOMCAFE_ENV":           "prod",
		"GOOMCAFE_LOG_FORMAT":    "text",
		"GOOMCAFE_DATABASE_URL":  "postgres://cafe:pw@db:5432/cafe",
		"GOOMCAFE_AUTH_KEY":      "0123456789abcdef0123456789abcdef",
		"GOOMCAFE_SECRET_KEY":    "fedcba9876543210fedcba9876543210",
		"GOOMCAFE_PUBLIC_URL":    "https://entoto.goomcafe.et",
		"GOOMCAFE_TRUSTED_PROXY": "none",
		"GOOMCAFE_DATA_DIR":      t.TempDir(),
	}))
	if err != nil || cfg.LogFormat != logx.FormatText {
		t.Errorf("LogFormat = %s, %v", cfg.LogFormat, err)
	}
}

func TestEmptyValueMeansDefault(t *testing.T) {
	cfg, err := Load(env(map[string]string{"GOOMCAFE_HTTP_ADDR": "  "}))
	if err != nil || cfg.HTTPAddr != ":8080" {
		t.Errorf("HTTPAddr = %q, %v", cfg.HTTPAddr, err)
	}
}

func TestEveryProblemIsReportedAtOnce(t *testing.T) {
	_, err := Load(env(map[string]string{
		"GOOMCAFE_ENV":              "production",
		"GOOMCAFE_HTTP_ADDR":        "8080",
		"GOOMCAFE_PUBLIC_URL":       "entoto.goomcafe.et",
		"GOOMCAFE_TRUSTED_PROXY":    "caddy",
		"GOOMCAFE_LOG_LEVEL":        "verbose",
		"GOOMCAFE_LOG_FORMAT":       "xml",
		"GOOMCAFE_REQUEST_TIMEOUT":  "soon",
		"GOOMCAFE_SHUTDOWN_TIMEOUT": "2h",
		"GOOMCAFE_DATABASE_URL":     "mysql://cafe:pw@db/cafe",
		"GOOMCAFE_DB_MAX_CONNS":     "plenty",
		"GOOMCAFE_AUTH_KEY":         "short",
		"GOOMCAFE_AUTH_TOKEN_TTL":   "1s",
		"GOOMCAFE_WAITER_TOKEN_TTL": "100000h",
		"GOOMCAFE_SECRET_KEY":       "short",
		"GOOMCAFE_BUZZ_URL":         "buzz.goomcafe.et",
		"GOOMCAFE_GOOMVERIFY_URL":   "api.goomverify.et",
		"GOOMCAFE_APP_VERSION":      "1.2 beta",
		"GOOMCAFE_APP_BUILD":        "seven",
		"GOOMCAFE_APP_NOTES":        strings.Repeat("x", 501),
		"GOOMCAFE_APP_CHANNEL_URL":  "https://example.com/goomcafe/12",
	}))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, key := range Keys() {
		if key == "DATA_DIR" {
			continue // every path is a folder's path; only a missing one is wrong
		}
		if !strings.Contains(err.Error(), Prefix+key) {
			t.Errorf("the error does not mention %s%s:\n%v", Prefix, key, err)
		}
	}
}

// Buzzes need the relay's address; without it, they are off. The cafe's
// key there is stored (package keys): the setting that held it until phase 4
// stops the server, with what to do instead.
func TestBuzzSettings(t *testing.T) {
	cfg, err := Load(env(map[string]string{}))
	if err != nil || cfg.BuzzURL != "" {
		t.Errorf("with no address: %q, %v", cfg.BuzzURL, err)
	}
	cfg, err = Load(env(map[string]string{"GOOMCAFE_BUZZ_URL": "https://buzz.goomcafe.et/"}))
	if err != nil || cfg.BuzzURL != "https://buzz.goomcafe.et" {
		t.Errorf("with the address: %q, %v", cfg.BuzzURL, err)
	}
	const key = "S3CRETKEY-a-buzz-key-of-thirty-two"
	_, err = Load(env(map[string]string{"GOOMCAFE_BUZZ_URL": "https://buzz.goomcafe.et", "GOOMCAFE_BUZZ_KEY": key}))
	if err == nil || !strings.Contains(err.Error(), "goomcafe keys set buzz") || strings.Contains(err.Error(), "S3CRETKEY") {
		t.Errorf("the old setting: err = %v, want it refused with what to do, without the key", err)
	}
}

// Payment checks need Goom Verify's address; without it, they are off.
func TestGoomVerifySettings(t *testing.T) {
	cfg, err := Load(env(map[string]string{}))
	if err != nil || cfg.GoomVerifyURL != "" {
		t.Errorf("with no address: %q, %v", cfg.GoomVerifyURL, err)
	}
	cfg, err = Load(env(map[string]string{"GOOMCAFE_GOOMVERIFY_URL": "https://api.goomverify.et/"}))
	if err != nil || cfg.GoomVerifyURL != "https://api.goomverify.et" {
		t.Errorf("with the address: %q, %v", cfg.GoomVerifyURL, err)
	}
	if _, err := Load(env(map[string]string{"GOOMCAFE_GOOMVERIFY_URL": "api.goomverify.et"})); err == nil {
		t.Error("an address with no scheme loads")
	}
}

// The waiter app posted in the cafe's Telegram channel: none, or a version, a
// build and a Telegram post together, with notes if any.
func TestAppReleaseSettings(t *testing.T) {
	cfg, err := Load(env(map[string]string{}))
	if err != nil || cfg.AppRelease != (AppRelease{}) {
		t.Errorf("with none: %+v, %v", cfg.AppRelease, err)
	}
	full := map[string]string{
		"GOOMCAFE_APP_VERSION": "1.2.0", "GOOMCAFE_APP_BUILD": "7",
		"GOOMCAFE_APP_NOTES": "Pay from the table", "GOOMCAFE_APP_CHANNEL_URL": "https://t.me/goomcafe_entoto/12",
	}
	cfg, err = Load(env(full))
	if want := (AppRelease{Version: "1.2.0", Build: 7, Notes: "Pay from the table", ChannelURL: "https://t.me/goomcafe_entoto/12"}); err != nil || cfg.AppRelease != want {
		t.Errorf("all set: %+v, %v", cfg.AppRelease, err)
	}
	// A private channel's post, and no notes.
	cfg, err = Load(env(map[string]string{"GOOMCAFE_APP_VERSION": "1.2.0", "GOOMCAFE_APP_BUILD": "7", "GOOMCAFE_APP_CHANNEL_URL": "https://t.me/c/1234567890/12"}))
	if err != nil || cfg.AppRelease.ChannelURL != "https://t.me/c/1234567890/12" || cfg.AppRelease.Notes != "" {
		t.Errorf("a private channel's post: %+v, %v", cfg.AppRelease, err)
	}

	for name, change := range map[string]func(map[string]string){
		"no version":                func(m map[string]string) { delete(m, "GOOMCAFE_APP_VERSION") },
		"no build":                  func(m map[string]string) { delete(m, "GOOMCAFE_APP_BUILD") },
		"no post":                   func(m map[string]string) { delete(m, "GOOMCAFE_APP_CHANNEL_URL") },
		"build 0":                   func(m map[string]string) { m["GOOMCAFE_APP_BUILD"] = "0" },
		"a build that is no number": func(m map[string]string) { m["GOOMCAFE_APP_BUILD"] = "seven" },
		"a version with a space":    func(m map[string]string) { m["GOOMCAFE_APP_VERSION"] = "1.2 beta" },
		"plain http":                func(m map[string]string) { m["GOOMCAFE_APP_CHANNEL_URL"] = "http://t.me/goomcafe/12" },
		"another site":              func(m map[string]string) { m["GOOMCAFE_APP_CHANNEL_URL"] = "https://example.com/goomcafe/12" },
		"t.me lookalike":            func(m map[string]string) { m["GOOMCAFE_APP_CHANNEL_URL"] = "https://t.me.example.com/goomcafe/12" },
		"the channel, not a post":   func(m map[string]string) { m["GOOMCAFE_APP_CHANNEL_URL"] = "https://t.me/goomcafe" },
		"a query":                   func(m map[string]string) { m["GOOMCAFE_APP_CHANNEL_URL"] = "https://t.me/goomcafe/12?x=1" },
		"notes too long":            func(m map[string]string) { m["GOOMCAFE_APP_NOTES"] = strings.Repeat("ን", 501) },
	} {
		vars := map[string]string{}
		for k, v := range full {
			vars[k] = v
		}
		change(vars)
		if _, err := Load(env(vars)); err == nil {
			t.Errorf("%s: loads", name)
		}
	}
	// Notes alone are a mistake, not nothing.
	if _, err := Load(env(map[string]string{"GOOMCAFE_APP_NOTES": "What is new"})); err == nil {
		t.Error("notes with no version, build or post load")
	}
}

// The key that seals the stored keys: public in dev, required everywhere
// else, long enough, and never printed.
func TestSecretKey(t *testing.T) {
	const db = "postgres://cafe:pw@db:5432/cafe"
	for _, e := range []string{"test", "prod"} {
		_, err := Load(env(map[string]string{"GOOMCAFE_ENV": e, "GOOMCAFE_DATABASE_URL": db}))
		if err == nil || !strings.Contains(err.Error(), "GOOMCAFE_SECRET_KEY") {
			t.Errorf("env %s with no key: err = %v, want it required", e, err)
		}
	}
	if cfg, err := Load(env(nil)); err != nil || cfg.SecretKey.Reveal() != DevSecretKey {
		t.Errorf("dev: %v, want the public key", err)
	}
	_, err := Load(env(map[string]string{"GOOMCAFE_SECRET_KEY": "S3CRETKEY-too-short"}))
	if err == nil || strings.Contains(err.Error(), "S3CRETKEY") {
		t.Errorf("a short key: err = %v, want it refused without being repeated", err)
	}
	cfg, err := Load(env(map[string]string{"GOOMCAFE_SECRET_KEY": "S3CRETKEY-0123456789abcdef0123456789"}))
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	logx.New(&buf, logx.Options{Format: logx.FormatJSON}).Info("settings", slog.Any("config", cfg))
	if strings.Contains(buf.String(), "S3CRETKEY") || strings.Contains(fmt.Sprint(cfg), "S3CRETKEY") {
		t.Errorf("the settings show the key: %s", buf.String())
	}
}

// "goomcafe keys" reads the database and the secret key, and nothing else.
func TestLoadSecrets(t *testing.T) {
	const address = "postgres://cafe:pw@db:5432/cafe"
	const key = "S3CRETKEY-0123456789abcdef0123456789"
	got, err := LoadSecrets(env(map[string]string{"GOOMCAFE_ENV": "prod", "GOOMCAFE_DATABASE_URL": address, "GOOMCAFE_SECRET_KEY": key}))
	if err != nil || got.Env != EnvProd || got.URL.Reveal() != address || got.SecretKey.Reveal() != key {
		t.Errorf("prod: %v", err)
	}
	// A setting it does not read cannot stop it, however wrong.
	if _, err := LoadSecrets(env(map[string]string{"GOOMCAFE_AUTH_KEY": "short", "GOOMCAFE_BUZZ_KEY": key})); err != nil {
		t.Errorf("settings it does not use stopped it: %v", err)
	}
	_, err = LoadSecrets(env(map[string]string{"GOOMCAFE_ENV": "prod", "GOOMCAFE_DATABASE_URL": address}))
	if err == nil || !strings.Contains(err.Error(), "GOOMCAFE_SECRET_KEY") {
		t.Errorf("prod with no secret key: err = %v", err)
	}
}

func TestBadAddresses(t *testing.T) {
	for _, addr := range []string{"8080", "localhost", ":http", ":70000", ":-1"} {
		if _, err := Load(env(map[string]string{"GOOMCAFE_HTTP_ADDR": addr})); err == nil {
			t.Errorf("address %q should be refused", addr)
		}
	}
	for _, addr := range []string{":0", ":8080", "127.0.0.1:8080", "[::1]:8080"} {
		if _, err := Load(env(map[string]string{"GOOMCAFE_HTTP_ADDR": addr})); err != nil {
			t.Errorf("address %q should be accepted: %v", addr, err)
		}
	}
}

// The public address is printed on every sticker. Outside a developer's
// machine it has no default, and only a scheme and a name are taken.
func TestPublicURL(t *testing.T) {
	for _, e := range []string{"test", "prod"} {
		_, err := Load(env(map[string]string{"GOOMCAFE_ENV": e}))
		if err == nil || !strings.Contains(err.Error(), "GOOMCAFE_PUBLIC_URL") {
			t.Errorf("env %s with no public address: err = %v, want it required", e, err)
		}
	}
	for in, want := range map[string]string{
		"https://entoto.goomcafe.et":  "https://entoto.goomcafe.et",
		"https://entoto.goomcafe.et/": "https://entoto.goomcafe.et",
		"HTTPS://Entoto.goomcafe.et":  "https://Entoto.goomcafe.et",
		"https://localhost:8443":      "https://localhost:8443",
		"http://192.168.1.20:8080":    "http://192.168.1.20:8080",
	} {
		cfg, err := Load(env(map[string]string{"GOOMCAFE_PUBLIC_URL": in}))
		if err != nil || cfg.PublicURL != want {
			t.Errorf("%q: PublicURL = %q, %v; want %q", in, cfg.PublicURL, err, want)
		}
	}
	for _, bad := range []string{
		"entoto.goomcafe.et",
		"ftp://entoto.goomcafe.et",
		"https://",
		"https:entoto.goomcafe.et",
		"https://entoto.goomcafe.et/t",
		"https://entoto.goomcafe.et?x=1",
		"https://entoto.goomcafe.et?",
		"https://entoto.goomcafe.et#top",
		"https://user:pw@entoto.goomcafe.et",
	} {
		if _, err := Load(env(map[string]string{"GOOMCAFE_PUBLIC_URL": bad})); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// The photos must outlive the server: outside a developer's machine, their
// folder is given (in Docker, a volume).
func TestDataDir(t *testing.T) {
	for _, e := range []string{"test", "prod"} {
		_, err := Load(env(map[string]string{"GOOMCAFE_ENV": e}))
		if err == nil || !strings.Contains(err.Error(), "GOOMCAFE_DATA_DIR") {
			t.Errorf("env %s with no data folder: err = %v, want it required", e, err)
		}
	}
}

// Caddy's address is believed when it names the client. Outside a
// developer's machine it must be given, as "none" when nothing is in front.
func TestTrustedProxy(t *testing.T) {
	cfg, err := Load(env(nil))
	if err != nil || cfg.TrustedProxies != nil {
		t.Errorf("dev: TrustedProxies = %v, %v; want none", cfg.TrustedProxies, err)
	}
	for _, e := range []string{"test", "prod"} {
		_, err := Load(env(map[string]string{"GOOMCAFE_ENV": e}))
		if err == nil || !strings.Contains(err.Error(), "GOOMCAFE_TRUSTED_PROXY") {
			t.Errorf("env %s with no proxy: err = %v, want it required", e, err)
		}
	}
	for in, want := range map[string][]netip.Prefix{
		"none":                nil,
		"172.29.68.10":        {netip.MustParsePrefix("172.29.68.10/32")},
		" 10.0.0.0/8 , ::1 ":  {netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("::1/128")},
		"192.168.1.77/24":     {netip.MustParsePrefix("192.168.1.0/24")},
		"::ffff:172.29.68.10": {netip.MustParsePrefix("172.29.68.10/32")},
	} {
		cfg, err := Load(env(map[string]string{"GOOMCAFE_TRUSTED_PROXY": in}))
		if err != nil || !slices.Equal(cfg.TrustedProxies, want) {
			t.Errorf("%q: TrustedProxies = %v, %v; want %v", in, cfg.TrustedProxies, err, want)
		}
	}
	for _, bad := range []string{"caddy", "172.29.68", "10.0.0.0/33", "172.29.68.10,", "all"} {
		if _, err := Load(env(map[string]string{"GOOMCAFE_TRUSTED_PROXY": bad})); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// The database address holds the password. Outside a developer's machine it
// has no default, and a wrong one is refused without being repeated.
func TestDatabaseURL(t *testing.T) {
	for _, e := range []string{"test", "prod"} {
		_, err := Load(env(map[string]string{"GOOMCAFE_ENV": e}))
		if err == nil || !strings.Contains(err.Error(), "GOOMCAFE_DATABASE_URL") {
			t.Errorf("env %s with no database address: err = %v, want it required", e, err)
		}
	}

	for _, bad := range []string{
		"mysql://cafe:S3CRETPW@db:3306/cafe",
		"postgres://cafe:S3CRETPW@/cafe",
		"postgres://cafe:S3CRETPW@db:5432",
		"postgres://cafe:S3CRETPW@db:5432/",
		"cafe:S3CRETPW@db/cafe",
		"postgres://cafe:S3CRETPW@db:54 32/cafe",
		"host=db user=cafe password=S3CRETPW dbname=cafe",
	} {
		_, err := Load(env(map[string]string{"GOOMCAFE_DATABASE_URL": bad}))
		if err == nil {
			t.Errorf("%q should be refused", bad)
			continue
		}
		if strings.Contains(err.Error(), "S3CRETPW") || strings.Contains(err.Error(), "cafe:") {
			t.Errorf("the error repeats the address: %v", err)
		}
	}

	cfg, err := Load(env(map[string]string{"GOOMCAFE_DATABASE_URL": "postgres://cafe:S3CRETPW@db:5432/cafe?sslmode=disable"}))
	if err != nil {
		t.Fatal(err)
	}
	// It must not be printed with the other settings, in any form.
	var buf strings.Builder
	log := logx.New(&buf, logx.Options{Format: logx.FormatJSON})
	log.Info("settings", slog.Any("config", cfg), slog.Any("url", cfg.DatabaseURL))
	if strings.Contains(buf.String(), "S3CRETPW") || strings.Contains(buf.String(), "db:5432") {
		t.Errorf("the log shows the database address: %s", buf.String())
	}
}

// "migrate" and "setup" only touch the database. They must work without the
// key that signs tokens, and must still refuse a missing database address.
func TestLoadDatabase(t *testing.T) {
	const address = "postgres://cafe:S3CRETPW@db:5432/cafe"
	got, err := LoadDatabase(env(map[string]string{"GOOMCAFE_ENV": "prod", "GOOMCAFE_DATABASE_URL": address}))
	if err != nil || got.Env != EnvProd || got.URL.Reveal() != address {
		t.Errorf("prod with only the database address: %+v, %v", got, err)
	}
	// A setting it does not read cannot stop it, however wrong.
	if _, err := LoadDatabase(env(map[string]string{"GOOMCAFE_AUTH_KEY": "short", "GOOMCAFE_HTTP_ADDR": "nonsense"})); err != nil {
		t.Errorf("settings it does not use stopped it: %v", err)
	}
	if got, _ := LoadDatabase(env(nil)); got.Env != EnvDev || got.URL.Reveal() != DevDatabaseURL {
		t.Errorf("defaults = %+v", got)
	}
	for name, vars := range map[string]map[string]string{
		"no address in prod": {"GOOMCAFE_ENV": "prod"},
		"a wrong address":    {"GOOMCAFE_DATABASE_URL": "mysql://cafe:S3CRETPW@db/cafe"},
		"an unknown env":     {"GOOMCAFE_ENV": "production"},
	} {
		_, err := LoadDatabase(env(vars))
		if err == nil || strings.Contains(err.Error(), "S3CRETPW") {
			t.Errorf("%s: err = %v, want it refused without the password", name, err)
		}
	}
}

// The key that signs tokens: public in dev, required everywhere else, long
// enough, and never printed.
func TestAuthKey(t *testing.T) {
	const db = "postgres://cafe:pw@db:5432/cafe"
	for _, e := range []string{"test", "prod"} {
		_, err := Load(env(map[string]string{"GOOMCAFE_ENV": e, "GOOMCAFE_DATABASE_URL": db}))
		if err == nil || !strings.Contains(err.Error(), "GOOMCAFE_AUTH_KEY") {
			t.Errorf("env %s with no key: err = %v, want it required", e, err)
		}
	}

	_, err := Load(env(map[string]string{"GOOMCAFE_AUTH_KEY": "S3CRETKEY-too-short"}))
	if err == nil || strings.Contains(err.Error(), "S3CRETKEY") {
		t.Errorf("a short key: err = %v, want it refused without being repeated", err)
	}

	cfg, err := Load(env(map[string]string{"GOOMCAFE_AUTH_KEY": "S3CRETKEY-0123456789abcdef0123456789"}))
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	log := logx.New(&buf, logx.Options{Format: logx.FormatJSON})
	log.Info("settings", slog.Any("config", cfg), slog.Any("key", cfg.AuthKey))
	if strings.Contains(buf.String(), "S3CRETKEY") {
		t.Errorf("the log shows the key: %s", buf.String())
	}
}

func TestUnknownVars(t *testing.T) {
	got := UnknownVars([]string{
		"PATH=/usr/bin",
		"GOOMCAFE_HTTP_ADDR=:8080",
		"GOOMCAFE_HTTP_ADRR=:9090",
		"GOOMCAFE_LOGLEVEL=debug",
		// Read by the tests and by compose.yaml, not by the server.
		"GOOMCAFE_TEST_DATABASE_URL=postgres://x",
		"GOOMCAFE_DEV_DB_PORT=5433",
	})
	if len(got) != 2 || got[0] != "GOOMCAFE_HTTP_ADRR" || got[1] != "GOOMCAFE_LOGLEVEL" {
		t.Errorf("UnknownVars = %v", got)
	}
}

func TestConfigLogsItsSettings(t *testing.T) {
	cfg, _ := Load(env(nil))
	v := cfg.LogValue()
	if v.Kind() != slog.KindGroup || len(v.Group()) == 0 {
		t.Errorf("LogValue = %v, want a group of settings", v)
	}
}

func TestParseDotEnv(t *testing.T) {
	in := "\ufeff# settings for my machine\r\n" +
		"\n" +
		"GOOMCAFE_HTTP_ADDR=:9090\r\n" +
		"export GOOMCAFE_ENV = dev\n" +
		"GOOMCAFE_LOG_LEVEL=\"debug\"   # quoted\n" +
		"GOOMCAFE_LOG_FORMAT='text'\n" +
		"GOOMCAFE_REQUEST_TIMEOUT=45s # a comment\n" +
		"GOOMCAFE_EMPTY=\n" +
		"GOOMCAFE_HASH=\"a # b\"\n"
	got, err := parseDotEnv(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]string{
		{"GOOMCAFE_HTTP_ADDR", ":9090"},
		{"GOOMCAFE_ENV", "dev"},
		{"GOOMCAFE_LOG_LEVEL", "debug"},
		{"GOOMCAFE_LOG_FORMAT", "text"},
		{"GOOMCAFE_REQUEST_TIMEOUT", "45s"},
		{"GOOMCAFE_EMPTY", ""},
		{"GOOMCAFE_HASH", "a # b"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("line %d: got %v, want %v", i, got[i], want[i])
		}
	}
}

func TestParseDotEnvErrorsNeverRepeatTheLine(t *testing.T) {
	for _, in := range []string{
		"this is not a setting SECRETVALUE",
		"1BAD=SECRETVALUE",
		`GOOMCAFE_X="SECRETVALUE`,
		`GOOMCAFE_X="a" SECRETVALUE`,
	} {
		_, err := parseDotEnv(strings.NewReader(in))
		if err == nil {
			t.Errorf("%q should be refused", in)
			continue
		}
		if strings.Contains(err.Error(), "SECRETVALUE") || !strings.Contains(err.Error(), "line 1") {
			t.Errorf("error %q should name the line and not repeat it", err)
		}
	}
}

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	if err := os.WriteFile(path, []byte("GOOMCAFE_TEST_FROM_FILE=file\nGOOMCAFE_TEST_ALREADY_SET=file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOMCAFE_TEST_ALREADY_SET", "shell")
	t.Setenv("GOOMCAFE_TEST_FROM_FILE", "")
	os.Unsetenv("GOOMCAFE_TEST_FROM_FILE")

	if err := LoadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("GOOMCAFE_TEST_FROM_FILE"); got != "file" {
		t.Errorf("a new variable = %q, want it read from the file", got)
	}
	if got := os.Getenv("GOOMCAFE_TEST_ALREADY_SET"); got != "shell" {
		t.Errorf("a set variable = %q, want the shell's value to win", got)
	}
	if err := LoadDotEnv(filepath.Join(dir, "missing.env")); err != nil {
		t.Errorf("a missing file should be fine: %v", err)
	}
}

// .env.example is the list people copy. It must name every setting, and what
// it suggests must load.
func TestEnvExampleIsComplete(t *testing.T) {
	path := filepath.Join("..", "..", ".env.example")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range Keys() {
		if !strings.Contains(string(raw), Prefix+key+"=") {
			t.Errorf(".env.example does not mention %s%s", Prefix, key)
		}
	}

	// Take the commented suggestions as if someone had uncommented them all.
	uncommented := strings.ReplaceAll(string(raw), "# "+Prefix, Prefix)
	vars, err := parseDotEnv(strings.NewReader(uncommented))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, kv := range vars {
		values[kv[0]] = kv[1]
	}
	if unknown := UnknownVars(asEnviron(values)); len(unknown) > 0 {
		t.Errorf(".env.example names settings the server does not have: %v", unknown)
	}
	if _, err := Load(env(values)); err != nil {
		t.Errorf("the values in .env.example do not load: %v", err)
	}
}

func asEnviron(values map[string]string) []string {
	var out []string
	for k, v := range values {
		out = append(out, k+"="+v)
	}
	return out
}

// In prod the relay and Goom Verify get the cafe's keys, so their addresses
// must be https; dev and test may use plain http on their own network.
func TestTheRelayAndGoomVerifyNeedHTTPSInProd(t *testing.T) {
	prod := func(more map[string]string) map[string]string {
		m := map[string]string{
			"GOOMCAFE_ENV":           "prod",
			"GOOMCAFE_DATABASE_URL":  "postgres://cafe:pw@db:5432/cafe",
			"GOOMCAFE_AUTH_KEY":      "0123456789abcdef0123456789abcdef",
			"GOOMCAFE_SECRET_KEY":    "fedcba9876543210fedcba9876543210",
			"GOOMCAFE_PUBLIC_URL":    "https://entoto.goomcafe.et",
			"GOOMCAFE_TRUSTED_PROXY": "none",
			"GOOMCAFE_DATA_DIR":      t.TempDir(),
		}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	for _, key := range []string{"BUZZ_URL", "GOOMVERIFY_URL"} {
		_, err := Load(env(prod(map[string]string{Prefix + key: "http://relay:8091"})))
		if err == nil || !strings.Contains(err.Error(), Prefix+key) || !strings.Contains(err.Error(), "https") {
			t.Errorf("%s over plain http in prod: err = %v, want it refused", key, err)
		}
		for _, e := range []string{"dev", "test"} {
			m := map[string]string{Prefix + key: "http://relay:8091"}
			if e == "test" {
				m = prod(m)
				m["GOOMCAFE_ENV"] = "test"
			}
			if _, err := Load(env(m)); err != nil {
				t.Errorf("%s over plain http in %s: %v", key, e, err)
			}
		}
	}
	cfg, err := Load(env(prod(map[string]string{
		"GOOMCAFE_BUZZ_URL": "https://buzz.goomcafe.et", "GOOMCAFE_GOOMVERIFY_URL": "https://api.goomverify.et",
	})))
	if err != nil || cfg.BuzzURL != "https://buzz.goomcafe.et" || cfg.GoomVerifyURL != "https://api.goomverify.et" {
		t.Errorf("https in prod: %+v, %v", cfg, err)
	}
}
