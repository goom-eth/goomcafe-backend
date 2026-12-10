package events

import (
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
)

// A screen that does not keep up is closed when its buffer is full; the
// other screens go on.
func TestASlowScreenIsClosed(t *testing.T) {
	database := dbtest.New(t)
	ctx := context.Background()
	branch := uuid.New()
	if _, err := database.Exec(ctx, `INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, branch); err != nil {
		t.Fatal(err)
	}
	hub := NewHub(database, slog.New(slog.DiscardHandler), Options{})
	manager := Staff(actor.Actor{StaffID: uuid.New(), Role: actor.RoleManager, BranchID: branch})
	slow, _, err := hub.join(ctx, manager)
	if err != nil {
		t.Fatal(err)
	}
	quick, _, err := hub.join(ctx, manager)
	if err != nil {
		t.Fatal(err)
	}

	log := New(nil)
	received := 0
	for range lineBuffer + 1 {
		err := database.InTx(ctx, func(tx db.Tx) error {
			return log.Record(ctx, tx, Event{Kind: "order.sent", BranchID: branch})
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := hub.send(ctx); err != nil {
			t.Fatal(err)
		}
		// The quick screen reads each one.
		<-quick.ch
		received++
	}

	n := 0
	for range slow.ch {
		n++
	}
	if n != lineBuffer {
		t.Errorf("the slow line held %d events before it closed, want %d", n, lineBuffer)
	}
	if hub.Open() != 1 || received != lineBuffer+1 {
		t.Errorf("%d lines open, the quick one received %d", hub.Open(), received)
	}
	hub.leave(slow) // a line that the hub closed may still leave
	hub.leave(quick)
	if hub.Open() != 0 {
		t.Errorf("%d lines open after both left", hub.Open())
	}
}
