// Package media converts local source files into playable HLS output.
package media

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"mediaproc/internal/store"
)

// ObjectStorage is the worker's source reader and output publisher.
type ObjectStorage interface {
	Get(context.Context, string) (io.ReadCloser, error)
	Put(context.Context, string, io.Reader, int64) error
}

// FFmpeg supplies the pool's processing function. Each call starts a separate
// FFmpeg child process; it shares only immutable configuration with other calls.
type FFmpeg struct {
	objects   ObjectStorage
	store     *store.Store
	binary    string
	inputDir  string
	outputDir string
}

// NewFFmpeg checks prerequisites once, before workers begin claiming jobs.
func NewFFmpeg(s *store.Store, inputDir, outputDir string) (*FFmpeg, error) {
	binary, err := exec.LookPath("ffmpeg")
	if err != nil {
		return nil, fmt.Errorf("find ffmpeg on PATH: %w", err)
	}
	inputDir, err = filepath.EvalSymlinks(inputDir)
	if err != nil {
		return nil, fmt.Errorf("input directory: %w", err)
	}
	inputDir, err = filepath.Abs(inputDir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(inputDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("input path is not a directory")
	}
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}
	outputDir, err = filepath.EvalSymlinks(outputDir)
	if err != nil {
		return nil, err
	}
	outputDir, err = filepath.Abs(outputDir)
	if err != nil {
		return nil, err
	}
	return &FFmpeg{store: s, binary: binary, inputDir: inputDir, outputDir: outputDir}, nil
}

// Process keeps the existing pool callback signature. The database lookup ends
// before FFmpeg starts, so encoding does not occupy a database connection.
func (f *FFmpeg) Process(ctx context.Context, job store.Job) error {
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	registration, err := f.store.GetVideo(lookupCtx, job.VideoID)
	cancel()
	if err != nil {
		return fmt.Errorf("load source metadata: %w", err)
	}
	if f.objects == nil {
		return f.transcode(ctx, registration.Video.SourceKey, job.ID)
	}
	downloadCtx, done := context.WithTimeout(ctx, 15*time.Minute)
	defer done()
	body, err := f.objects.Get(downloadCtx, registration.Video.SourceKey)
	if err != nil {
		return fmt.Errorf("download original: %w", err)
	}
	defer body.Close()
	dir, err := os.MkdirTemp(f.inputDir, "source-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file, err := os.Create(filepath.Join(dir, "source"))
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(file, io.LimitReader(body, 1024*1024*1024+1))
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > 1024*1024*1024 {
		return fmt.Errorf("stored source exceeds 1 GiB")
	}
	if err := body.Close(); err != nil {
		return err
	}
	done()
	relative, err := filepath.Rel(f.inputDir, filepath.Join(dir, "source"))
	if err != nil {
		return err
	}
	if err := f.transcode(ctx, relative, job.ID); err != nil {
		return err
	}
	publishCtx, cancelPublish := context.WithTimeout(ctx, 15*time.Minute)
	defer cancelPublish()
	return f.publish(publishCtx, job.ID)
}

func (f *FFmpeg) sourcePath(key string) (string, error) {
	if !filepath.IsLocal(key) {
		return "", fmt.Errorf("source_key must be a relative path within the input directory")
	}
	path, err := filepath.EvalSymlinks(filepath.Join(f.inputDir, key))
	if err != nil {
		return "", fmt.Errorf("resolve source: %w", err)
	}
	relative, err := filepath.Rel(f.inputDir, path)
	if err != nil || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("source escapes input directory")
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("source must be a regular file")
	}
	return path, nil
}

func (f *FFmpeg) transcode(ctx context.Context, key, jobID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	input, err := f.sourcePath(key)
	if err != nil {
		return err
	}
	if !filepath.IsLocal(jobID) || filepath.Base(jobID) != jobID || jobID == "." {
		return fmt.Errorf("invalid job ID for output directory")
	}
	finalDir := filepath.Join(f.outputDir, jobID)
	if _, err := os.Lstat(finalDir); err == nil {
		return fmt.Errorf("output already exists for job %s", jobID)
	} else if !os.IsNotExist(err) {
		return err
	}
	temporary, err := os.MkdirTemp(f.outputDir, "."+jobID+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)

	// Fixed frame rate and keyframe spacing align roughly four-second segments.
	// Optional audio mapping also accepts silent videos. No shell is involved.
	args := []string{
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-protocol_whitelist", "file", "-threads", "1", "-i", input,
		"-map", "0:v:0", "-map", "0:a:0?",
		"-filter_threads", "1", "-vf", "fps=24,scale=w=trunc(360*dar/2)*2:h=360,setsar=1",
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p",
		"-threads", "4", "-g", "96", "-keyint_min", "96", "-sc_threshold", "0", "-flags", "+cgop",
		"-c:a", "aac", "-b:a", "128k",
		"-f", "hls", "-hls_time", "4", "-hls_playlist_type", "vod",
		"-hls_flags", "independent_segments", "-hls_segment_filename", "segment_%03d.ts", "index.m3u8",
	}
	cmd := exec.CommandContext(ctx, f.binary, args...)
	cmd.Dir = temporary
	var diagnostics diagnosticTail
	cmd.Stderr = &diagnostics
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("ffmpeg cancelled: %w", ctx.Err())
		}
		return fmt.Errorf("ffmpeg failed: %w: %s", err, diagnostics.data)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateOutput(temporary); err != nil {
		return err
	}
	// Claiming prevents two workers processing this job in the supported workflow.
	// Recheck rather than overwrite any pre-existing output from an earlier attempt.
	if _, err := os.Lstat(finalDir); err == nil {
		return fmt.Errorf("output already exists for job %s", jobID)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(temporary, finalDir); err != nil {
		return fmt.Errorf("publish HLS directory: %w", err)
	}
	slog.Info("local HLS completed", "job_id", jobID, "playlist", filepath.Join(finalDir, "index.m3u8"))
	return nil
}

// validateOutput ensures success has produced a finished playlist and actual
// segments before we publish the directory and allow the job to succeed.
func validateOutput(dir string) error {
	playlist, err := os.ReadFile(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		return fmt.Errorf("read output playlist: %w", err)
	}
	if !strings.HasPrefix(string(playlist), "#EXTM3U") || !strings.Contains(string(playlist), "#EXT-X-ENDLIST") {
		return fmt.Errorf("incomplete HLS playlist")
	}
	segments := 0
	for _, line := range strings.Split(string(playlist), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !filepath.IsLocal(line) || filepath.Base(line) != line {
			return fmt.Errorf("invalid segment path")
		}
		info, err := os.Stat(filepath.Join(dir, line))
		if err != nil {
			return fmt.Errorf("missing segment: %w", err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return fmt.Errorf("empty or invalid segment")
		}
		segments++
	}
	if segments == 0 {
		return fmt.Errorf("playlist contains no segments")
	}
	return nil
}

// Keep only the last 64 KiB of stderr, even for a long or failing encode.
type diagnosticTail struct{ data []byte }

func (d *diagnosticTail) Write(p []byte) (int, error) {
	n := len(p)
	const limit = 64 * 1024
	if len(p) >= limit {
		d.data = append(d.data[:0], p[len(p)-limit:]...)
	} else {
		if extra := len(d.data) + len(p) - limit; extra > 0 {
			d.data = d.data[extra:]
		}
		d.data = append(d.data, p...)
	}
	return n, nil
}

// SetStorage configures source reads and output writes before workers start.
func (f *FFmpeg) SetStorage(objects ObjectStorage) { f.objects = objects }
