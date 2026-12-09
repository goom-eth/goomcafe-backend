// Package dbtest gives a test a PostgreSQL database of its own.
//
//	func TestSomething(t *testing.T) {
//	    database := dbtest.New(t) // every migration applied, no rows
//	    …
//	}
//
// Each test gets a separate database, so tests can run in parallel and never
// see each other's rows. It is quick: the migrations run once into a template
// database, and every test database is a copy of it.
//
// The tests use the PostgreSQL of server/compose.yaml ("docker compose up
// -d"). Set GOOMCAFE_TEST_DATABASE_URL to use another one; its user must be
// allowed to create databases.
//
// When no PostgreSQL answers, the test is skipped on a developer's machine
// and fails in CI, where a skipped test would hide a missing database.
package dbtest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/migrate"
	"goomcafe.et/server/migrations"
)

// URLVar names the variable that points the tests at a PostgreSQL server.
const URLVar = "GOOMCAFE_TEST_DATABASE_URL"

// DefaultURL is the database of server/compose.yaml.
const DefaultURL = "postgres://goomcafe:goomcafe@127.0.0.1:5432/goomcafe?sslmode=disable"

// Every database made here has the time it was made at the end of its name,
// so that a later run can tell what was left behind from what is in use.
const (
	templatePrefix = "goomcafe_tpl_"  // + the migrations' hash + "_" + the time
	buildingPrefix = "goomcafe_tplb_" // a template that is still being made
	testPrefix     = "goomcafe_t_"    // + the time + "_" + random letters
	// A test database older than this was left behind by a run that
	// crashed. The next run removes it.
	staleAfter = time.Hour
	// A template of other migrations (an older version of the schema, or
	// another branch) is removed when it is this old. If it is still wanted,
	// the run that wants it makes it again.
	templateStaleAfter = 7 * 24 * time.Hour
	// Any number, as long as every test process uses the same one.
	advisoryLockKey = 7362541
	setupTimeout    = 2 * time.Minute
)

// New returns a database of its own for this test, with every migration
// applied and no rows. It is closed and dropped when the test ends.
func New(t testing.TB) *db.DB {
	t.Helper()
	return open(t, NewURL(t))
}

// NewURL is New for a test that needs the address instead of the pool, such
// as a test of the program's own commands.
func NewURL(t testing.TB) string {
	t.Helper()
	tpl := template(t)
	return create(t, tpl)
}

// NewEmpty returns a database of its own with no tables at all, for the
// tests of the migrations themselves.
func NewEmpty(t testing.TB) *db.DB {
	t.Helper()
	return open(t, NewEmptyURL(t))
}

// NewEmptyURL is NewEmpty for a test that needs the address.
func NewEmptyURL(t testing.TB) string {
	t.Helper()
	return create(t, "")
}

func open(t testing.TB, testURL string) *db.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	database, err := db.Open(ctx, testURL, db.Options{MaxConns: 4})
	if err != nil {
		t.Fatalf("dbtest: open the test database: %v", err)
	}
	// Cleanups run last-in first-out: the pool closes before create's
	// cleanup drops the database.
	t.Cleanup(database.Close)
	return database
}

// baseURL returns the address of the PostgreSQL server the tests use.
func baseURL() (address string, explicit bool) {
	if v := strings.TrimSpace(os.Getenv(URLVar)); v != "" {
		return v, true
	}
	return DefaultURL, false
}

// admin connects to the server itself, to create and drop databases. When
// nothing answers it skips the test, or fails it where skipping would hide
// the problem.
func admin(t testing.TB, ctx context.Context) *pgx.Conn {
	t.Helper()
	address, explicit := baseURL()
	conn, err := pgx.Connect(ctx, address)
	if err == nil {
		return conn
	}
	// The error can repeat the address; say only where to look.
	if explicit {
		t.Fatalf("dbtest: no PostgreSQL answers at the address in %s", URLVar)
	}
	if os.Getenv("CI") != "" {
		t.Fatalf("dbtest: no PostgreSQL answers at 127.0.0.1:5432, and this is CI: start one, or set %s", URLVar)
	}
	t.Skipf("dbtest: no PostgreSQL answers at 127.0.0.1:5432; start it with \"docker compose up -d\" in server/, or set %s", URLVar)
	return nil
}

var (
	templateOnce sync.Once
	templateName string
	templateErr  error
)

// template makes sure the template database for the current migrations
// exists, once per test process, and returns its name.
func template(t testing.TB) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()

	// Connect first, outside the Once: a skip must not be remembered as the
	// template's result.
	conn := admin(t, ctx)
	defer conn.Close(context.Background())

	templateOnce.Do(func() { templateName, templateErr = ensureTemplate(ctx, conn) })
	if templateErr != nil {
		t.Fatalf("dbtest: prepare the template database: %v", templateErr)
	}
	return templateName
}

func ensureTemplate(ctx context.Context, conn *pgx.Conn) (string, error) {
	hash, err := migrationsHash()
	if err != nil {
		return "", err
	}
	mine := templatePrefix + hash + "_"
	building := buildingPrefix + hash

	// Several test processes start at once ("go test ./..."). One builds the
	// template; the others wait here and then find it.
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", advisoryLockKey); err != nil {
		return "", fmt.Errorf("take the lock: %w", err)
	}
	defer conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", advisoryLockKey) //nolint:errcheck

	dropStale(ctx, conn, mine)

	var existing []string
	rows, err := conn.Query(ctx, "SELECT datname FROM pg_database WHERE starts_with(datname, $1) ORDER BY datname DESC", mine)
	if err != nil {
		return "", err
	}
	if existing, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return "", err
	}
	if len(existing) > 0 {
		return existing[0], nil
	}

	// Build under another name and rename at the end, so that a run that
	// crashes half-way never leaves a half-made template behind.
	name := mine + strconv.FormatInt(time.Now().Unix(), 10)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+quote(building)); err != nil {
		return "", fmt.Errorf("create the template: %w", err)
	}
	if err := migrateUp(ctx, withDatabase(building)); err != nil {
		_ = dropDatabase(ctx, conn, building)
		return "", err
	}
	if _, err := conn.Exec(ctx, "ALTER DATABASE "+quote(building)+" RENAME TO "+quote(name)); err != nil {
		return "", fmt.Errorf("name the template: %w", err)
	}
	return name, nil
}

func migrateUp(ctx context.Context, address string) error {
	database, err := db.Open(ctx, address, db.Options{MaxConns: 2})
	if err != nil {
		return err
	}
	defer database.Close()
	m, err := migrate.New(database.Pool(), migrations.FS)
	if err != nil {
		return err
	}
	defer m.Close()
	_, err = m.Up(ctx)
	return err
}

// create makes a new database, as a copy of the template or empty, and
// returns its address. The database is dropped when the test ends.
func create(t testing.TB, tpl string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), setupTimeout)
	defer cancel()
	conn := admin(t, ctx)
	defer conn.Close(context.Background())

	// The time is in the name so that a later run can tell a database that
	// was left behind from one still in use.
	name := testPrefix + strconv.FormatInt(time.Now().Unix(), 10) + "_" + randomHex(6)
	stmt := "CREATE DATABASE " + quote(name)
	if tpl != "" {
		stmt += " TEMPLATE " + quote(tpl)
	}
	if _, err := conn.Exec(ctx, stmt); err != nil {
		t.Fatalf("dbtest: create a test database: %v", err)
	}

	t.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		address, _ := baseURL()
		c, err := pgx.Connect(cctx, address)
		if err != nil {
			return // the next run removes it as stale
		}
		defer c.Close(context.Background())
		_ = dropDatabase(cctx, c, name)
	})
	return withDatabase(name)
}

// dropStale removes what earlier runs left behind: test databases of a run
// that crashed, half-made templates, and old templates of other migrations.
// The caller holds the lock, and mine is the prefix of its own template.
// Failures are ignored: this is housekeeping.
func dropStale(ctx context.Context, conn *pgx.Conn, mine string) {
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database
		WHERE starts_with(datname, $1) OR starts_with(datname, $2) OR starts_with(datname, $3)`,
		testPrefix, templatePrefix, buildingPrefix)
	if err != nil {
		return
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	now := time.Now()
	olderThan := func(stamp string, age time.Duration) bool {
		made, err := strconv.ParseInt(stamp, 10, 64)
		return err == nil && made < now.Add(-age).Unix()
	}
	for _, name := range names {
		stale := false
		switch {
		case strings.HasPrefix(name, buildingPrefix):
			// Templates are only built under the lock, which this run holds:
			// nobody is building this one any more.
			stale = true
		case strings.HasPrefix(name, mine):
			// The template this run is about to use.
		case strings.HasPrefix(name, templatePrefix):
			stale = olderThan(name[strings.LastIndex(name, "_")+1:], templateStaleAfter)
		case strings.HasPrefix(name, testPrefix):
			stamp, _, _ := strings.Cut(strings.TrimPrefix(name, testPrefix), "_")
			stale = olderThan(stamp, staleAfter)
		}
		if stale {
			_ = dropDatabase(ctx, conn, name)
		}
	}
}

func dropDatabase(ctx context.Context, conn *pgx.Conn, name string) error {
	// FORCE ends any session still connected to it.
	if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+quote(name)+" WITH (FORCE)"); err != nil {
		return fmt.Errorf("drop database %s: %w", name, err)
	}
	return nil
}

// migrationsHash names the template after the migrations' exact contents: a
// changed migration gets a new template.
func migrationsHash() (string, error) {
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		return "", err
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		body, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", name, len(body))
		h.Write(body)
	}
	return hex.EncodeToString(h.Sum(nil))[:16], nil
}

// withDatabase returns the tests' server address with another database name.
func withDatabase(name string) string {
	address, _ := baseURL()
	u, err := url.Parse(address)
	if err != nil {
		// admin has already connected with this address, so it parses.
		panic("dbtest: the test database address does not parse")
	}
	u.Path = "/" + name
	return u.String()
}

func quote(name string) string { return pgx.Identifier{name}.Sanitize() }

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
