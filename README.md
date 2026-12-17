# mediaproc

A Go media-processing service. Target: [starting-plan.md](starting-plan.md).

Current milestone: register video metadata and its queued job atomically, then
run a separate worker with fake processing. This does **not** upload, validate,
or process media yet. The source_key is a future object-storage key; it can be
a placeholder now. Fake processing waits three seconds and marks the job succeeded.

## Run

Requires Go 1.22+, Docker Compose, and Make. The API runs on your host.
Database credentials in this scaffold are for local development.

```sh
cp .env.example .env
make db
make migrate
make run
```

Run make migrate **once** on a fresh database. It deliberately fails if tables
already exist; migration tracking is not implemented yet. Docker's named volume
preserves your data when containers stop. The API binds to loopback by default.

In another terminal:

```sh
curl -i http://127.0.0.1:8080/healthz
curl -i http://127.0.0.1:8080/readyz
curl -i http://127.0.0.1:8080/v1/videos -H 'Content-Type: application/json' -d '{"original_filename":"sample.mp4","source_key":"originals/sample.mp4"}'
```

POST returns 201, a Location header, and a JSON object containing video and job.
Copy video.id into this request:

```sh
curl http://127.0.0.1:8080/v1/videos/VIDEO_UUID
```

Every POST creates a new registration; retries are not deduplicated yet. There
is no authentication. Health checks distinguish a live API (/healthz) from
an API that can reach the database (/readyz); apply the schema before using it.

## Local object storage (setup only)

```sh
make storage
```

This builds and starts MinIO, waits for readiness, then runs a short-lived `mc`
client container to create the `recordings` bucket if needed and disable anonymous
access. Repeating the command is safe. The first build downloads and compiles
pinned upstream MinIO/mc releases from `docker/minio/Dockerfile`. The tested
Docker Hub/Quay images and binary URLs for these tags could not be fetched in
this environment. Docker caches subsequent builds.

The Go API and worker do **not** use this storage yet; the adapter comes next.
They still process local source files as documented below.

| Address | Purpose |
| --- | --- |
| http://localhost:9000 | S3-compatible storage endpoint |
| http://localhost:9001 | Browser console; log in with the development credentials |

The example S3 settings in `.env.example` match the local Compose defaults, so an
existing `.env` without those settings still works. Add overrides to `.env` if
needed; keep real secrets out of Git. For this local setup the same credentials
bootstrap MinIO and will later configure the application. `S3_ENDPOINT` and
`S3_USE_TLS` describe the future host-side client; they do not change the container's
listener. Setup containers reach `http://minio:9000` on the Compose network instead
of using the host's localhost address. `S3_BUCKET` selects the bucket to initialize.

The named Docker volume `minio_data` mounts at `/data` inside MinIO. Docker chooses
its physical directory on your laptop; restarting/recreating the container keeps
the data. `docker compose stop minio` stops storage. Deleting the volume (including
`docker compose down -v`) deletes stored objects. Storage setup does not run SQL
migrations or start either Go program. Both published ports bind to loopback only.

## Run the worker

With the database and API running, open another terminal:

```sh
make worker
```

Register a video using the POST above, then GET its ID to see queued → running →
succeeded. Success here means only that the fake processor finished its wait;
there are no output files. No new migration is needed. Existing queued jobs will
also be consumed, so use development data.

`WORKER_COUNT` defaults to 3 and `WORKER_POLL_INTERVAL` to `1s`. Set these in .env
or run `make worker WORKER_COUNT=3`. Each slot claims directly from PostgreSQL;
all slots share the worker process's connection pool. Empty claims and database
errors wait for the configured interval before checking again.

Read `cmd/worker/main.go` for startup and shutdown, then
`internal/worker/worker.go` for the loop. Replacing `worker.FakeProcess` with a
real processor of the same signature leaves the loop intact.

Ctrl+C cancels processing and attempts to mark that job failed using a separate
five-second database context. A hard kill, failed outcome write, or ambiguous
claim commit can leave a job running. There are no leases, recovery, retries of
processing failures, or LISTEN/NOTIFY yet. Do not manually requeue active jobs:
completion currently checks status, not an ownership token.

## Read the code in this order

1. internal/httpapi/api.go: routes, JSON validation, calls to the store.
2. internal/store/store.go: SQL and the registration transaction.
3. migrations/001_initial.sql: the data the database will accept.
4. cmd/api/main.go: wiring, timeouts, and shutdown.

No ORM or generic repository framework: you can read every SQL statement.

Further notes: [API](docs/api.md), [store and transactions](docs/store.md), and
[declared database schema](docs/database-status.md).

## Learn the database through this feature

A **table** contains rows with defined columns. Videos describe source media;
jobs describe work. The video bytes will live in object storage.

A **primary key** uniquely identifies a row (a UUID here). A **foreign key**
links rows: jobs.video_id must refer to an existing video. Its UNIQUE constraint
allows only one job per video in this initial design.

A **transaction** groups writes into one outcome. Registration inserts a video
and its job, then commits. If the job insert fails, the video insert rolls back.
SQL placeholders ($1, $2, etc.) pass values separately from SQL syntax.

An **index** helps locate rows without scanning the whole table. The queued-job
index prepares for selecting the oldest queued work. Row locking and claiming are implemented; leases and recovery are still pending.

Inspect your actual rows:

```sh
docker compose exec postgres psql -U mediaproc -d mediaproc
```

Inside psql:

```sql
\dt
\d jobs
SELECT v.original_filename, j.id, j.status
FROM videos v JOIN jobs j ON j.video_id = v.id;
\q
```

Your first drill: start a transaction with BEGIN, insert a video with a UUID,
read it, ROLLBACK, and confirm it disappeared. Then try inserting a job referring
to a nonexistent video. Predict both outcomes before executing.

## Verify

```sh
make test
go vet ./...
TEST_DATABASE_URL='postgres://mediaproc:mediaproc@localhost:5432/mediaproc?sslmode=disable' go test ./... -count=1
```

Database tests are opt-in, create an isolated schema, and remove it afterward.
They check persistence and rollback if creating the job fails.

## Next

Add MinIO and real uploads. Only enqueue after confirming a source exists.
Replace the fake processor with FFmpeg, store HLS, and record the output location.
Reach one playable video before adding leases, recovery, or processing retries.
