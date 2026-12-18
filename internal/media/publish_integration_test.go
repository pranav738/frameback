package media

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"mediaproc/internal/storage"
)

// Encode a real short video, publish it to MinIO, download every referenced file
// into a different directory, and decode that retrieved HLS. Test objects are removed.
func TestPublishIntegration(t *testing.T) {
	endpoint := os.Getenv("TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set TEST_S3_ENDPOINT to run MinIO publication integration")
	}
	for _, name := range []string{"ENDPOINT", "BUCKET", "ACCESS_KEY", "SECRET_KEY", "USE_TLS"} {
		value := os.Getenv("TEST_S3_" + name)
		if value != "" {
			t.Setenv("S3_"+name, value)
		}
	}
	f := testProcessor(t)
	sample(t, f, true)
	objects, err := storage.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	f.SetStorage(objects)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	job := uuid.NewString()
	if err := f.transcode(ctx, "sample.mp4", job); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(f.outputDir, job))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		for _, entry := range entries {
			if err := objects.Delete(cleanup, "processed/"+job+"/360p/"+entry.Name()); err != nil {
				t.Error(err)
			}
		}
	})
	if err := f.publish(ctx, job); err != nil {
		t.Fatal(err)
	}
	retrieved := t.TempDir()
	for _, entry := range entries {
		body, err := objects.Get(ctx, "processed/"+job+"/360p/"+entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(body)
		body.Close()
		if err != nil {
			t.Fatal(err)
		}
		original, err := os.ReadFile(filepath.Join(f.outputDir, job, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != string(original) {
			t.Fatalf("retrieved bytes differ: %s", entry.Name())
		}
		if err := os.WriteFile(filepath.Join(retrieved, entry.Name()), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.CommandContext(ctx, f.binary, "-v", "error", "-xerror", "-nostdin", "-i", filepath.Join(retrieved, "index.m3u8"), "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("decode retrieved HLS: %v: %s", err, out)
	}
}
