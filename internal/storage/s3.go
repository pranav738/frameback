// Package storage adapts the object-storage SDK to application operations.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/s3utils"
)

// S3 shares an SDK client and bucket configuration between callers.
// Request contexts and object keys are passed separately to each operation.
type S3 struct {
	client *minio.Client
	bucket string
}

// ErrObjectNotFound distinguishes a missing published object from storage errors.
var ErrObjectNotFound = errors.New("object not found")

// NewS3 wraps an initialized SDK client. It does not connect or create a bucket;
// main will construct the client, and make storage initializes the local bucket.
func NewS3(client *minio.Client, bucket string) (*S3, error) {
	if client == nil {
		return nil, errors.New("storage client is required")
	}
	if err := s3utils.CheckValidBucketName(bucket); err != nil {
		return nil, fmt.Errorf("storage bucket: %w", err)
	}
	return &S3{client: client, bucket: bucket}, nil
}

// Put stores the reader's bytes at key, waiting for completion or failure.
// Size is the byte count, or -1 for an unknown-length stream.
// The caller owns the reader and must enforce file-size/admission limits.
// A repeated key replaces an existing object unless bucket versioning says otherwise.
func (s *S3) Put(ctx context.Context, key string, body io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if body == nil {
		return errors.New("upload body is required")
	}
	_, err := s.client.PutObject(ctx, s.bucket, key, uploadReader{body}, size, minio.PutObjectOptions{
		// Generic binary metadata: no conversion or encoding is performed.
		ContentType: "application/octet-stream",
		// The unknown-length SDK path buffers one 8 MiB part and uploads sequentially.
		// These settings bound part buffering per upload, not total application memory.
		PartSize:              8 * 1024 * 1024,
		NumThreads:            1,
		ConcurrentStreamParts: false,
	})
	if err != nil {
		return fmt.Errorf("put object %q: %w", key, err)
	}
	return nil
}

// Get opens an object stream. The caller must close it and keep ctx alive until
// reading finishes. Stat forces the SDK's lazy lookup so missing objects fail here;
// later reads can still fail if the connection breaks or the object disappears.
func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	object, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("get object %q: %w", key, err)
	}
	if _, err := object.Stat(); err != nil {
		object.Close()
		return nil, fmt.Errorf("get object %q: %w", key, err)
	}
	return object, nil
}

// GetObject opens a complete object stream and returns its size from the same
// GET response. The caller owns the body and must close it.
func (s *S3) GetObject(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, -1, err
	}
	core := minio.Core{Client: s.client}
	body, info, _, err := core.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, -1, fmt.Errorf("get object %q: %w", key, classifyObjectError(err))
	}
	return body, info.Size, nil
}

// StatObject reads metadata only and does not download the object body.
func (s *S3) StatObject(ctx context.Context, key string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return -1, fmt.Errorf("stat object %q: %w", key, classifyObjectError(err))
	}
	return info.Size, nil
}

func classifyObjectError(err error) error {
	var response minio.ErrorResponse
	if errors.As(err, &response) && (response.Code == "NoSuchKey" || response.Code == "NotFound") {
		return fmt.Errorf("%w: %w", ErrObjectNotFound, err)
	}
	return err
}

// Delete removes a completed object. An absent key is already deleted and succeeds.
// This does not remove incomplete multipart uploads or historical object versions.
func (s *S3) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("delete object %q: %w", key, err)
	}
	return nil
}

// The SDK treats a bare io.ErrUnexpectedEOF as a normal final short part.
// Wrap source errors so a truncated input fails instead of publishing success.
// The wrapper preserves errors.Is and does not buffer or copy the bytes.
type uploadReader struct{ io.Reader }

func (r uploadReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err != nil && err != io.EOF {
		return n, fmt.Errorf("read upload body: %w", err)
	}
	return n, err
}

// AbortIncomplete is for unique per-request keys; never share a key across uploads.
// Use a fresh bounded cleanup context after cancellation.
func (s *S3) AbortIncomplete(ctx context.Context, key string) error {
	if err := s.client.RemoveIncompleteUpload(ctx, s.bucket, key); err != nil {
		return fmt.Errorf("abort incomplete %q: %w", key, err)
	}
	return nil
}
