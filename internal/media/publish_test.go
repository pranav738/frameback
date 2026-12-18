package media

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type publicationStorage struct {
	keys     []string
	contents map[string]string
	failKey  string
	failure  error
}

func (s *publicationStorage) Get(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}
func (s *publicationStorage) Put(ctx context.Context, key string, body io.Reader, size int64) error {
	s.keys = append(s.keys, key)
	if key == s.failKey {
		return s.failure
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return err
	}
	if int64(len(b)) != size {
		return errors.New("wrong upload size")
	}
	s.contents[key] = string(b)
	return ctx.Err()
}

// Publication preserves playlist references and bytes, with the playlist uploaded
// last. A failed segment or playlist upload must return an error to the worker.
func TestPublish(t *testing.T) {
	for _, fail := range []string{"", "segment_000.ts", "index.m3u8"} {
		t.Run("failure="+fail, func(t *testing.T) {
			dir := t.TempDir()
			job := "test-job"
			output := filepath.Join(dir, job)
			if err := os.Mkdir(output, 0755); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{"segment_000.ts": "first segment", "segment_001.ts": "second segment", "index.m3u8": "#EXTM3U\n#EXTINF:4,\nsegment_000.ts\n#EXTINF:1,\nsegment_001.ts\n#EXT-X-ENDLIST\n"}
			for name, data := range files {
				if err := os.WriteFile(filepath.Join(output, name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			prefix := "processed/" + job + "/360p/"
			failure := errors.New("storage unavailable")
			s := &publicationStorage{contents: map[string]string{}, failure: failure}
			if fail != "" {
				s.failKey = prefix + fail
			}
			f := &FFmpeg{outputDir: dir, objects: s}
			err := f.publish(context.Background(), job)
			if fail != "" {
				if !errors.Is(err, failure) {
					t.Fatalf("expected upload failure, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			want := []string{prefix + "segment_000.ts", prefix + "segment_001.ts", prefix + "index.m3u8"}
			if fail == "segment_000.ts" {
				want = want[:1]
			}
			if !reflect.DeepEqual(s.keys, want) {
				t.Fatalf("upload order: %v, want %v", s.keys, want)
			}
			if fail == "" {
				for name, data := range files {
					if s.contents[prefix+name] != data {
						t.Fatalf("changed contents: %s", name)
					}
				}
			}
		})
	}
}
