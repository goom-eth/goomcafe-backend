package banks_test

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/banks"
	"goomcafe.et/server/internal/events"
)

// The website's handoff of 16 December 2026, D1: a page left open cannot
// overwrite a newer list, and every guest phone is told of a change.
func TestAnOldPageAndTheGuests(t *testing.T) {
	c := newCafe(t)
	c.refresh()
	c.banks = banks.New(c.db, audit.New(c.clock), nil, slog.New(slog.NewTextHandler(io.Discard, nil)), c.clock)
	c.banks.UseEvents(events.New(c.clock))

	// A save from a page that read the list while it had never changed.
	first := []banks.BankAccount{{Bank: "cbe", Number: "1000123456789"}}
	var got banks.BankAccounts
	c.must(c.owner, "PUT", "/bank-accounts", map[string]any{"accounts": first, "changed_at": nil}, 200).decode(&got)
	if got.ChangedAt == nil {
		t.Fatalf("after the first save: %+v", got)
	}

	// Every branch's guests are told, and nobody else.
	rows, err := c.db.Query(context.Background(),
		`SELECT branch_id FROM events WHERE kind = 'bank_accounts.changed' AND all_guests AND cardinality(waiters) = 0 AND NOT all_waiters ORDER BY branch_id`)
	if err != nil {
		t.Fatal(err)
	}
	var told []uuid.UUID
	for rows.Next() {
		var b uuid.UUID
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		told = append(told, b)
	}
	want := []uuid.UUID{c.bole, c.piassa}
	if want[1].String() < want[0].String() {
		want[0], want[1] = want[1], want[0]
	}
	if !reflect.DeepEqual(told, want) {
		t.Errorf("the guests told: %v, want %v", told, want)
	}

	// A second page that read the list before that save is refused, and
	// the list stays.
	c.clock.Advance(time.Minute)
	second := []banks.BankAccount{{Bank: "telebirr", Number: "0911234567"}}
	a := c.do(c.owner, "PUT", "/bank-accounts", map[string]any{"accounts": second, "changed_at": nil})
	if a.status != 409 || a.code() != banks.CodeAccountsChanged {
		t.Errorf("a save from an old page: %d %s", a.status, a.body)
	}
	old := got.ChangedAt.Add(-time.Second)
	if a := c.do(c.owner, "PUT", "/bank-accounts", map[string]any{"accounts": second, "changed_at": old}); a.status != 409 {
		t.Errorf("a save from a page of another time: %d %s", a.status, a.body)
	}
	var read banks.BankAccounts
	c.must(c.owner, "GET", "/bank-accounts", nil, 200).decode(&read)
	if !reflect.DeepEqual(read.Accounts, first) {
		t.Errorf("the list after the refusals: %+v", read.Accounts)
	}

	// The page that read the newest list saves; so does one that sends no
	// time (the last save wins, as before).
	c.must(c.owner, "PUT", "/bank-accounts", map[string]any{"accounts": second, "changed_at": read.ChangedAt}, 200)
	c.must(c.owner, "PUT", "/bank-accounts", map[string]any{"accounts": first}, 200)
}
