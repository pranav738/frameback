# HTTP API

[main.go](../cmd/api/main.go) creates a database pool and storage client, then
injects them into an `API` with a store. `API.Handler()` builds a standard Go
HTTP multiplexer and returns it as an `http.Handler`. The server calls the mux
for each request; the mux invokes the registered method through the
`http.HandlerFunc` adapter.

## Endpoints

| Method and path | Behavior |
| --- | --- |
| `GET /healthz` | Returns 200 if the API can handle this request; no database check |
| `GET /readyz` | Pings PostgreSQL with a two-second timeout; returns 200 or 503 |
| `POST /v1/uploads` | Stores one original and registers metadata plus a queued job; returns 201 and a Location header |
| `GET /v1/videos/{id}` | Returns the video and job, with `playback_url` for a succeeded job |
| `GET`, `HEAD /v1/videos/{id}/media/{file}` | Serves the playlist or a complete segment after publication |

POST accepts multipart/form-data with exactly one field named file. It streams
at most 1 GiB of file bytes to object storage and limits the entire request to
1025 MiB, including multipart framing and trailing bytes. Overhead has no separate limit. Server-generated UUIDs determine
object keys; caller-supplied keys and additional form fields are rejected.

Four uploads may run concurrently per API process. Excess requests receive 503
with Retry-After. Upload context and socket deadlines allow fifteen minutes;
registration uses a five-second child context. Objects are stored before the
video/job transaction starts. Registration errors retain the original and log
its ID/key; this can leave orphan files. There is no special commit
classification or request idempotency. The old JSON POST route is gone.

## Request and response flow

```text
client multipart → handler validation → original upload → object storage
                   handler           → registration    → PostgreSQL
client JSON      ← writeJSON         ← video/job result
```

The worker downloads the original using the persisted source key, runs FFmpeg,
and publishes referenced HLS segments to `processed/{jobID}/360p/`, followed by
`index.m3u8`. The job is marked successful only after publication completes.
The local output remains available under `data/output/{jobID}`. Publication
failure retains partial objects and local output for later cleanup.

## HLS delivery

For a succeeded job, `playback_url` is a same-origin path ending in
`/v1/videos/{id}/media/index.m3u8`. The player resolves segment names in the
playlist relative to that URL. The media handler checks the video and its job,
then resolves allowed filenames under `processed/{jobID}/360p/` in MinIO.

The playlist is served as `application/vnd.apple.mpegurl` and segments as
`video/mp2t`. GET streams the full object and HEAD returns its headers.
Media operations have a one-minute storage and response deadline. An invalid
video UUID returns 400. A job that has yet to succeed returns 409. Missing
videos and media return 404, and a storage failure before streaming returns
502.

`writeJSON` sets Content-Type, writes the HTTP status, and encodes a Go value
directly to the response writer. Copying the ResponseWriter interface does not
duplicate the underlying server response; the handler and helper use the same
response object.

## Contexts and errors

Registration and retrieval derive five-second contexts from the request context.
A deadline or client cancellation signals the driver to stop; it does not throw
an exception. The store returns errors explicitly. Retrieval handles
`pgx.ErrNoRows` as 404. Other store errors, including timeouts, currently reach
`internalError`: log details server-side and send a generic JSON 500 to the client.
Malformed input returns 400, unsupported content types 415, file/request overflow
413, admission saturation 503, upload timeouts 408, and storage upload failures 502.

`defer cancel()` releases context resources when the handler returns. A context
does not automatically close arbitrary resources or roll back a transaction.

## Process lifecycle and current limits

Startup reads DATABASE_URL and HTTP_ADDR, opens a pool, and checks connectivity.
Ctrl+C or SIGTERM cancels the main context; shutdown stops accepting connections
and gives requests up to ten seconds to finish. The pool closes afterward.

There is no authentication, cancellation endpoint, or request deduplication yet.
A separate worker downloads originals and transcodes temporary local files.
The HTTP process serves published media from MinIO. Failed or cancelled
pre-registration uploads get a bounded abort-incomplete and delete attempt.
Crashes or cleanup errors can leave orphan parts or objects. Registration errors
retain originals. Readiness checks database connectivity, not schema correctness.
See [store.md](store.md) for transactions and worker coordination.
