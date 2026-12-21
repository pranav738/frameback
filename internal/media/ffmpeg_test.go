package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"mediaproc/internal/store"
	"mediaproc/internal/worker"
)

type workerTestStorage struct {
	root    string
	started chan<- struct{}
}

func (s workerTestStorage) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	switch key {
	case "read-error":
		return io.NopCloser(errorReader{err: errors.New("source read failed")}), nil
	case "wait-for-cancel":
		return &cancelReader{ctx: ctx, started: s.started}, nil
	default:
		return os.Open(filepath.Join(s.root, key))
	}
}

func (workerTestStorage) Put(_ context.Context, _ string, body io.Reader, _ int64) error {
	_, err := io.Copy(io.Discard, body)
	return err
}

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }

type cancelReader struct {
	ctx     context.Context
	started chan<- struct{}
}

func (r *cancelReader) Read([]byte) (int, error) {
	if r.started != nil {
		r.started <- struct{}{}
	}
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

func (*cancelReader) Close() error { return nil }

func testProcessor(t *testing.T) *FFmpeg {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is required")
	}
	dir := t.TempDir()
	input := filepath.Join(dir, "input")
	if err := os.Mkdir(input, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := NewFFmpeg(&store.Store{}, input, filepath.Join(dir, "output"))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// Generate a real five-second MP4, so the HLS output spans multiple segments.
func sample(t *testing.T, f *FFmpeg, audio bool) {
	t.Helper()
	args := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "testsrc2=size=640x480:rate=24"}
	if audio {
		args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100")
	}
	args = append(args, "-t", "5", "-c:v", "libx264", "-threads", "1", "-pix_fmt", "yuv420p")
	if audio {
		args = append(args, "-c:a", "aac")
	}
	args = append(args, filepath.Join(f.inputDir, "sample.mp4"))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, f.binary, args...).CombinedOutput(); err != nil {
		t.Fatalf("generate sample: %v: %s", err, out)
	}
}

func assertPlayable(t *testing.T, f *FFmpeg, jobID string) {
	t.Helper()
	dir := filepath.Join(f.outputDir, jobID)
	if err := validateOutput(dir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Decode all segments and fail if the video isn't 360 pixels high.
	out, err := exec.CommandContext(ctx, f.binary, "-v", "error", "-i", filepath.Join(dir, "index.m3u8"), "-vf", "crop=iw:360:0:0", "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("decode HLS: %v: %s", err, out)
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Fatal("ffprobe is required to inspect output height")
	}
	out, err = exec.CommandContext(ctx, "ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries", "stream=height", "-of", "csv=p=0", filepath.Join(dir, "index.m3u8")).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "360") {
		t.Fatalf("expected 360p: %v: %s", err, out)
	}
}

// Successful audio and silent inputs both produce a complete, decodable HLS VOD.
func TestTranscode(t *testing.T) {
	for _, audio := range []bool{false, true} {
		t.Run(fmt.Sprintf("audio=%v", audio), func(t *testing.T) {
			f := testProcessor(t)
			sample(t, f, audio)
			if err := f.transcode(context.Background(), "sample.mp4", "job-1"); err != nil {
				t.Fatal(err)
			}
			assertPlayable(t, f, "job-1")
			before, err := os.ReadFile(filepath.Join(f.outputDir, "job-1", "index.m3u8"))
			if err != nil {
				t.Fatal(err)
			}
			if err := f.transcode(context.Background(), "sample.mp4", "job-1"); err == nil {
				t.Fatal("overwrote existing output")
			}
			after, _ := os.ReadFile(filepath.Join(f.outputDir, "job-1", "index.m3u8"))
			if string(before) != string(after) {
				t.Fatal("existing playlist changed")
			}
		})
	}
}

// Bad source keys fail without publishing output; FFmpeg failures remove staging.
func TestInvalidSources(t *testing.T) {
	f := testProcessor(t)
	outside := filepath.Join(t.TempDir(), "outside.mp4")
	if err := os.WriteFile(outside, []byte("bad video"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(f.inputDir, "escape.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.inputDir, "corrupt.mp4"), []byte("bad video"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"missing.mp4", "corrupt.mp4", "../outside.mp4", outside, "escape.mp4", "."} {
		if err := f.transcode(context.Background(), key, "bad-job"); err == nil {
			t.Errorf("accepted invalid source %q", key)
		}
	}
	entries, err := os.ReadDir(f.outputDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("left partial output: %v", entries)
	}
}

// A stand-in executable waits indefinitely, allowing cancellation while the child
// really is running, rather than racing against a fast encode finishing first.
func TestCancellationStopsChildAndCleansOutput(t *testing.T) {
	f := testProcessor(t)
	if err := os.WriteFile(filepath.Join(f.inputDir, "sample.mp4"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "started")
	script := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+marker+"'\nexec sleep 30\n"), 0755); err != nil {
		t.Fatal(err)
	}
	f.binary = script
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- f.transcode(ctx, "sample.mp4", "cancelled-job") }()
	deadline := time.After(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("child never started")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("child did not stop")
	}
	entries, err := os.ReadDir(f.outputDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("left partial output: %v", entries)
	}
}

// Three actual worker slots claim independent jobs and publish real FFmpeg output.
// Database objects are isolated in a temporary schema and deleted afterward.
func TestWorkerFFmpegIntegration(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration test")
	}
	f := testProcessor(t)
	sample(t, f, false)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("media_test_%d", time.Now().UnixNano())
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
	// Set search_path on every connection, including connections opened later.
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	migration, err := os.ReadFile("../../migrations/001_initial.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}
	s := &store.Store{Pool: db}
	f.store = s
	f.SetStorage(workerTestStorage{root: f.inputDir})
	var registrations []store.Registration
	for i := 0; i < 3; i++ {
		r, err := s.Register(ctx, uuid.NewString(), "sample.mp4", "sample.mp4")
		if err != nil {
			t.Fatal(err)
		}
		registrations = append(registrations, r)
	}
	started := make(chan struct{}, 3)
	release := make(chan struct{})
	pool := &worker.Pool{Concurrency: 3, PollInterval: 20 * time.Millisecond, Store: s, Process: func(ctx context.Context, job store.Job) error {
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return f.Process(ctx, job)
	}}
	workerCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- pool.Run(workerCtx) }()
	workersStopped := false
	defer func() {
		if workersStopped {
			return
		}
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(7 * time.Second):
			t.Error("workers did not stop")
		}
	}()
	for i := 0; i < 3; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("three processing slots did not start")
		}
	}
	close(release)
	for _, r := range registrations {
		for {
			got, err := s.GetVideo(ctx, r.Video.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Job.Status == "failed" {
				t.Fatalf("job failed: %s", r.Job.ID)
			}
			if got.Job.Status == "succeeded" {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(20 * time.Millisecond):
			}
		}
		assertPlayable(t, f, r.Job.ID)
	}
	// A missing local file must become a failed job, not a false success.
	bad, err := s.Register(ctx, uuid.NewString(), "missing.mp4", "missing.mp4")
	if err != nil {
		t.Fatal(err)
	}
	for {
		got, err := s.GetVideo(ctx, bad.Video.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Job.Status == "succeeded" {
			t.Fatal("missing source was marked succeeded")
		}
		if got.Job.Status == "failed" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	if _, err := os.Stat(filepath.Join(f.outputDir, bad.Job.ID)); !os.IsNotExist(err) {
		t.Fatalf("failed job published output: %v", err)
	}
	// A source storage read failure must flow through Process and make the
	// normally claimed job fail, rather than being recorded as succeeded.
	readFailure, err := s.Register(ctx, uuid.NewString(), "read-error", "read-error")
	if err != nil {
		t.Fatal(err)
	}
	for {
		got, err := s.GetVideo(ctx, readFailure.Video.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Job.Status == "succeeded" {
			t.Fatal("storage read failure was marked succeeded")
		}
		if got.Job.Status == "failed" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		workersStopped = true
	case <-time.After(7 * time.Second):
		t.Fatal("workers did not stop after storage failure")
	}

	// The read failure happened after Process created the source workspace.
	checkWorkspace := func() {
		t.Helper()
		entries, err := os.ReadDir(f.inputDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "sample.mp4" {
			t.Fatalf("source workspace remained: %v", entries)
		}
	}
	checkWorkspace()

	cancelReadStarted := make(chan struct{}, 1)
	f.SetStorage(workerTestStorage{root: f.inputDir, started: cancelReadStarted})
	cancelling, err := s.Register(ctx, uuid.NewString(), "cancelled.mp4", "wait-for-cancel")
	if err != nil {
		t.Fatal(err)
	}
	processCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- f.Process(processCtx, cancelling.Job) }()
	select {
	case <-cancelReadStarted:
	case <-ctx.Done():
		t.Fatal("source read did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled download returned %v", err)
		}
	case <-ctx.Done():
		t.Fatal("cancelled download did not stop")
	}
	checkWorkspace()
}
