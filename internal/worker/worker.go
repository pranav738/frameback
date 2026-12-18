// Package worker claims and processes jobs independently of the HTTP API.
package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"mediaproc/internal/store"
)

// Pool groups processing slots sharing one store and processing function.
// Configure it before Run; do not modify its fields while workers are running.
// PostgreSQL coordinates job ownership, so there is no in-memory job channel.
type Pool struct {
	Concurrency  int
	PollInterval time.Duration
	Store        *store.Store
	Process      func(context.Context, store.Job) error
}

// Run starts the configured workers and waits for them to exit on cancellation.
// The caller owns the database pool and must keep it open until Run returns.
func (p *Pool) Run(ctx context.Context) error {
	if p.Concurrency < 1 {
		return errors.New("worker concurrency must be positive")
	}
	if p.PollInterval <= 0 {
		return errors.New("worker polling interval must be positive")
	}
	if p.Store == nil || p.Store.Pool == nil {
		return errors.New("worker store and connection pool are required")
	}
	if p.Process == nil {
		return errors.New("worker processing function is required")
	}

	var workers sync.WaitGroup
	for i := 0; i < p.Concurrency; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			p.work(ctx)
		}()
	}
	workers.Wait()
	return nil
}

// work is one processing slot: claim, process, record outcome, and repeat.
// Every slot receives the same shutdown context and borrows database connections
// only for database operations, not for the duration of processing.
func (p *Pool) work(ctx context.Context) {
	for ctx.Err() == nil {
		claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		job, err := p.Store.ClaimJob(claimCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				slog.Error("claim failed", "error", err)
			}
			// Both an empty queue and database errors wait before another attempt.
			if !wait(ctx, p.PollInterval) {
				return
			}
			continue
		}

		slog.Info("job started", "job_id", job.ID)
		processErr := p.Process(ctx, job)
		if processErr != nil {
			slog.Error("processing failed", "job_id", job.ID, "error", processErr)
		}

		// Shutdown cancels processing, but we still try to record its outcome.
		// This separate, bounded context lets that write outlive shutdown cancellation.
		finishCtx, finishCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := p.Store.FinishJob(finishCtx, job.ID, processErr == nil); err != nil {
			slog.Error("could not record job outcome; job may remain running", "job_id", job.ID, "error", err)
		} else {
			slog.Info("job finished", "job_id", job.ID, "succeeded", processErr == nil)
		}
		finishCancel()
	}
}

// FakeProcess stands in for FFmpeg. It creates no media and succeeds after three
// seconds, unless shutdown cancels it. A real processor can use the same signature.
func FakeProcess(ctx context.Context, job store.Job) error {
	if !wait(ctx, 3*time.Second) {
		return ctx.Err()
	}
	return nil
}

// wait is an interruptible sleep: true means the interval elapsed while active;
// false means shutdown happened. NewTimer fires once, not repeatedly. select
// blocks until either the timer sends a value or cancellation closes ctx.Done().
// The received values are discarded; we only care which event happened.
// Unlike time.Sleep, this lets an idle worker exit promptly on shutdown.
func wait(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}
