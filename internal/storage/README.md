# Storage adapter

`Put`, `Get`, `Delete` and `AbortIncomplete` are implemented and used by the API
and worker. This package does not read environment variables.

The caller constructs a `*minio.Client` with endpoint, credentials and TLS settings,
then calls `storage.NewS3(client, bucket)`. Construction validates the bucket name
but does not contact storage or create it. `make storage` creates the local bucket.

`Put(ctx, key, body, size)` uploads bytes from an `io.Reader` to the configured
bucket. `size` is the known byte count or `-1` for an unknown-length stream. It
waits for completion, returns nil on success, and wraps SDK errors with `%w` so
callers can still use `errors.Is` and inspect storage errors. The caller owns and
closes the source, generates unique keys, and enforces size/admission limits.
Reusing a key can replace its object; this method does not provide idempotency.

Incoming HTTP uploads pass size `-1`; HLS publication passes each output file's
known size. Unknown-size uploads select the SDK's streaming multipart path.
Options explicitly specify:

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
a completed object. The API makes a separate abort and delete attempt before
registration; there is no automatic cleanup after process crashes or cleanup
errors. Source-reader errors are wrapped before entering the SDK so
io.ErrUnexpectedEOF cannot be mistaken for a normal final short part. That
wrapper adds no byte buffering.
Cancellation also cannot unblock an arbitrary reader that ignores cancellation.
The HTTP handler owns the source-reader lifetime and, after a failed upload,
uses a fresh bounded context to attempt incomplete-upload abort and completed
object deletion. A process crash or failed cleanup can still leave parts or
objects; there is no automatic reconciliation.

## Get and Delete

`Get(ctx, key)` returns an io.ReadCloser. It calls Stat before returning because
SDK GetObject is lazy: missing objects must fail at Get, rather than first Read.
This lookup adds a metadata request. It does not guarantee later reads succeed.
Keep the context alive until consumption ends and always close the returned body.
A typical caller uses io.Copy to stream bytes into a local file or HTTP response.

`Delete(ctx, key)` removes the completed object. Repeating it for an absent key
succeeds. It neither changes database rows nor aborts incomplete multipart uploads;
versioned buckets can retain historical versions. Both methods wrap SDK errors
with the key using %w; use errors.As to inspect a wrapped minio.ErrorResponse.

`AbortIncomplete(ctx, key)` asks the SDK to remove incomplete multipart uploads
for the unique key. Call it with a fresh bounded context after an interrupted
upload; the cancelled upload context may not be usable for the abort request.
This operation does not remove a completed object, which is why the handler also
calls `Delete` during pre-registration cleanup. It is not a bucket-wide orphan
reconciliation mechanism.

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
