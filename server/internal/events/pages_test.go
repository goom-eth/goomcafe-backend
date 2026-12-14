package events

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
)

// A waiter comes onto the line with their first phone's line and leaves it
// with the last; the staff pages are told, and see the pages' own events,
// which no other line ever sends.
func TestTheStaffPagesLine(t *testing.T) {
	database := dbtest.New(t)
	ctx := context.Background()
	branch := uuid.New()
	if _, err := database.Exec(ctx, `INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, branch); err != nil {
		t.Fatal(err)
	}
	hub := NewHub(database, slog.New(slog.DiscardHandler), Options{})
	var mu sync.Mutex
	var told []bool
	hub.OnPresence(func(_ context.Context, staff, b uuid.UUID, online bool) {
		mu.Lock()
		defer mu.Unlock()
		if b == branch {
			told = append(told, online)
		}
	})
	heard := func(want ...bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			mu.Lock()
			got := append([]bool(nil), told...)
			mu.Unlock()
			if len(got) == len(want) {
				for i := range want {
					if got[i] != want[i] {
						t.Fatalf("told %v, want %v", got, want)
					}
				}
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("told %v, want %v", got, want)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	dawit := uuid.New()
	waiter := Staff(actor.Actor{StaffID: dawit, Role: actor.RoleWaiter, BranchID: branch})
	phone, _, err := hub.join(ctx, waiter)
	if err != nil {
		t.Fatal(err)
	}
	heard(true)
	tablet, _, err := hub.join(ctx, waiter)
	if err != nil {
		t.Fatal(err)
	}
	if on := hub.Online(branch); len(on) != 1 || on[dawit].IsZero() {
		t.Errorf("online: %v", on)
	}
	hub.leave(phone)
	heard(true) // one line is still open
	hub.leave(tablet)
	heard(true, false)
	if on := hub.Online(branch); len(on) != 0 {
		t.Errorf("online after leaving: %v", on)
	}
	// A manager's line on the app never gets a waiter's presence or a try.
	manager := Staff(actor.Actor{StaffID: uuid.New(), Role: actor.RoleManager, BranchID: branch})
	app, _, err := hub.join(ctx, manager)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := hub.Follow(ctx, manager)
	if err != nil {
		t.Fatal(err)
	}
	defer pages.Leave()
	log := New(nil)
	for _, kind := range []string{KindTry, KindOnline, "order.sent"} {
		err := database.InTx(ctx, func(tx db.Tx) error {
			return log.Record(ctx, tx, Event{Kind: kind, BranchID: branch, To: Audience{Waiters: []uuid.UUID{dawit}}})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := hub.Send(ctx); err != nil {
		t.Fatal(err)
	}
	if e := <-app.ch; e.Kind != "order.sent" {
		t.Errorf("the app's line got %s first", e.Kind)
	}
	var kinds []string
	for range 3 {
		kinds = append(kinds, (<-pages.Events).Kind)
	}
	if kinds[0] != KindTry || kinds[1] != KindOnline || kinds[2] != "order.sent" {
		t.Errorf("the pages' line got %v", kinds)
	}
	// Catching up gives the pages' kinds too, and refuses what is gone.
	rows, err := hub.Since(ctx, Viewer{Role: actor.RoleManager, BranchID: branch, Pages: true}, 0, 10)
	if err != nil || len(rows) != 3 {
		t.Errorf("since 0: %d rows, %v", len(rows), err)
	}
	if _, err := hub.Since(ctx, Viewer{Role: actor.RoleManager, BranchID: branch}, 1<<40, 10); err != ErrTooOld {
		t.Errorf("a number never given: %v", err)
	}
	hub.leave(app)
}
