package store

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct{ Pool *pgxpool.Pool }

type Video struct {
	ID               string    `json:"id"`
	OriginalFilename string    `json:"original_filename"`
	SourceKey        string    `json:"source_key"`
	CreatedAt        time.Time `json:"created_at"`
}

type Job struct {
	ID        string    `json:"id"`
	VideoID   string    `json:"video_id"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

type Registration struct {
	Video       Video  `json:"video"`
	Job         Job    `json:"job"`
	PlaybackURL string `json:"playback_url,omitempty"`
}

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// Register inserts the video and job in one transaction and returns database errors directly.
func (s *Store) Register(ctx context.Context, videoID, filename, key string) (Registration, error) {
	var r Registration
	jobID, err := newID()
	if err != nil {
		return r, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return r, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `INSERT INTO videos (id, original_filename, source_key)
        VALUES ($1, $2, $3) RETURNING id::text, original_filename, source_key, created_at`,
		videoID, filename, key).Scan(&r.Video.ID, &r.Video.OriginalFilename, &r.Video.SourceKey, &r.Video.CreatedAt)
	if err != nil {
		return r, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO jobs (id, video_id)
        VALUES ($1, $2) RETURNING id::text, video_id::text, status, created_at`,
		jobID, videoID).Scan(&r.Job.ID, &r.Job.VideoID, &r.Job.Status, &r.Job.CreatedAt)
	if err != nil {
		return r, err
	}
	return r, tx.Commit(ctx)
}

// ClaimJob marks one queued job running and returns it after committing.
// It returns pgx.ErrNoRows if no queued job is currently available to lock.
// This is one claim attempt; it does not poll or recover abandoned jobs.
func (s *Store) ClaimJob(ctx context.Context) (Job, error) {
	var job Job
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback(ctx)

	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM jobs
        WHERE status = 'queued'
        ORDER BY created_at, id
        LIMIT 1
        FOR UPDATE SKIP LOCKED`).Scan(&id)
	if err != nil {
		return Job{}, err
	}

	err = tx.QueryRow(ctx, `UPDATE jobs SET status = 'running'
        WHERE id = $1
        RETURNING id::text, video_id::text, status, created_at`, id).Scan(
		&job.ID, &job.VideoID, &job.Status, &job.CreatedAt)
	if err != nil {
		return Job{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Job{}, err
	}
	return job, nil
}

// FinishJob records the processor outcome only if the job is still running.
// Ownership tokens will be needed before we add leases and reclaiming.
func (s *Store) FinishJob(ctx context.Context, id string, succeeded bool) error {
	status := "failed"
	if succeeded {
		status = "succeeded"
	}
	result, err := s.Pool.Exec(ctx, `UPDATE jobs SET status = $2
        WHERE id = $1 AND status = 'running'`, id, status)
	if err != nil {
		return err
	}
	if result.RowsAffected() != 1 {
		return fmt.Errorf("job %s is missing or not running", id)
	}
	return nil
}

func (s *Store) GetVideo(ctx context.Context, id string) (Registration, error) {
	var r Registration
	err := s.Pool.QueryRow(ctx, `SELECT v.id::text, v.original_filename, v.source_key, v.created_at,
        j.id::text, j.video_id::text, j.status, j.created_at
        FROM videos v JOIN jobs j ON j.video_id = v.id WHERE v.id = $1`, id).Scan(
		&r.Video.ID, &r.Video.OriginalFilename, &r.Video.SourceKey, &r.Video.CreatedAt,
		&r.Job.ID, &r.Job.VideoID, &r.Job.Status, &r.Job.CreatedAt)
	return r, err
}

// Ping checks database connectivity for HTTP readiness.
func (s *Store) Ping(ctx context.Context) error { return s.Pool.Ping(ctx) }
