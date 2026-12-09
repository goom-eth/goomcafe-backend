// Package migrate applies the database's migrations with goose, and tells
// whether a database is at the version this program was built for.
//
// The program never migrates by itself. "goomcafe migrate up" does, and
// "goomcafe serve" refuses to start on a database of another version.
package migrate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// Migrator applies and inspects migrations on one database.
type Migrator struct {
	provider *goose.Provider
	sqlDB    *sql.DB
	latest   int64
}

// Step is one migration that was applied or undone.
type Step struct {
	Version  int64
	Name     string // the file name
	Duration time.Duration
}

// State is one migration and whether the database has it.
type State struct {
	Version   int64
	Name      string
	Applied   bool
	AppliedAt time.Time // zero when not applied
}

// VersionError says that a database is not at the version the program needs.
type VersionError struct {
	Database int64 // the database's version
	Program  int64 // the newest migration built into the program
}

func (e *VersionError) Error() string {
	if e.Database < e.Program {
		return fmt.Sprintf("the database is at version %d and this program needs version %d: run \"goomcafe migrate up\"",
			e.Database, e.Program)
	}
	return fmt.Sprintf("the database is at version %d, newer than this program (version %d): install the newer program",
		e.Database, e.Program)
}

// New prepares the migrations in fsys for the pool's database. It reads the
// files and checks them; it does not touch the database yet.
func New(pool *pgxpool.Pool, fsys fs.FS) (*Migrator, error) {
	// Two programs migrating the same database at once wait for each other.
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		return nil, fmt.Errorf("prepare the migration lock: %w", err)
	}

	// goose speaks database/sql. This borrows connections from the pool;
	// closing it leaves the pool open.
	sqlDB := stdlib.OpenDBFromPool(pool)
	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys,
		goose.WithSessionLocker(locker))
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("read the migrations: %w", err)
	}

	m := &Migrator{provider: provider, sqlDB: sqlDB}
	for _, s := range provider.ListSources() {
		m.latest = max(m.latest, s.Version)
	}
	return m, nil
}

// Close releases what New took. The pool stays open.
func (m *Migrator) Close() error { return m.sqlDB.Close() }

// Latest is the version of the newest migration built into the program.
func (m *Migrator) Latest() int64 { return m.latest }

// Version is the version the database is at. A new database is at 0.
func (m *Migrator) Version(ctx context.Context) (int64, error) {
	v, err := m.provider.GetDBVersion(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the database's version: %w", err)
	}
	return v, nil
}

// Check returns nil when the database is exactly at the program's version,
// and a *VersionError when it is older or newer.
func (m *Migrator) Check(ctx context.Context) error {
	v, err := m.Version(ctx)
	if err != nil {
		return err
	}
	if v != m.latest {
		return &VersionError{Database: v, Program: m.latest}
	}
	return nil
}

// Up applies every migration the database does not have yet, in order. Each
// one runs in its own transaction: when one fails, the ones before it stay
// applied and the failed one leaves nothing behind.
func (m *Migrator) Up(ctx context.Context) ([]Step, error) {
	results, err := m.provider.Up(ctx)
	if err != nil {
		// Say which ones went in before the failure.
		if partial, ok := errors.AsType[*goose.PartialError](err); ok {
			results = partial.Applied
		}
		return toSteps(results), fmt.Errorf("migrate up: %w", err)
	}
	return toSteps(results), nil
}

// Down undoes the newest applied migration. It returns false when there was
// nothing to undo.
func (m *Migrator) Down(ctx context.Context) (Step, bool, error) {
	v, err := m.Version(ctx)
	if err != nil {
		return Step{}, false, err
	}
	if v == 0 {
		return Step{}, false, nil
	}
	result, err := m.provider.Down(ctx)
	if err != nil {
		return Step{}, false, fmt.Errorf("migrate down: %w", err)
	}
	return toSteps([]*goose.MigrationResult{result})[0], true, nil
}

// DownAll undoes every applied migration, newest first. The tests use it to
// prove that each Down part undoes its Up part.
func (m *Migrator) DownAll(ctx context.Context) ([]Step, error) {
	results, err := m.provider.DownTo(ctx, 0)
	steps := toSteps(results)
	if err != nil {
		return steps, fmt.Errorf("migrate down: %w", err)
	}
	return steps, nil
}

// Status lists every migration built into the program, oldest first, and
// whether the database has it.
func (m *Migrator) Status(ctx context.Context) ([]State, error) {
	statuses, err := m.provider.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the migrations' status: %w", err)
	}
	states := make([]State, 0, len(statuses))
	for _, s := range statuses {
		states = append(states, State{
			Version:   s.Source.Version,
			Name:      path.Base(s.Source.Path),
			Applied:   s.State == goose.StateApplied,
			AppliedAt: s.AppliedAt.UTC(),
		})
	}
	return states, nil
}

// IsVersionError reports whether err says the database is at another version
// than the program.
func IsVersionError(err error) bool {
	var ve *VersionError
	return errors.As(err, &ve)
}

func toSteps(results []*goose.MigrationResult) []Step {
	steps := make([]Step, 0, len(results))
	for _, r := range results {
		if r == nil || r.Source == nil {
			continue
		}
		steps = append(steps, Step{
			Version:  r.Source.Version,
			Name:     path.Base(r.Source.Path),
			Duration: r.Duration,
		})
	}
	return steps
}
