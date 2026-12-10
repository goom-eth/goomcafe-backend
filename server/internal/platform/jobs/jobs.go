// Package jobs runs the server's background work: the jobs that run by
// themselves every so often (docs/BACKEND-PLAN.md, section 2, "Background
// jobs"). They start with the server and stop with it.
//
// A job is a function. It runs once at the start, then again after each
// interval, never twice at the same time. A job that fails is logged and
// runs again at its next turn: the work a job does must therefore be safe to
// repeat, and must leave nothing half done when it fails.
//
// Tests do not wait for the runner: they call a job's function directly.
package jobs

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Job is one piece of background work.
type Job struct {
	// Name is how the log names it: "events.delete_old".
	Name string
	// Every is how long it waits between two runs.
	Every time.Duration
	// Run does the work once. Its context ends when the server stops.
	Run func(ctx context.Context) error
}

// Runner runs jobs.
type Runner struct {
	log  *slog.Logger
	jobs []Job
}

// New returns a Runner with no jobs.
func New(log *slog.Logger) *Runner {
	return &Runner{log: log}
}

// Add adds a job. Add every job before Run.
func (r *Runner) Add(j Job) {
	if j.Name == "" || j.Every <= 0 || j.Run == nil {
		// A mistake in the program.
		panic("jobs: a job needs a name, an interval and a function")
	}
	r.jobs = append(r.jobs, j)
}

// Run runs every job until ctx ends, then waits for the runs in progress to
// finish.
func (r *Runner) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, j := range r.jobs {
		wg.Go(func() { r.loop(ctx, j) })
	}
	wg.Wait()
}

func (r *Runner) loop(ctx context.Context, j Job) {
	tick := time.NewTicker(j.Every)
	defer tick.Stop()
	for {
		r.once(ctx, j)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// once runs a job, and logs its failure. A panic in a job is a failure too:
// it must not stop the server.
func (r *Runner) once(ctx context.Context, j Job) {
	defer func() {
		if p := recover(); p != nil {
			r.log.LogAttrs(ctx, slog.LevelError, "job panicked",
				slog.String("job", j.Name), slog.Any("panic", p))
		}
	}()
	start := time.Now()
	if err := j.Run(ctx); err != nil && ctx.Err() == nil {
		r.log.LogAttrs(ctx, slog.LevelError, "job failed",
			slog.String("job", j.Name), slog.String("error", err.Error()),
			slog.Duration("took", time.Since(start)))
	}
}
