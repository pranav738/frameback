# Database status

This describes the schema declared by the repository's migrations and the API code that uses it. It does **not** inspect a running PostgreSQL instance. The live database has this schema only if `migrations/001_initial.sql` has been applied successfully and no later manual changes were made.

## Current scope

The current milestone is HTTP → PostgreSQL → HTTP: register video metadata and one queued job together, then retrieve them. The database stores metadata and job state; it does not store video bytes. `source_key` is currently just a string supplied by the API, intended to become an object-storage key later. A separate worker now claims jobs and uses fake processing: a three-second wait, followed by a succeeded status. There is still no upload or actual media processing.

## Declared schema

```mermaid
erDiagram
    VIDEOS ||--o| JOBS : "has up to one"
    VIDEOS {
        uuid id PK
        text original_filename "required, 1-255 chars"
        text source_key "required, 1-1024 chars"
        timestamptz created_at "default now()"
    }
    JOBS {
        uuid id PK
        uuid video_id FK,UK
        text status "queued | running | succeeded | failed | cancelled"
        timestamptz created_at "default now()"
    }
```

The relationship is one-to-zero-or-one: a job must have a video, and the unique constraint on `jobs.video_id` allows at most one job for each video.

### `videos`

| Column | Type | Rules | Purpose |
|---|---|---|---|
| `id` | `UUID` | Primary key; supplied by the Go app | Video registration identifier |
| `original_filename` | `TEXT` | Required; 1–255 characters | Client-provided filename |
| `source_key` | `TEXT` | Required; 1–1024 characters | Future object-storage key; not verified against storage |
| `created_at` | `TIMESTAMPTZ` | Required; defaults to `now()` | Registration creation time |

### `jobs`

| Column | Type | Rules | Purpose |
|---|---|---|---|
| `id` | `UUID` | Primary key; supplied by the Go app | Job identifier |
| `video_id` | `UUID` | Required, references `videos(id)`, and is unique | Links the job to its video; currently permits at most one job per video |
| `status` | `TEXT` | Required; defaults to `queued`; checked against the values below | Processing lifecycle state |
| `created_at` | `TIMESTAMPTZ` | Required; defaults to `now()` | Job creation time |

Allowed statuses are `queued`, `running`, `succeeded`, `failed`, and `cancelled`. The current workflow uses `queued`, `running`, `succeeded`, and `failed`. The schema does not yet enforce allowed status transitions.

There is one index: `jobs_queued_created_at_idx` on `(created_at, id)` for rows whose status is `queued`. The claim query filters queued rows and orders by these columns; PostgreSQL chooses whether this index is cheaper than a table scan.

The migration runs inside `BEGIN` / `COMMIT`, so it creates the initial tables and index as one database transaction. The foreign key prevents a job from pointing to a nonexistent video. The unique constraint on `jobs.video_id` means this design currently supports one job per video, even though future processing may need multiple jobs or attempts.

## API behavior (separate from schema)

The schema describes what PostgreSQL stores and enforces. The HTTP API adds request rules and response behavior:

- `POST /v1/videos` accepts JSON with `original_filename` and `source_key`. It trims surrounding whitespace and checks the same length bounds before writing. Unknown JSON fields, extra JSON objects, oversized bodies, and non-JSON content types are rejected.
- The Go store generates UUIDs for the video and job. The API does not accept IDs or job statuses from the caller.
- Registration inserts the video and its job in one transaction. If either insert fails, the transaction is rolled back; on success, the API returns both rows with `201 Created`.
- `GET /v1/videos/{id}` validates UUID syntax, then returns the video joined to its job. A missing result becomes `404 Not Found`.
- Every POST creates a new registration; requests are not deduplicated. There is no authentication.

Some rules live only in the API. For example, PostgreSQL's length checks do not trim whitespace, so a direct SQL insert can store whitespace-only text even though the API rejects it. Similarly, the schema permits the non-queued statuses but the application has no cancellation operation yet.

## Migration and live-database caveats

There is one migration file, `migrations/001_initial.sql`. Migration tracking is not implemented. `make migrate` applies that file and is intended for a fresh database; rerunning it fails because the tables already exist. The Compose setup uses a named volume, so stopping the container does not erase the database.

To see what a running database actually has, inspect it with `psql`:

```sql
\dt
\d videos
\d jobs
```

The source of truth for the repository's declared schema is currently [the initial migration](../migrations/001_initial.sql). Future schema changes should be added as new migration files rather than silently editing the already-applied migration.
