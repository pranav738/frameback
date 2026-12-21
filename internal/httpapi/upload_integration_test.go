package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"mediaproc/internal/storage"
	"mediaproc/internal/store"
)

func uploadIntegrationStorage(t *testing.T) (*storage.S3, *minio.Client, string) {
	t.Helper()
	endpoint := os.Getenv("TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set TEST_S3_ENDPOINT to run MinIO HTTP upload integration tests")
	}
	env := func(name, fallback string) string {
		if value := os.Getenv(name); value != "" {
			return value
		}
		return fallback
	}
	secure, err := strconv.ParseBool(env("TEST_S3_USE_TLS", "false"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(env("TEST_S3_ACCESS_KEY", "mediaproc-dev"), env("TEST_S3_SECRET_KEY", "local-development-password"), ""), Secure: secure})
	if err != nil {
		t.Fatal(err)
	}
	objects, err := storage.NewS3(client, env("TEST_S3_BUCKET", "recordings"))
	if err != nil {
		t.Fatal(err)
	}
	return objects, client, env("TEST_S3_BUCKET", "recordings")
}

type synchronizedRegistrations struct {
	mu   sync.Mutex
	rows []store.Registration
}

func (s *synchronizedRegistrations) Register(_ context.Context, id, _ string, key string) (store.Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := store.Registration{
		Video: store.Video{ID: id, SourceKey: key},
		Job:   store.Job{ID: "job-" + id},
	}
	s.rows = append(s.rows, row)
	return row, nil
}
func (*synchronizedRegistrations) GetVideo(context.Context, string) (store.Registration, error) {
	return store.Registration{}, errors.New("not used")
}
func (*synchronizedRegistrations) Ping(context.Context) error { return nil }

type recordingObjects struct {
	ObjectStorage
	mu   sync.Mutex
	keys []string
}

func (r *recordingObjects) Put(ctx context.Context, key string, body io.Reader, size int64) error {
	r.mu.Lock()
	r.keys = append(r.keys, key)
	r.mu.Unlock()
	return r.ObjectStorage.Put(ctx, key, body, size)
}

func (r *recordingObjects) recordedKeys() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.keys...)
}

// Reaching this reader means the first sequential MinIO part was sent.
type uploadInterrupt struct {
	ready   chan struct{}
	release chan struct{}
	cancel  context.CancelFunc
	once    sync.Once
}

func (r *uploadInterrupt) Read([]byte) (int, error) {
	r.once.Do(func() { close(r.ready) })
	<-r.release
	r.cancel()
	return 0, context.Canceled
}

func TestInterruptedHTTPUploadCleansMinIOWithFreshContext(t *testing.T) {
	baseObjects, client, bucket := uploadIntegrationStorage(t)
	objects := &recordingObjects{ObjectStorage: baseObjects}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	const partSize = 8 * 1024 * 1024
	header := "--boundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"interrupted.mp4\"\r\n\r\n"
	requestCtx, interrupt := context.WithCancel(ctx)
	defer interrupt()
	source := &uploadInterrupt{ready: make(chan struct{}), release: make(chan struct{}), cancel: interrupt}
	releaseSource := sync.OnceFunc(func() { close(source.release) })
	body := io.MultiReader(strings.NewReader(header), io.LimitReader(zeroReader{}, partSize+1024), source)
	db := &fakeVideoStore{}
	r := httptest.NewRequest("POST", "/v1/uploads", body).WithContext(requestCtx)
	r.Header.Set("Content-Type", "multipart/form-data; boundary=boundary")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		(&API{Store: db, Objects: objects}).Handler().ServeHTTP(w, r)
		close(done)
	}()

	t.Cleanup(func() {
		releaseSource()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Error("interrupted upload handler did not stop")
		}
		cleanCtx, done := context.WithTimeout(context.Background(), 15*time.Second)
		defer done()
		for _, key := range objects.recordedKeys() {
			if err := objects.AbortIncomplete(cleanCtx, key); err != nil {
				t.Error(err)
			}
			if err := objects.Delete(cleanCtx, key); err != nil {
				t.Error(err)
			}
		}
	})

	select {
	case <-source.ready:
	case <-done:
		t.Fatalf("handler exited before sending the first part: %d %s", w.Code, w.Body)
	case <-ctx.Done():
		t.Fatal("upload did not finish sending its first part")
	}
	keys := objects.recordedKeys()
	if len(keys) != 1 {
		t.Fatalf("storage saw keys %v", keys)
	}
	key := keys[0]
	// Confirm that MinIO accepted the first part before interrupting the HTTP
	// request. ListObjectParts checks the actual uploaded part, not just the
	// multipart upload's presence.
	core := minio.Core{Client: client}
	foundPart := false
	for upload := range client.ListIncompleteUploads(ctx, bucket, key, true) {
		if upload.Err != nil {
			t.Fatal(upload.Err)
		}
		if upload.Key == key {
			parts, err := core.ListObjectParts(ctx, bucket, key, upload.UploadID, 0, 1000)
			if err != nil {
				t.Fatal(err)
			}
			foundPart = len(parts.ObjectParts) == 1 && parts.ObjectParts[0].Size == partSize
		}
	}
	if !foundPart {
		t.Fatal("MinIO did not report an uploaded first part before interruption")
	}
	releaseSource()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("interrupted upload handler did not return")
	}
	if w.Code != 408 {
		t.Fatalf("status %d, body %s", w.Code, w.Body.String())
	}
	if db.calls != 0 {
		t.Fatalf("interrupted upload registered %d jobs", db.calls)
	}
	// The handler's request context is cancelled. A fresh context must still
	// remove the multipart upload and leave no completed object.
	verify, verifyCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer verifyCancel()
	for upload := range client.ListIncompleteUploads(verify, bucket, key, true) {
		if upload.Err != nil {
			t.Fatal(upload.Err)
		}
		if upload.Key == key {
			t.Fatalf("incomplete upload remains after cleanup: %+v", upload)
		}
	}
	if _, err := client.StatObject(verify, bucket, key, minio.StatObjectOptions{}); minio.ToErrorResponse(err).Code != "NoSuchKey" {
		t.Fatalf("interrupted upload left completed object %q: %v", key, err)
	}
}

func TestUploadStorageAndCleanupFailuresDoNotRegister(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cleanupFails bool
	}{
		{"storage write", false},
		{"storage write and cleanup", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects := &failingUploadObjects{}
			if tc.cleanupFails {
				objects.cleanupErr = errors.New("cleanup failed")
			}
			db := &fakeVideoStore{}
			var body bytes.Buffer
			m := multipart.NewWriter(&body)
			file, _ := m.CreateFormFile("file", "failed.mp4")
			_, _ = file.Write([]byte("video"))
			_ = m.Close()
			r := httptest.NewRequest("POST", "/v1/uploads", &body)
			r.Header.Set("Content-Type", m.FormDataContentType())
			w := httptest.NewRecorder()
			(&API{Store: db, Objects: objects}).Handler().ServeHTTP(w, r)
			if w.Code != http.StatusBadGateway || db.calls != 0 {
				t.Fatalf("status %d, registrations %d, response %s", w.Code, db.calls, w.Body.String())
			}
			if objects.abortCalls != 1 || objects.deleteCalls != 1 {
				t.Fatalf("cleanup calls: abort=%d delete=%d", objects.abortCalls, objects.deleteCalls)
			}
		})
	}
}

type failingUploadObjects struct {
	cleanupErr              error
	abortCalls, deleteCalls int
}

func (*failingUploadObjects) Put(context.Context, string, io.Reader, int64) error {
	return errors.New("write failed")
}
func (f *failingUploadObjects) AbortIncomplete(context.Context, string) error {
	f.abortCalls++
	return f.cleanupErr
}
func (f *failingUploadObjects) Delete(context.Context, string) error {
	f.deleteCalls++
	return f.cleanupErr
}

func TestParallelSuccessfulUploadsUseDistinctMinIOKeys(t *testing.T) {
	baseObjects, client, bucket := uploadIntegrationStorage(t)
	objects := &recordingObjects{ObjectStorage: baseObjects}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		for _, key := range objects.recordedKeys() {
			if err := objects.Delete(ctx, key); err != nil {
				t.Error(err)
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	db := &synchronizedRegistrations{}
	handler := (&API{Store: db, Objects: objects}).Handler()
	const count = 4
	responses := make([]*httptest.ResponseRecorder, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		file, _ := m.CreateFormFile("file", fmt.Sprintf("parallel-%d.mp4", i))
		_, _ = file.Write([]byte(fmt.Sprintf("video-%d", i)))
		_ = m.Close()
		r := httptest.NewRequest("POST", "/v1/uploads", &body).WithContext(ctx)
		r.Header.Set("Content-Type", m.FormDataContentType())
		responses[i] = httptest.NewRecorder()
		wg.Add(1)
		go func() {
			defer wg.Done()
			handler.ServeHTTP(responses[i], r)
		}()
	}
	wg.Wait()
	if len(db.rows) != count {
		t.Fatalf("registered %d jobs", len(db.rows))
	}
	seen := map[string]bool{}
	for i, response := range responses {
		if response.Code != 201 {
			t.Fatalf("response %d: status %d body %s", i, response.Code, response.Body.String())
		}
	}
	for _, row := range db.rows {
		id, key := row.Video.ID, row.Video.SourceKey
		if seen[key] {
			t.Fatalf("duplicate object key %q", key)
		}
		seen[key] = true
		if id == "" || key != "originals/"+id+"/source" {
			t.Fatalf("registration id/key mismatch: %q %q", id, key)
		}
		info, err := client.StatObject(ctx, bucket, key, minio.StatObjectOptions{})
		if err != nil || info.Size == 0 {
			t.Fatalf("object %q missing or empty: info=%+v err=%v", key, info, err)
		}
	}
}
