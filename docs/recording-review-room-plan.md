# Recording Review Room

## Product promise

Upload a recording, wait for a clear ready state, then watch it and leave notes
linked to specific moments. Another reviewer can open the same recording and
jump straight to the part being discussed.

The initial audience is a small team reviewing screen recordings, product demos,
lectures, or phone footage. The first version is a local, shared review room.
Authentication and private sharing must be added before hosting real team
recordings publicly; a video UUID is an identifier, not an access-control system.

The backend and benchmarks exist to support three promises:

1. A successfully accepted recording persists while it waits for processing.
2. Ready means the full recording is playable and its media is available.
3. Review notes survive refreshes and take viewers to the intended moment.

## First user journey

1. Open the recording library and choose a video file.
2. Upload it with a title, defaulting to the filename.
3. See the new recording move through uploading, queued, processing, and ready.
4. Open its recording page and watch the complete video in the browser.
5. Pause at a moment, enter a display name and note, and save it.
6. See the note with its timestamp; click it to seek the player to that time.
7. Copy a link to the recording, optionally including a timestamp. Open it in
   another browser tab and see the same video and persisted notes.

Uploading progress measures bytes sent, not encoding progress. Initially show
processing as a state, with no invented completion percentage. Failed processing
gets a useful message rather than leaving the page spinning indefinitely.

## Current starting point

The repository already has a Go HTTP API, PostgreSQL video/job tables, atomic
registration, row-locked claiming, and a worker pool. One Go worker process has
three processing goroutines; each starts an FFmpeg child process for one job.
The current FFmpeg implementation produces one 360p HLS stream from a local file.

The missing product pieces are real uploads, object storage, HTTP playback,
library/detail pages, and timestamped notes. Current processing has no leases,
crash recovery, or notifications. Some FFmpeg changes are present in the working
tree and should be reviewed before building on them.

## Architecture and data flow

```text
Browser ── upload, status, notes ──> Go API ── metadata/jobs/notes ──> PostgreSQL
                                     │                                  ↑
                                     │ upload original                  │ claim/finish
                                     ↓                                  │
                              S3-compatible storage <──────────── Go worker pool
                                     │                       download original,
                                     │                       FFmpeg locally,
                                     │                       upload HLS output
Browser player <── Go API media route ┘
```

Use MinIO as the local S3-compatible object-storage service, with persistent
Docker storage and a private bucket. Implement a small Go storage adapter for
putting, getting, and deleting objects; do not build an object-storage server.
Both API and worker use that adapter. Browser requests stay on the API's origin.

Keep PostgreSQL for durable metadata and job coordination. Release database
connections before uploading/downloading large files or running FFmpeg. Keep the
current three-slot pool and polling behavior for the happy-path milestone.

### Upload and job creation

- Add `POST /v1/uploads` accepting a multipart file and optional title. Stream the
  file through the API to object storage, rather than buffering it all in memory.
  Limit file bytes to 250 MiB and the complete request to 251 MiB, and use upload
  timeouts suitable for that operation instead of the API's current ten-second
  request/response limits. Fail the upload clearly when the limit is exceeded.
- Generate IDs and object keys on the server. The original filename is display
  metadata, never a filesystem path or caller-selected object key.
- Store the original at `originals/<video-id>/source`. Only after the object write
  succeeds, insert the video and its queued job in one PostgreSQL transaction.
  Return their IDs and the recording-page location. The browser can show upload
  progress locally before a database row exists.
- Object storage and SQL do not share a transaction. If registration fails,
  attempt to delete the uploaded object and log cleanup failures. Orphan-object
  reconciliation is later work; do not claim atomicity across the two systems.
- Keep the current JSON registration endpoint as a development compatibility
  path during transition. The product UI uses uploads; ultimately require source
  objects to exist before any registration path creates a job.

### Processing and publication

- Claim one job, download its original into a per-job temporary workspace, and
  run the existing FFmpeg conversion. Start with one 360p rendition; 720p and
  quality switching are a subsequent milestone.
- Upload segments beneath `processed/<job-id>/360p/`, then upload the playlist.
  The playlist uses relative segment names, which must remain valid through the
  media route. Record the manifest key and mark the job succeeded only after all
  output uploads complete. Clean local workspaces on ordinary exits.
- Preserve the original so failures can eventually be retried and new renditions
  generated without another user upload. Original deletion/retention controls are
  later product work; the initial local demo retains originals and output.
- If processing or publication fails, record failed status and a short user-facing
  reason; retain detailed FFmpeg diagnostics in logs. A hard-killed job may still
  remain running until lease recovery is implemented.

### Playback and review

- Serve a small HTML/CSS/JavaScript library page and recording page from the Go
  API. Use native HLS support where available and a pinned hls.js asset otherwise.
- Add `GET /v1/videos` for the library and extend existing video details with
  title, duration, processing state, failure message, and a playback URL when ready.
  Map the internal `succeeded` state to the user-facing label ready.
- Add a media route under `/v1/videos/{id}/media/` that streams the recording's
  stored playlist and segments with appropriate content types. Resolve keys from
  database metadata and allowed relative media paths, never arbitrary bucket keys.
  Support GET/HEAD for the complete objects used by this HLS implementation.
- Add `GET` and `POST /v1/videos/{id}/notes`. Each note contains a display name,
  plain-text body, and a nonnegative timestamp in milliseconds within the recording
  duration. Bound name/body lengths and render user text without interpreting HTML.
- List notes chronologically by timestamp, with creation time/ID as tie-breakers.
  Clicking a note seeks the player. Use `/recordings/<video-id>?t=<seconds>` for
  copied moment links, seeking once player metadata is available.

## Persistence changes

Add numbered migrations rather than rewriting `001_initial.sql`. Add migration
tracking so a fresh database and an existing checkout can both apply pending
changes once, in order; update integration-test setup to apply the full sequence.

Keep the existing video/job relationship and claiming transaction. Add:

- Video title and duration, obtained using ffprobe during processing.
- A nullable output manifest key and failure message on jobs. Before finishing
  processing successfully, duration and manifest metadata must be persisted.
- A notes table with its own primary key, a required foreign key to videos,
  timestamp in milliseconds, display name, body, and creation time. Index notes
  for listing by video and timestamp. Validate duration-dependent bounds in the
  application; a simple column constraint cannot compare against another table.

No accounts, organizations, or permissions tables in the local happy-path version.
Display names are self-entered labels, not verified identities.

## Build order and acceptance checkpoints

### 1. Upload to browser playback

Add storage, tracked migrations, actual upload, worker download/publication, media
routes, and the minimal library/player pages. Keep the existing worker pool.

**Done when:** a user uploads a real MP4 from the page, sees queued/processing,
and watches the completed 360p output without terminal commands or local-path
knowledge. Refreshing preserves the recording and status. Both silent and
audio-containing inputs work. No half-published recording is shown as ready.

### 2. Make it a review room

Add persisted timestamped notes and recording/moment links. Keep the page focused
on a player, processing state, and a note list/form.

**Done when:** a reviewer pauses, saves a note, refreshes, and clicks the note to
return to that moment. A second tab can open the copied link and see the same
recording and notes. Missing or not-ready recordings have understandable states.

### 3. Demonstrate concurrent use

Allow selecting several files in the UI, submitting each as its own upload/job.
Add a repeatable script for submitting a batch and observing terminal states.
Use a small, documented collection of short/longer clips and fixed encoding settings.

**Done when:** a batch larger than three jobs drains through three slots, each
successful job has distinct playable output, and notes remain usable on ready
recordings while other recordings are processing. Compare the same batch with
one slot and three; measure the actual speedup rather than assuming threefold.

## Evidence, tests, and later infrastructure

Verify the accepted upload exists before enqueueing, failed uploads create no
queued jobs, processing publishes all referenced segments, and media URLs work in
a real browser. Integration tests should use isolated database schemas and object
prefixes. Exercise notes through their API and browser interactions, including
refresh, seeking, and rendering plain text. Retain existing claiming/concurrency
tests. A successful POST alone does not prove a successful processing job.

After the happy path, collect upload-to-ready time, queue wait, processing time,
batch completion time, failure counts, and CPU/memory use. Add the timestamps or
metrics needed to distinguish these intervals. Benchmark submissions at a fixed
arrival rate as well as bursts so a slow backend cannot hide queue growth.

Then improve the same user experience, in separate changes:

1. **Wake-ups:** LISTEN/NOTIFY plus periodic fallback checks, reconnection, and
   backoff/jitter. Measure reduced idle database traffic and pickup delay.
2. **Recovery:** leases, heartbeats, attempt ownership, and guarded output
   publication. Kill a worker and verify accepted work eventually becomes ready.
3. **Overload:** bounded admission and storage budgets, understandable rejection,
   and retry guidance. A bounded worker pool alone does not bound queued work.
4. **Delivery/product:** 720p, quality selection, original download and deletion,
   then authentication/access control before real private team use.

Segment-parallel encoding, custom schedulers, Kubernetes, and a separate message
broker are outside this first product. The success criterion is a usable review
flow with demonstrable processing behavior, not the number of services deployed.
