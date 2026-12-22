package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// These tests use the real SDK and MinIO. Raw SDK reads/removals are verification
// tools for independent checks and cleanup, alongside adapter Get/Delete tests.
func integrationStorage(t *testing.T) (*S3, *minio.Client, context.Context, string) {
	t.Helper()
	endpoint := os.Getenv("TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set TEST_S3_ENDPOINT to run MinIO integration tests")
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
	s, err := NewS3(client, env("TEST_S3_BUCKET", "recordings"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	key := fmt.Sprintf("adapter-tests/%d/%s", time.Now().UnixNano(), t.Name())
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		// Also remove incomplete parts, including those left by cancelled SDK requests.
		if err := client.RemoveIncompleteUpload(cleanup, s.bucket, key); err != nil {
			t.Error(err)
		}
		if err := client.RemoveObject(cleanup, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
			t.Error(err)
		}
	})
	return s, client, ctx, key
}

// A payload larger than one configured part exercises actual multipart completion.
func TestPutIntegration(t *testing.T) {
	s, client, ctx, key := integrationStorage(t)
	payload := bytes.Repeat([]byte("abcdefgh"), 1024*1024+3)
	if err := s.Put(ctx, key, bytes.NewReader(payload), -1); err != nil {
		t.Fatal(err)
	}
	object, err := client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer object.Close()
	got, err := io.ReadAll(object)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatal("stored bytes differ from input")
	}
	info, err := object.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info.Size != int64(len(payload)) || info.ContentType != "application/octet-stream" {
		t.Fatalf("unexpected metadata: %+v", info)
	}
}

type brokenReader struct{ err error }

func (r brokenReader) Read([]byte) (int, error) { return 0, r.err }

// Fail after one part has uploaded; the SDK must abort without publishing an object.
func TestPutReaderFailureIntegration(t *testing.T) {
	for _, sourceErr := range []error{errors.New("source failed"), io.ErrUnexpectedEOF} {
		t.Run(sourceErr.Error(), func(t *testing.T) {
			s, client, ctx, key := integrationStorage(t)
			reader := io.MultiReader(io.LimitReader(repeatReader{}, 8*1024*1024), brokenReader{sourceErr})
			if err := s.Put(ctx, key, reader, -1); !errors.Is(err, sourceErr) {
				t.Fatalf("expected source error, got %v", err)
			}
			_, err := client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
			if minio.ToErrorResponse(err).Code != "NoSuchKey" {
				t.Fatalf("expected no completed object, got %v", err)
			}
			for upload := range client.ListIncompleteUploads(ctx, s.bucket, key, true) {
				if upload.Err != nil {
					t.Fatal(upload.Err)
				}
				if upload.Key == key {
					t.Fatal("reader failure left multipart upload")
				}
			}
		})
	}
}

// Feed one part, then cancel. This checks cancellation during an upload rather
// than just passing an already-cancelled context before any storage operation.
func TestPutCancellationIntegration(t *testing.T) {
	s, client, ctx, key := integrationStorage(t)
	uploadCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader := io.MultiReader(io.LimitReader(repeatReader{}, 8*1024*1024), cancelReader{cancel})
	if err := s.Put(uploadCtx, key, reader, -1); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	_, err := client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if minio.ToErrorResponse(err).Code != "NoSuchKey" {
		t.Fatalf("expected no completed object, got %v", err)
	}
	// SDK abort uses the cancelled context and may leave incomplete parts. Cleanup
	// above uses a fresh context. Production reconciliation is a later feature.
}

type repeatReader struct{}

func (repeatReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type cancelReader struct{ cancel context.CancelFunc }

func (r cancelReader) Read([]byte) (int, error) { r.cancel(); return 0, context.Canceled }

// Cancellation is checked before contacting storage or consuming source bytes.
func TestPutAlreadyCancelled(t *testing.T) {
	client, err := minio.New("localhost:9000", &minio.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewS3(client, "recordings")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Put(ctx, "unused", strings.NewReader("unused"), -1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// Read the uploaded bytes through our adapter, then delete twice. An absent key
// must fail Get immediately (not only at Read) but remain safe to Delete again.
func TestGetAndDeleteIntegration(t *testing.T) {
	s, _, ctx, key := integrationStorage(t)
	payload := "bytes returned through the storage adapter"
	if err := s.Put(ctx, key, strings.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatal(err)
	}
	body, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatalf("got %q, want %q", got, payload)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := s.Delete(ctx, key); err != nil {
			t.Fatalf("delete %d: %v", i+1, err)
		}
		body, err := s.Get(ctx, key)
		if body != nil {
			body.Close()
			t.Fatal("missing key returned a stream")
		}
		var response minio.ErrorResponse
		if !errors.As(err, &response) || response.Code != "NoSuchKey" {
			t.Fatalf("expected wrapped NoSuchKey, got %v", err)
		}
	}
}

func TestMediaMissingObjectPreservesStorageError(t *testing.T) {
	err := classifyObjectError(minio.ErrorResponse{Code: "NoSuchKey"})
	var response minio.ErrorResponse
	if !errors.Is(err, ErrObjectNotFound) || !errors.As(err, &response) || response.Code != "NoSuchKey" {
		t.Fatalf("expected both missing-object sentinel and MinIO error, got %v", err)
	}
}

// Cancelling before a read/delete must preserve the object and return a context
// error; the same key remains readable through a fresh active context.
func TestGetAndDeleteCancelledIntegration(t *testing.T) {
	s, _, ctx, key := integrationStorage(t)
	if err := s.Put(ctx, key, strings.NewReader("keep me"), 7); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	body, err := s.Get(cancelled, key)
	if body != nil {
		body.Close()
		t.Fatal("cancelled Get returned a stream")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Get: %v", err)
	}
	if err := s.Delete(cancelled, key); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete: %v", err)
	}
	body, err = s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	got, err := io.ReadAll(body)
	if err != nil || string(got) != "keep me" {
		t.Fatalf("cancelled delete changed object: %q, %v", got, err)
	}
}
