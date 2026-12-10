package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/jobs"
)

// safeBuffer is a log that two goroutines may write.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A job runs at once, then at each interval; a failure or a panic is logged
// and does not stop it; Run returns once the context ends.
func TestJobsRunUntilStopped(t *testing.T) {
	var logs safeBuffer
	r := jobs.New(slog.New(slog.NewTextHandler(&logs, nil)))
	var good, bad atomic.Int32
	r.Add(jobs.Job{Name: "good", Every: 10 * time.Millisecond, Run: func(context.Context) error {
		good.Add(1)
		return nil
	}})
	r.Add(jobs.Job{Name: "bad", Every: 10 * time.Millisecond, Run: func(context.Context) error {
		if bad.Add(1)%2 == 0 {
			panic("a mistake")
		}
		return errors.New("the database is away")
	}})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for good.Load() < 3 || bad.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("the jobs ran %d and %d times", good.Load(), bad.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after the context ended")
	}
	out := logs.String()
	for _, want := range []string{"job failed", "job=bad", "the database is away", "job panicked", "a mistake"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log has no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "job=good") {
		t.Errorf("a job that works is logged:\n%s", out)
	}
}

func TestAJobNeedsItsParts(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a job with no interval was accepted")
		}
	}()
	jobs.New(slog.Default()).Add(jobs.Job{Name: "x", Run: func(context.Context) error { return nil }})
}
