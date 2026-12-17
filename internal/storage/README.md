# Storage adapter: Put

Only `Put` is implemented. API/worker integration and the application's `Get` and
`Delete` methods come later. This package does not read environment variables.

The caller constructs a `*minio.Client` with endpoint, credentials and TLS settings,
then calls `storage.NewS3(client, bucket)`. Construction validates the bucket name
but does not contact storage or create it. `make storage` creates the local bucket.

`Put(ctx, key, body)` uploads bytes from an `io.Reader` to the configured bucket.
It waits for completion, returns nil on success, and wraps SDK errors with `%w`
so callers can still use `errors.Is` and inspect storage errors. The caller owns
and closes the source, generates unique keys, and enforces size/admission limits.
Reusing a key can replace its object; this method does not provide idempotency.

The SDK receives size `-1` because the reader's total size is unknown. This selects
its streaming multipart path. Options explicitly specify:

- `ContentType: application/octet-stream`: generic binary metadata; bytes unchanged.
- `PartSize: 8 MiB`: one part buffer, reused while reading/uploading sequentially.
- `NumThreads: 1` and `ConcurrentStreamParts: false`: no parallel part pipeline.

Eight MiB is a part-buffer budget per active upload, not total process memory,
not a maximum file size, and not a bound on concurrent incoming requests. No
io.Pipe or custom byte channel is used. The SDK may wait to fill a part before
sending it, so streaming does not mean every received byte is forwarded instantly.

The pinned SDK release supports this repository's Go 1.22 baseline. It attempts
multipart abort on failure. When the context is cancelled, its abort request also
uses that cancelled context and may leave incomplete parts. This does not publish
a completed object; cancellation cleanup/reconciliation must be addressed before
wiring production uploads. No completed object is blindly deleted on errors. Source-reader errors are
wrapped before entering the SDK so io.ErrUnexpectedEOF cannot be mistaken for a
normal final short part. That wrapper adds no byte buffering.
Cancellation also cannot unblock an arbitrary reader that ignores cancellation;
HTTP source-reader lifetime belongs to the future upload handler.

## Run tests

```sh
make storage
TEST_S3_ENDPOINT=localhost:9000 go test ./internal/storage -count=1 -v
```

Tests default to the local development credentials and recordings bucket. Override
with TEST_S3_BUCKET, TEST_S3_ACCESS_KEY, TEST_S3_SECRET_KEY and TEST_S3_USE_TLS if
needed. They write unique adapter-tests/ keys, verify stored bytes/metadata with
the raw SDK, and clean their completed/incomplete uploads afterward. They never
remove the bucket or unrelated keys. Network tests skip without TEST_S3_ENDPOINT.
