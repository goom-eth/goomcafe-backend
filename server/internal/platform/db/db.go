// Package db is the server's connection to PostgreSQL: one pool, one way to
// run a transaction, and the few helpers that read a PostgreSQL error.
//
// A feature does not import pgx. It uses three things from here:
//
//   - *DB itself runs single statements. It is what a feature passes to its
//     generated queries: cafedb.New(database).
//   - DB.InTx runs several statements as one transaction. Inside it, the
//     feature passes the Tx instead: cafedb.New(tx).
//   - A feature that takes part in another feature's action receives that
//     Tx as an argument, so that the change, its audit row and its events are
//     committed together or not at all (docs/BACKEND-PLAN.md, section 3.3).
package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Defaults for Options.
const (
	DefaultMaxConns       = 10
	defaultConnectTimeout = 5 * time.Second

	// A transaction that sits idle this long is ended by PostgreSQL. It
	// protects everyone else from one that was left open by a bug: an open
	// transaction can hold the lock that orders the events.
	idleInTransactionTimeout = "60s"
)

// ErrInvalidURL is returned by Open for an address that is not a PostgreSQL
// address. It deliberately carries no detail: the address holds the password.
var ErrInvalidURL = errors.New("the database address is not valid; it looks like postgres://user:password@host:5432/database")

// Options tunes the pool.
type Options struct {
	// MaxConns is the largest number of connections kept open. Zero means
	// DefaultMaxConns.
	MaxConns int
}

// Tx is one open transaction. Generated queries accept it in place of *DB.
type Tx = pgx.Tx

// DB is the connection pool. It is safe to use from many requests at once.
type DB struct {
	pool *pgxpool.Pool
}

// Open builds the pool and makes sure the database answers. The address is a
// secret and is never part of an error.
func Open(ctx context.Context, url string, opts Options) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// The parser's own message repeats the address. Do not wrap it.
		return nil, ErrInvalidURL
	}

	if opts.MaxConns <= 0 {
		opts.MaxConns = DefaultMaxConns
	}
	cfg.MaxConns = int32(opts.MaxConns)
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = defaultConnectTimeout
	}

	// Every session speaks UTC, whatever the database server is set to.
	params := cfg.ConnConfig.RuntimeParams
	params["timezone"] = "UTC"
	params["idle_in_transaction_session_timeout"] = idleInTransactionTimeout
	if params["application_name"] == "" {
		params["application_name"] = "goomcafe-server"
	}

	// Times read from the database are UTC values, so they print with "Z".
	// Without this pgx returns them in the machine's own time zone.
	cfg.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name:  "timestamptz",
			OID:   pgtype.TimestamptzOID,
			Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		})
		return nil
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("set up the database pool: %w", err)
	}
	d := &DB{pool: pool}
	if err := d.Check(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return d, nil
}

// Close closes every connection. Call it once, when the server has stopped.
func (d *DB) Close() { d.pool.Close() }

// Pool returns the pgx pool, for the few places that need pgx itself: the
// migrations and the tests. Features use DB and Tx.
func (d *DB) Pool() *pgxpool.Pool { return d.pool }

// Check reports whether the database answers. It is the readiness check
// named "db".
func (d *DB) Check(ctx context.Context) error {
	if err := d.pool.Ping(ctx); err != nil {
		return fmt.Errorf("the database does not answer: %w", err)
	}
	return nil
}

// Exec, Query and QueryRow run one statement outside a transaction. Together
// they are the interface the generated queries ask for.

func (d *DB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return d.pool.Exec(ctx, sql, args...)
}

func (d *DB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return d.pool.Query(ctx, sql, args...)
}

func (d *DB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return d.pool.QueryRow(ctx, sql, args...)
}

// InTx runs fn inside one transaction. If fn returns nil the transaction is
// committed; if it returns an error or panics, everything it did is undone.
//
// fn must use the Tx it is given for every statement. A statement sent
// through the DB instead would run outside the transaction.
func (d *DB) InTx(ctx context.Context, fn func(tx Tx) error) error {
	return d.inTx(ctx, pgx.TxOptions{}, fn)
}

// InSnapshot runs fn inside one read-only transaction that sees the
// database as it was when it began: several reads that make one answer,
// such as a menu and its items, then agree with each other whatever is
// written meanwhile.
func (d *DB) InSnapshot(ctx context.Context, fn func(tx Tx) error) error {
	return d.inTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

func (d *DB) inTx(ctx context.Context, opts pgx.TxOptions, fn func(tx Tx) error) error {
	tx, err := d.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin a transaction: %w", err)
	}

	done := false
	defer func() {
		if done {
			return
		}
		// The request may already be cancelled; undoing must still happen,
		// and quickly, so that the connection goes back to the pool clean.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(rctx)
	}()

	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the transaction: %w", err)
	}
	done = true
	return nil
}
