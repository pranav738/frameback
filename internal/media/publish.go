package media

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// publish uploads referenced segments first and the playlist last. Process only
// returns success afterward, so the pool cannot mark an unpublished job succeeded.
// Partial objects and local output are retained on error for later cleanup work.
func (f *FFmpeg) publish(ctx context.Context, jobID string) error {
	if !filepath.IsLocal(jobID) || filepath.Base(jobID) != jobID || jobID == "." {
		return fmt.Errorf("invalid output job ID")
	}
	dir := filepath.Join(f.outputDir, jobID)
	if err := validateOutput(dir); err != nil {
		return err
	}
	playlist, err := os.ReadFile(filepath.Join(dir, "index.m3u8"))
	if err != nil {
		return err
	}
	var names []string
	for _, line := range strings.Split(string(playlist), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			names = append(names, line)
		}
	}
	names = append(names, "index.m3u8")
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		file, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		info, err := file.Stat()
		if err != nil {
			file.Close()
			return err
		}
		key := path.Join("processed", jobID, "360p", name)
		uploadErr := f.objects.Put(ctx, key, file, info.Size())
		closeErr := file.Close()
		if uploadErr != nil {
			return fmt.Errorf("publish %s: %w", name, uploadErr)
		}
		if closeErr != nil {
			return closeErr
		}
	}
	slog.Info("HLS stored in object storage", "job_id", jobID, "manifest_key", path.Join("processed", jobID, "360p", "index.m3u8"))
	return nil
}
