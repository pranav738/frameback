package store

import (
	"context"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"testing"
	"time"
)

func TestRegistrationIntegration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if _, err := admin.Exec(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	sql, err := os.ReadFile("../../migrations/001_initial.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	s := &Store{Pool: pool}
	r, err := s.Register(ctx, uuid.NewString(), "sample.mp4", "originals/sample.mp4")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetVideo(ctx, r.Video.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Video.ID != r.Video.ID || got.Job.VideoID != r.Video.ID || got.Job.Status != "queued" || got.Video.SourceKey != "originals/sample.mp4" {
		t.Fatalf("unexpected registration: %+v", got)
	}
	// Force the second insert to fail after the first insert has succeeded.
	if _, err := pool.Exec(ctx, "ALTER TABLE jobs ADD CONSTRAINT reject_test_jobs CHECK (status <> 'queued') NOT VALID"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Register(ctx, uuid.NewString(), "rollback.mp4", "originals/rollback.mp4"); err == nil {
		t.Fatal("expected job insert failure")
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM videos").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rollback left orphan video; got %d videos", count)
	}
}
