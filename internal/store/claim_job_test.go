package store

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// claimTestStore creates temporary tables in a separate schema inside the test
// database. It applies our migration there and configures all pool connections to
// use that schema. Cleanup closes the pool and deletes the schema after the test.
// No application tables or rows are changed. Without TEST_DATABASE_URL, tests skip.
func claimTestStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := fmt.Sprintf("claim_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MaxConns = 8
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	migration, err := os.ReadFile("../../migrations/001_initial.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	return &Store{Pool: pool}, ctx
}

// registerClaimTestJob creates a video and its queued job through the real store,
// then returns the job so a test can compare its ID with the claimed job's ID.
func registerClaimTestJob(t *testing.T, s *Store, ctx context.Context) Job {
	t.Helper()
	r, err := s.Register(ctx, uuid.NewString(), "sample.mp4", "originals/sample.mp4")
	if err != nil {
		t.Fatal(err)
	}
	return r.Job
}

// TestClaimJobEmpty checks a claim against an empty queue. It must return
// pgx.ErrNoRows and an empty Job, rather than pretending work was claimed.
func TestClaimJobEmpty(t *testing.T) {
	s, ctx := claimTestStore(t)
	job, err := s.ClaimJob(ctx)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expected ErrNoRows, got %v", err)
	}
	if job != (Job{}) {
		t.Fatalf("expected zero job, got %+v", job)
	}
}

// TestClaimJobOrderAndPersistence creates two jobs and makes the second older.
// Claims must return the older job first and commit each change to running.
// After both claims, neither running job may be selected again.
func TestClaimJobOrderAndPersistence(t *testing.T) {
	s, ctx := claimTestStore(t)
	first := registerClaimTestJob(t, s, ctx)
	second := registerClaimTestJob(t, s, ctx)
	// Explicit timestamps make ordering deterministic, without sleeps.
	if _, err := s.Pool.Exec(ctx, "UPDATE jobs SET created_at = '2000-01-01' WHERE id = $1", second.ID); err != nil {
		t.Fatal(err)
	}
	for _, want := range []Job{second, first} {
		got, err := s.ClaimJob(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != want.ID || got.VideoID != want.VideoID || got.Status != "running" || got.CreatedAt.IsZero() {
			t.Fatalf("unexpected claimed job: %+v; wanted ID %s", got, want.ID)
		}
		saved, err := s.GetVideo(ctx, want.VideoID)
		if err != nil {
			t.Fatal(err)
		}
		if saved.Job.Status != "running" {
			t.Fatalf("claim was not committed: %+v", saved.Job)
		}
	}
	if _, err := s.ClaimJob(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("running jobs were selected again: %v", err)
	}
}

// TestClaimJobSkipsLockedRow holds a row lock open on one queued job, simulating
// another worker's unfinished claim transaction. ClaimJob must take the other job
// without waiting, then report no available work while only the locked job remains.
// Rolling back the holding transaction releases its lock, making that job claimable.
func TestClaimJobSkipsLockedRow(t *testing.T) {
	s, ctx := claimTestStore(t)
	locked := registerClaimTestJob(t, s, ctx)
	other := registerClaimTestJob(t, s, ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT id FROM jobs WHERE id = $1 FOR UPDATE", locked.ID); err != nil {
		t.Fatal(err)
	}
	// Keep the lock held while another connection claims. Without SKIP LOCKED,
	// the second claim below would wait until this deadline instead of returning.
	claimCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	got, err := s.ClaimJob(claimCtx)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != other.ID {
		t.Fatalf("claimed locked row: %+v", got)
	}
	if _, err := s.ClaimJob(claimCtx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expected no unlocked queued job, got %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = s.ClaimJob(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != locked.ID {
		t.Fatalf("released row not claimable: %+v", got)
	}
}

// TestClaimJobRollsBackFailedUpdate adds a temporary constraint that rejects the
// change to running. ClaimJob can select and lock the job, but its update fails.
// It must return an error and no job; the stored job must remain queued.
// Removing the constraint and claiming again checks that transaction cleanup
// released the lock. The constraint affects only this test's temporary tables.
func TestClaimJobRollsBackFailedUpdate(t *testing.T) {
	s, ctx := claimTestStore(t)
	want := registerClaimTestJob(t, s, ctx)
	if _, err := s.Pool.Exec(ctx, "ALTER TABLE jobs ADD CONSTRAINT reject_running CHECK (status <> 'running')"); err != nil {
		t.Fatal(err)
	}
	got, err := s.ClaimJob(ctx)
	if err == nil {
		t.Fatal("expected update failure")
	}
	if got != (Job{}) {
		t.Fatalf("returned job on failed claim: %+v", got)
	}
	saved, err := s.GetVideo(ctx, want.VideoID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Job.Status != "queued" {
		t.Fatalf("failed claim changed state: %+v", saved.Job)
	}
	if _, err := s.Pool.Exec(ctx, "ALTER TABLE jobs DROP CONSTRAINT reject_running"); err != nil {
		t.Fatal(err)
	}
	got, err = s.ClaimJob(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != want.ID {
		t.Fatalf("job not claimable after rollback: %+v", got)
	}
}

// TestClaimJobConcurrent creates eight jobs and starts eight competing goroutines.
// Each waits at <-start until close(start) opens the starting gate. It then calls
// ClaimJob and sends its outcome into results. The test receives eight outcomes,
// using expected to check IDs belong to our jobs and seen to detect duplicate IDs.
// Every claim must return a different running job, leaving no queued jobs behind.
// The starting gate encourages overlap; it does not guarantee simultaneous SQL.
func TestClaimJobConcurrent(t *testing.T) {
	s, ctx := claimTestStore(t)
	const count = 8
	expected := make(map[string]bool)
	for i := 0; i < count; i++ {
		expected[registerClaimTestJob(t, s, ctx).ID] = true
	}
	type result struct {
		job Job
		err error
	}
	results := make(chan result, count)
	start := make(chan struct{})
	for i := 0; i < count; i++ {
		go func() { <-start; job, err := s.ClaimJob(ctx); results <- result{job, err} }()
	}
	close(start)
	seen := make(map[string]bool)
	for i := 0; i < count; i++ {
		r := <-results
		if r.err != nil {
			t.Errorf("claim failed: %v", r.err)
			continue
		}
		if !expected[r.job.ID] || seen[r.job.ID] || r.job.Status != "running" {
			t.Errorf("duplicate or unexpected claim: %+v", r.job)
		}
		seen[r.job.ID] = true
	}
	if len(seen) != count {
		t.Fatalf("claimed %d distinct jobs, want %d", len(seen), count)
	}
	if _, err := s.ClaimJob(ctx); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expected queue drained, got %v", err)
	}
}
