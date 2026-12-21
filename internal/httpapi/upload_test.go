package httpapi

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"io"
	"mediaproc/internal/store"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeObjects struct{ deleted, aborted bool }

func (f *fakeObjects) Put(_ context.Context, _ string, r io.Reader, _ int64) error {
	_, err := io.Copy(io.Discard, r)
	return err
}
func (f *fakeObjects) Delete(context.Context, string) error          { f.deleted = true; return nil }
func (f *fakeObjects) AbortIncomplete(context.Context, string) error { f.aborted = true; return nil }

// Small limits exercise exact-limit and overflow behavior without allocating a large payload.
func TestFileReaderLimit(t *testing.T) {
	for _, size := range []int{3, 4, 5} {
		r := &fileReader{source: strings.NewReader(strings.Repeat("x", size)), remaining: 4}
		got, err := io.ReadAll(r)
		if size > 4 {
			if !errors.Is(err, errFileTooLarge) {
				t.Fatal(err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		if len(got) > 4 {
			t.Fatal("read beyond limit")
		}
	}
}

// Uploads rejected after storing bytes must remove the object and never reach SQL.
func TestRejectedUploadCleanup(t *testing.T) {
	for _, test := range []string{"empty file", "extra field", "extra file"} {
		t.Run(test, func(t *testing.T) {
			var body bytes.Buffer
			form := multipart.NewWriter(&body)
			first, err := form.CreateFormFile("file", "sample.mp4")
			if err != nil {
				t.Fatal(err)
			}
			if test != "empty file" {
				if _, err := io.WriteString(first, "video"); err != nil {
					t.Fatal(err)
				}
			}
			switch test {
			case "extra field":
				if err := form.WriteField("unexpected", "field"); err != nil {
					t.Fatal(err)
				}
			case "extra file":
				second, err := form.CreateFormFile("file", "second.mp4")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(second, "another video"); err != nil {
					t.Fatal(err)
				}
			}
			if err := form.Close(); err != nil {
				t.Fatal(err)
			}
			objects := &fakeObjects{}
			db := &fakeVideoStore{}
			api := &API{Store: db, Objects: objects}
			request := httptest.NewRequest("POST", "/v1/uploads", &body)
			request.Header.Set("Content-Type", form.FormDataContentType())
			response := httptest.NewRecorder()
			api.Handler().ServeHTTP(response, request)
			if response.Code != 400 || !objects.deleted || !objects.aborted || db.calls != 0 {
				t.Fatalf("status %d, cleanup %+v, registrations %d", response.Code, objects, db.calls)
			}
		})
	}
}

// Framing/trailing bytes are allowed within the total 1025 MiB request budget.
// Generate large epilogues as a stream instead of allocating a giant byte slice.
func TestUploadRequestLimit(t *testing.T) {
	var encoded bytes.Buffer
	m := multipart.NewWriter(&encoded)
	file, _ := m.CreateFormFile("file", "sample.mp4")
	file.Write([]byte("video"))
	m.Close()
	for _, tc := range []struct {
		name   string
		extra  int64
		status int
	}{
		{"over 1 MiB framing is allowed", 1024*1024 + 1, 201},
		{"exact request limit", maxRequestBytes - int64(encoded.Len()), 201},
		{"request limit plus one", maxRequestBytes - int64(encoded.Len()) + 1, 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := io.MultiReader(bytes.NewReader(encoded.Bytes()), io.LimitReader(zeroReader{}, tc.extra))
			objects := &fakeObjects{}
			db := &fakeVideoStore{}
			r := httptest.NewRequest("POST", "/v1/uploads", body)
			r.Header.Set("Content-Type", m.FormDataContentType())
			w := httptest.NewRecorder()
			(&API{Store: db, Objects: objects}).Handler().ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("got %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if tc.status == 201 && (db.calls != 1 || objects.deleted) {
				t.Fatal("valid upload was not registered")
			}
			if tc.status == 413 && (db.calls != 0 || !objects.deleted) {
				t.Fatal("oversized request was not rejected/cleaned")
			}
		})
	}
}

type blockingObjects struct {
	fakeObjects
	entered chan struct{}
	release chan struct{}
}

func (f *blockingObjects) Delete(context.Context, string) error          { return nil }
func (f *blockingObjects) AbortIncomplete(context.Context, string) error { return nil }
func (f *blockingObjects) Put(ctx context.Context, _ string, r io.Reader, _ int64) error {
	f.entered <- struct{}{}
	select {
	case <-f.release:
		return errors.New("simulated storage failure")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Four accepted uploads hold capacity; a fifth is rejected without touching storage.
func TestUploadAdmission(t *testing.T) {
	objects := &blockingObjects{entered: make(chan struct{}, 4), release: make(chan struct{})}
	handler := (&API{Objects: objects}).Handler()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var encoded bytes.Buffer
	m := multipart.NewWriter(&encoded)
	f, _ := m.CreateFormFile("file", "sample.mp4")
	f.Write([]byte("video"))
	m.Close()
	payload := append([]byte(nil), encoded.Bytes()...)
	done := make(chan struct{}, 4)
	for i := 0; i < 4; i++ {
		go func() {
			r := httptest.NewRequest("POST", "/v1/uploads", bytes.NewReader(payload))
			r = r.WithContext(ctx)
			r.Header.Set("Content-Type", m.FormDataContentType())
			handler.ServeHTTP(httptest.NewRecorder(), r)
			done <- struct{}{}
		}()
	}
	for i := 0; i < 4; i++ {
		select {
		case <-objects.entered:
		case <-ctx.Done():
			t.Fatal("uploads did not enter storage")
		}
	}
	r := httptest.NewRequest("POST", "/v1/uploads", bytes.NewReader(payload))
	r.Header.Set("Content-Type", m.FormDataContentType())
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	close(objects.release)
	for i := 0; i < 4; i++ {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("uploads did not exit")
		}
	}
	if w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("status %d", w.Code)
	}
}

type fakeVideoStore struct {
	calls         int
	id, name, key string
	err           error
}

func (s *fakeVideoStore) Register(_ context.Context, id, name, key string) (store.Registration, error) {
	s.calls++
	s.id, s.name, s.key = id, name, key
	return store.Registration{Video: store.Video{ID: id}, Job: store.Job{ID: "job-id"}}, s.err
}
func (s *fakeVideoStore) GetVideo(context.Context, string) (store.Registration, error) {
	return store.Registration{}, errors.New("not used")
}
func (s *fakeVideoStore) Ping(context.Context) error { return nil }

// Registration errors retain the original. We accept possible orphan files
// rather than classifying database commit outcomes.
func TestUploadRegistration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		status  int
		deleted bool
	}{
		{"success", nil, 201, false},
		{"database failure", errors.New("SQL failure"), 500, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			m := multipart.NewWriter(&b)
			f, _ := m.CreateFormFile("file", "sample.mp4")
			f.Write([]byte("video"))
			m.Close()
			objects := &fakeObjects{}
			db := &fakeVideoStore{err: tc.err}
			r := httptest.NewRequest("POST", "/v1/uploads", &b)
			r.Header.Set("Content-Type", m.FormDataContentType())
			w := httptest.NewRecorder()
			(&API{Store: db, Objects: objects}).Handler().ServeHTTP(w, r)
			if w.Code != tc.status || objects.deleted != tc.deleted || db.calls != 1 {
				t.Fatalf("status %d cleanup%v calls%d", w.Code, objects.deleted, db.calls)
			}
			if _, err := uuid.Parse(db.id); err != nil {
				t.Fatal(err)
			}
			if db.key != "originals/"+db.id+"/source" || db.name != "sample.mp4" {
				t.Fatalf("registration %+v", db)
			}
			if tc.status == 201 && w.Header().Get("Location") != "/v1/videos/"+db.id {
				t.Fatal("bad Location")
			}
		})
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// Exercise real handler/parser limits at the production boundary without a giant
// in-memory payload. Unknown Content-Length must not bypass the extra-byte probe.
func TestUploadProductionFileLimit(t *testing.T) {
	for _, size := range []int64{maxFileBytes, maxFileBytes + 1} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			header := "--boundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"sample.mp4\"\r\nContent-Type: application/octet-stream\r\n\r\n"
			body := io.MultiReader(strings.NewReader(header), io.LimitReader(zeroReader{}, size), strings.NewReader("\r\n--boundary--\r\n"))
			r := httptest.NewRequest("POST", "/v1/uploads", body)
			r.ContentLength = -1
			r.Header.Set("Content-Type", "multipart/form-data; boundary=boundary")
			objects := &fakeObjects{}
			db := &fakeVideoStore{}
			w := httptest.NewRecorder()
			(&API{Store: db, Objects: objects}).Handler().ServeHTTP(w, r)
			if size == maxFileBytes {
				if w.Code != 201 || db.calls != 1 || objects.deleted {
					t.Fatalf("exact limit: status%d calls%d deleted%v", w.Code, db.calls, objects.deleted)
				}
			} else {
				if w.Code != 413 || db.calls != 0 || !objects.deleted {
					t.Fatalf("overflow: status%d calls%d deleted%v", w.Code, db.calls, objects.deleted)
				}
			}
		})
	}
}

// An interrupted multipart source is malformed input, not an object-store outage.
func TestTruncatedUpload(t *testing.T) {
	body := "--boundary\r\nContent-Disposition: form-data; name=\"file\"; filename=\"sample.mp4\"\r\n\r\nvideo bytes without terminating boundary"
	objects := &fakeObjects{}
	db := &fakeVideoStore{}
	r := httptest.NewRequest("POST", "/v1/uploads", strings.NewReader(body))
	r.Header.Set("Content-Type", "multipart/form-data; boundary=boundary")
	w := httptest.NewRecorder()
	(&API{Store: db, Objects: objects}).Handler().ServeHTTP(w, r)
	if w.Code != 400 || db.calls != 0 || !objects.deleted {
		t.Fatalf("status%d calls%d cleanup%v", w.Code, db.calls, objects.deleted)
	}
}
