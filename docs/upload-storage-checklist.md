# Uploads and original-file storage closeout

Closeout checklist for the upload and storage slice of the
[Recording Review Room plan](recording-review-room-plan.md). Checked items have
been implemented and verified.

## Goal and boundary

A client uploads a video, the original is stored in private S3-compatible storage,
and PostgreSQL records its metadata and queued job. The worker downloads that
original, runs the existing FFmpeg conversion, then publishes referenced HLS
segments and the playlist to private object storage. Local HLS output remains
available for inspection; browser playback comes afterward.

Storage setup was completed first. The adapter streams an io.Reader to the SDK
with explicit bounded part buffering and sequential upload. No custom byte-channel
pipeline or io.Pipe was needed.

## Component map

| Component | Responsibility | Location |
| --- | --- | --- |
| Storage setup | Private bucket, persistent local storage, credentials and configuration | compose.yaml, .env.example, setup commands |
| Storage adapter | Put, Get and Delete operations with contexts, streamed bodies and error returns | internal/storage (new package) |
| Upload endpoint | POST /v1/uploads; streaming multipart parsing and filename validation | internal/httpapi |
| Resource limits | 1 GiB file limit, 1025 MiB total request limit, concurrent-upload admission and timeouts | Upload handler and API startup configuration |
| Object naming | Generate video UUID and originals/<video-id>/source; retain original filename as metadata | Upload handler/application coordination |
| Registration | Insert supplied video ID, filename, source key and queued job atomically after upload validation completes | internal/store |
| Failure cleanup | Cancel interrupted transfers; clean rejected uploads before registration; retain originals on any registration error | Upload/storage coordination |
| Worker source handling | Download to a per-job temporary workspace, transcode, then clean local source files | internal/media |
| Startup wiring | Construct storage clients separately in API and worker processes and inject dependencies | cmd/api/main.go, cmd/worker/main.go |
| Verification and docs | Exercise storage, limits, failure paths and real upload-to-transcode behavior; document commands | Relevant Go tests and README.md |

## Ordered checklist

### 1. Storage setup — do this first

- [x] Add a local MinIO service with persistent storage and a health/readiness check.
- [x] Add a reproducible, repeatable setup step that creates the private bucket.
- [x] Document endpoint, bucket, local credentials and transport configuration in
  .env.example; keep real credentials out of Git.
- [x] Verify an object can be written, read and deleted, and that stored objects
  survive a container restart.
- [x] Document the storage startup command separately from application migration.

### 2. Storage adapter

- [x] Add the S3 adapter constructor and Put(ctx, key, reader), with a per-operation
  context and no stored request context. See internal/storage/README.md.
- [x] Add the application's Get and Delete methods.
- [x] Accept an io.Reader for uploads and return a closable reader for downloads.
  Callers must close downloaded bodies.
- [x] Set 8 MiB parts and sequential upload, and document the buffering budget.
  Do not read the entire file into memory.
- [x] Verify storage errors, cancellation, and incomplete transfer cleanup.
  The API integration test confirms that MinIO received an 8 MiB part before
  cancellation. It checks that the handler leaves neither an incomplete upload
  nor a completed object. Automatic reconciliation remains later work.

### 3. Upload endpoint and resource limits

- [x] Add POST /v1/uploads accepting exactly one multipart file. Stream the part
  rather than using whole-request buffering or temporary spooling by default.
- [x] Validate original filename as metadata. Reject caller-supplied object keys.
- [x] Enforce a file-byte limit of 1 GiB (1,073,741,824 bytes), including when the
  request has no trustworthy Content-Length. Bound the entire request to 1025 MiB.
- [x] Return 413 for oversized input; reject malformed, missing, empty or extra
  file input. Validate the complete multipart request before registering a job.
- [x] Bound concurrent uploads and set upload-appropriate deadlines. Revisit the
  API's current ten-second read/write timeouts so valid large uploads can finish.
- [x] Pass the request-derived context through storage and registration calls;
  use a short child timeout for the database operation after upload.

### 4. Object naming and database registration

- [x] Generate the video UUID before uploading; derive originals/<video-id>/source
  in application code, outside the generic storage adapter.
- [x] Refactor Store.Register to accept that video ID. Continue generating the
  job ID internally and inserting both rows in one transaction.
- [x] Register only after object upload and request validation both succeed.
  Return the video/job IDs and the new resource's Location.
- [x] Remove the old JSON registration route rather than maintaining two public
  ingestion paths. Keep GET /v1/videos/{id} and the internal registration operation.
- [x] Update existing registration callers/tests for the new method signature.
  The existing schema can store these values; no schema change is required just
  to reinterpret source_key as an object key.

### 5. Failure cleanup

- [x] Failed or rejected uploads create no queued job and leave no completed
  original object. If validation fails after upload, delete that new object.
- [x] Keep cleanup before registration separate from the database attempt.
  After registration is attempted, retain originals on any error and log IDs/keys.
  This intentionally simple policy accepts orphan files; no commit-outcome
  classification or custom error type is used.
- [x] Log failed cleanup; document that automatic orphan reconciliation and
  request idempotency remain later work.

### 6. Startup wiring and worker input

- [x] Create a reusable storage client in each process's main.go and pass it into
  the API/media components. Share clients between goroutines within that process.
- [x] Replace the worker's local-input lookup with a download from the configured
  bucket using the persisted source_key. The worker has its own context, independent
  of the original HTTP upload request.
- [x] Download to a temporary workspace, close the object body and local file,
  invoke FFmpeg only after download completes, and clean the workspace afterward.
- [x] Keep the existing bounded worker pool, job claiming and local HLS output.
  Add appropriate download limits/timeouts; do not hold SQL transactions while
  transferring bytes or encoding.
- [x] Document the source_key behavior change for old locally registered jobs;
  do not silently treat missing storage objects as local paths.

### 7. Verification and closeout

- [x] Integration: upload a real small video, verify original bytes in storage,
  observe its queued job, and verify the worker produces playable local HLS.
  Verified 2026-12-18 before raising the cap: the supplied 651 MiB recording
  exceeded the previous 250 MiB file limit and
  returned 413 with no job, completed object, or incomplete upload. A 30-second
  stream-copy excerpt (3,027,229 bytes) was uploaded three times; stored originals
  matched SHA-256/size, all three jobs started before any finished, and all outputs
  passed full FFmpeg decoding with H.264 video at 360 pixels high. Temporary source
  workspaces were empty afterward. The run used a separate bucket, PostgreSQL
  schema, and API port; its bucket/schema were removed after verification.
  Verified again after the cap increased to 1 GiB: the complete 682,837,376-byte
  recording uploaded and matched its stored original. With four encoder threads,
  the job finished in 1,163 seconds (19m23s), producing 788 HLS segments with 360p
  H.264 video and AAC audio. Full decoding passed; output duration was 3,148.50s
  versus the source's 3,148.58s. Download workspaces and isolated storage/database
  resources were cleaned. The earlier single-thread run was cancelled and its
  partial output removed; its timing is not a completed comparison benchmark.
- [x] Verify the exact file and request limits and one byte over each limit,
  including unknown content length. Reject empty and truncated parts, extra
  fields, and extra files.
- [x] Verify interrupted uploads, storage write and cleanup failures, and
  database registration errors. A forced job-insert failure returned 500,
  rolled back the video row, and retained the original in MinIO.
- [x] Verify a storage read failure makes the worker mark the job failed.
  Ordinary read failure and cancellation remove the temporary source directory.
- [x] Verify four concurrent uploads register distinct video IDs and object
  keys, and that a fifth request receives 503 while all slots are occupied.
  Database and MinIO integration checks use isolated schemas and object keys.
- [x] Run the relevant test suite with the race detector and run `go vet`.
  The README includes startup, upload, retrieval, local playback, and current
  recovery limits. A real upload also produced byte-identical original storage
  and HLS that decoded after being downloaded from MinIO.
- [x] Review the closeout diff and independently rerun the delegated tests.

## Later slices

Expose browser playback, add the recording library and timestamped notes, and
then improve wake-ups, leases, recovery, and overload handling.

## HLS publication follow-up

- [x] Upload referenced segments to `processed/<jobID>/360p/`, playlist last.
- [x] Pass known output file sizes to storage Put; incoming upload streams use -1.
- [x] Mark success only after publication, using a separate upload timeout.
- [x] Check publication order and upload failures, and round-trip real HLS through MinIO.

Local HLS remains available for inspection. A job succeeds only after every
referenced segment and then the playlist upload successfully. Publication
failure retains partial objects and local output; retry, partial-publication
cleanup/reconciliation, and HTTP playback are later work. The manifest key is
derived from the existing job ID, so this slice needs no migration. Request
idempotency and reconciliation of originals orphaned by ambiguous registration
errors also remain later work.
