package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
)

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

// The address holds the password. An address that does not parse must be
// refused without any part of it in the error.
func TestOpenNeverRepeatsTheAddress(t *testing.T) {
	for _, bad := range []string{
		"postgres://cafe:S3CRETPW@db:54 32/cafe",
		"postgres://cafe:S3CRETPW@db:5432/cafe?sslmode=sideways",
		"host=db user=cafe password=S3CRETPW port=notaport",
	} {
		_, err := db.Open(context.Background(), bad, db.Options{})
		if !errors.Is(err, db.ErrInvalidURL) {
			t.Errorf("%q: err = %v, want ErrInvalidURL", bad, err)
		}
		if err != nil && (strings.Contains(err.Error(), "S3CRETPW") || strings.Contains(err.Error(), "cafe:")) {
			t.Errorf("the error repeats the address: %v", err)
		}
	}
}

func TestOpenFailsWhenNothingAnswers(t *testing.T) {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Port 1 on this machine: nothing listens there.
	_, err := db.Open(c, "postgres://cafe:S3CRETPW@127.0.0.1:1/cafe?sslmode=disable&connect_timeout=2", db.Options{})
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "S3CRETPW") {
		t.Errorf("the error shows the password: %v", err)
	}
}

func TestCheckFollowsTheDatabase(t *testing.T) {
	database := dbtest.New(t)
	if err := database.Check(ctx(t)); err != nil {
		t.Fatalf("an open database should be ready: %v", err)
	}
	database.Close()
	if err := database.Check(ctx(t)); err == nil {
		t.Error("a closed database should not be ready")
	}
}

// Sessions speak UTC and times come back as UTC values, whatever the machine
// or the database server is set to.
func TestTimesAreUTC(t *testing.T) {
	database := dbtest.New(t)

	var zone string
	if err := database.QueryRow(ctx(t), "SHOW timezone").Scan(&zone); err != nil {
		t.Fatal(err)
	}
	if zone != "UTC" {
		t.Errorf("session time zone = %q, want UTC", zone)
	}

	// 15:30 in Addis Ababa is 12:30 UTC.
	var got time.Time
	if err := database.QueryRow(ctx(t), "SELECT timestamptz '2026-03-01 15:30:00+03'").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got.Location() != time.UTC {
		t.Errorf("a time read from the database is in %v, want UTC", got.Location())
	}
	if want := time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("time = %v, want %v", got, want)
	}
	if b, _ := got.MarshalJSON(); string(b) != `"2026-03-01T12:30:00Z"` {
		t.Errorf("as JSON it is %s, want it to end in Z", b)
	}
}

func branchCount(t *testing.T, database *db.DB) int {
	t.Helper()
	var n int
	if err := database.QueryRow(ctx(t), "SELECT count(*) FROM branches").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestInTxCommits(t *testing.T) {
	database := dbtest.New(t)
	err := database.InTx(ctx(t), func(tx db.Tx) error {
		if _, err := tx.Exec(ctx(t), "INSERT INTO branches (name) VALUES ('Bole')"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx(t), "INSERT INTO branches (name) VALUES ('Piassa')")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := branchCount(t, database); n != 2 {
		t.Errorf("branches = %d, want 2", n)
	}
}

// One action, one transaction: when any part fails, nothing of it stays.
func TestInTxUndoesEverythingOnError(t *testing.T) {
	database := dbtest.New(t)
	boom := errors.New("the second step failed")
	err := database.InTx(ctx(t), func(tx db.Tx) error {
		if _, err := tx.Exec(ctx(t), "INSERT INTO branches (name) VALUES ('Bole')"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Errorf("err = %v, want the function's own error", err)
	}
	if n := branchCount(t, database); n != 0 {
		t.Errorf("branches = %d, want 0: the insert should be undone", n)
	}
}

func TestInTxUndoesEverythingOnPanic(t *testing.T) {
	database := dbtest.New(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic should reach the caller")
			}
		}()
		_ = database.InTx(ctx(t), func(tx db.Tx) error {
			if _, err := tx.Exec(ctx(t), "INSERT INTO branches (name) VALUES ('Bole')"); err != nil {
				return err
			}
			panic("a bug")
		})
	}()
	if n := branchCount(t, database); n != 0 {
		t.Errorf("branches = %d, want 0: the insert should be undone", n)
	}
	// The connection went back to the pool clean: the pool still works.
	if err := database.Check(ctx(t)); err != nil {
		t.Errorf("the pool is not usable after a panic: %v", err)
	}
}

// A request that was cancelled half-way leaves nothing behind, and does not
// leave an open transaction on a pooled connection.
func TestInTxUndoesEverythingWhenTheRequestIsCancelled(t *testing.T) {
	database := dbtest.New(t)
	c, cancel := context.WithCancel(context.Background())
	err := database.InTx(c, func(tx db.Tx) error {
		if _, err := tx.Exec(c, "INSERT INTO branches (name) VALUES ('Bole')"); err != nil {
			return err
		}
		cancel()
		return nil // the commit then meets a cancelled request
	})
	if err == nil {
		t.Error("a commit on a cancelled request should fail")
	}
	if n := branchCount(t, database); n != 0 {
		t.Errorf("branches = %d, want 0", n)
	}

	var open int
	if err := database.QueryRow(ctx(t),
		"SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND state LIKE 'idle in transaction%'").Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 0 {
		t.Errorf("%d connections were left inside a transaction", open)
	}
}

// "The database decides who is first": the helpers must name the constraint
// that refused the row.
func TestConstraintErrors(t *testing.T) {
	database := dbtest.New(t)
	c := ctx(t)
	if _, err := database.Exec(c, "INSERT INTO branches (name) VALUES ('Bole')"); err != nil {
		t.Fatal(err)
	}

	_, err := database.Exec(c, "INSERT INTO branches (name) VALUES ('BOLE')")
	if !db.IsUnique(err, "branches_name_key") {
		t.Errorf("a second Bole: err = %v, want the unique index branches_name_key", err)
	}
	if db.IsUnique(err, "staff_login_key") {
		t.Error("IsUnique must not answer for another constraint")
	}
	if name, ok := db.Constraint(err); !ok || name != "branches_name_key" {
		t.Errorf("Constraint = %q, %v", name, ok)
	}

	_, err = database.Exec(c, "INSERT INTO branches (name) VALUES ('  ')")
	if !db.IsCheck(err, "branches_name_check") {
		t.Errorf("an empty name: err = %v, want the check branches_name_check", err)
	}

	_, err = database.Exec(c, `INSERT INTO staff (branch_id, role, name, login, secret_hash)
		VALUES (gen_random_uuid(), 'waiter', 'Dawit', '1042', 'x')`)
	if !db.IsForeignKey(err, "staff_branch_id_fkey") {
		t.Errorf("a waiter of no branch: err = %v, want the foreign key staff_branch_id_fkey", err)
	}

	var id string
	err = database.QueryRow(c, "SELECT id::text FROM branches WHERE name = 'Nowhere'").Scan(&id)
	if !db.IsNoRows(err) {
		t.Errorf("err = %v, want no rows", err)
	}
	if _, ok := db.Constraint(err); ok {
		t.Error("\"no rows\" is not a constraint error")
	}

	// The error's own text is safe to log: it must not carry the row's values.
	_, err = database.Exec(c, "INSERT INTO branches (name) VALUES ('bole')")
	if err == nil || strings.Contains(strings.ToLower(err.Error()), "(bole)") {
		t.Errorf("the error text repeats the row's values: %v", err)
	}
}

// Every test gets its own database: what one writes, another never sees.
func TestEachTestHasItsOwnDatabase(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := dbtest.New(t)
			if n := branchCount(t, database); n != 0 {
				t.Fatalf("a new test database has %d branches", n)
			}
			if _, err := database.Exec(ctx(t), "INSERT INTO branches (name) VALUES ('Bole')"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// The Go types every generated query uses (sqlc.yaml): uuid.UUID for an ID,
// and a pointer for a column that may be NULL. This proves the pool reads and
// writes them, for the features whose queries are not written yet.
func TestIDsAndNullsRoundTrip(t *testing.T) {
	database := dbtest.New(t)
	c := ctx(t)

	branch := uuid.New()
	if _, err := database.Exec(c, "INSERT INTO branches (id, name) VALUES ($1, 'Bole')", branch); err != nil {
		t.Fatalf("write a uuid.UUID: %v", err)
	}
	waiter, owner := uuid.New(), uuid.New()
	var noBranch *uuid.UUID
	if _, err := database.Exec(c, `INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
		($1, $2, 'waiter', 'Dawit', '1042', 'h'),
		($3, $4, 'owner', 'Almaz', '0911000000', 'h')`, waiter, &branch, owner, noBranch); err != nil {
		t.Fatalf("write a *uuid.UUID: %v", err)
	}

	var gotID uuid.UUID
	var gotBranch *uuid.UUID
	if err := database.QueryRow(c, "SELECT id, branch_id FROM staff WHERE id = $1", waiter).Scan(&gotID, &gotBranch); err != nil {
		t.Fatal(err)
	}
	if gotID != waiter || gotBranch == nil || *gotBranch != branch {
		t.Errorf("the waiter: id %v, branch %v; want %v, %v", gotID, gotBranch, waiter, branch)
	}
	if err := database.QueryRow(c, "SELECT id, branch_id FROM staff WHERE id = $1", owner).Scan(&gotID, &gotBranch); err != nil {
		t.Fatal(err)
	}
	if gotBranch != nil {
		t.Errorf("the owner's branch = %v, want nil for NULL", *gotBranch)
	}

	// A list of IDs as one argument, and as one column.
	var ids []uuid.UUID
	if err := database.QueryRow(c,
		"SELECT coalesce(array_agg(id ORDER BY login), '{}') FROM staff WHERE id = ANY($1::uuid[])",
		[]uuid.UUID{waiter, owner}).Scan(&ids); err != nil {
		t.Fatalf("a list of IDs: %v", err)
	}
	if len(ids) != 2 || ids[0] != owner || ids[1] != waiter {
		t.Errorf("ids = %v, want [%v %v]", ids, owner, waiter)
	}

	// A time and a text that may be NULL.
	var seen *time.Time
	var label *string
	if err := database.QueryRow(c, "SELECT NULL::timestamptz, NULL::text").Scan(&seen, &label); err != nil {
		t.Fatal(err)
	}
	if seen != nil || label != nil {
		t.Errorf("NULLs came back as %v, %v; want nil, nil", seen, label)
	}
	when := time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC)
	if err := database.QueryRow(c, "SELECT $1::timestamptz, 'phone'::text", &when).Scan(&seen, &label); err != nil {
		t.Fatal(err)
	}
	if seen == nil || !seen.Equal(when) || seen.Location() != time.UTC || label == nil || *label != "phone" {
		t.Errorf("got %v, %v", seen, label)
	}
}

// Reads in one snapshot agree with each other: a write committed between
// them is not seen. And a snapshot writes nothing.
func TestInSnapshotSeesOneMoment(t *testing.T) {
	database := dbtest.New(t)
	var before, after int
	err := database.InSnapshot(ctx(t), func(tx db.Tx) error {
		if err := tx.QueryRow(ctx(t), "SELECT count(*) FROM branches").Scan(&before); err != nil {
			return err
		}
		if _, err := database.Exec(ctx(t), "INSERT INTO branches (name) VALUES ('Bole')"); err != nil {
			return err
		}
		return tx.QueryRow(ctx(t), "SELECT count(*) FROM branches").Scan(&after)
	})
	if err != nil {
		t.Fatal(err)
	}
	if before != 0 || after != 0 {
		t.Errorf("inside the snapshot: %d branches, then %d; want 0 and 0", before, after)
	}
	if n := branchCount(t, database); n != 1 {
		t.Errorf("after it: %d branches, want 1", n)
	}

	err = database.InSnapshot(ctx(t), func(tx db.Tx) error {
		_, err := tx.Exec(ctx(t), "INSERT INTO branches (name) VALUES ('Piassa')")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("a write in a snapshot: err = %v, want a read-only refusal", err)
	}
}
