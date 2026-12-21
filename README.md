# Frameback

A collaborative video review app for uploading recordings, watching playback, and leaving timestamped feedback. Built with Go, PostgreSQL, MinIO, and FFmpeg. See the [Recording Review Room plan](docs/recording-review-room-plan.md).

Current milestone: upload a video to private object storage, claim its job from
PostgreSQL, and convert it to one 360p HLS stream using FFmpeg. One Go worker
process runs three processing goroutines, each launching at most one FFmpeg child
process. Workers download originals before conversion and upload the finished HLS to MinIO.

## Run

Requires Go 1.22+, Docker Compose, Make, and FFmpeg on PATH. The API runs on your host.
Database credentials in this scaffold are for local development.

```sh
cp .env.example .env
make db
make storage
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
curl -i http://127.0.0.1:8080/v1/uploads -F 'file=@/path/to/video.mp4'
```

POST returns 201, a Location header, and a JSON object containing video and job.
Copy video.id into this request:

```sh
curl http://127.0.0.1:8080/v1/videos/VIDEO_UUID
```

Every POST creates a new registration; retries are not deduplicated yet. There
is no authentication. Health checks distinguish a live API (/healthz) from
an API that can reach the database (/readyz); apply the schema before using it.

## Local object storage

```sh
make storage
```

This builds and starts MinIO, waits for readiness, then runs a short-lived `mc`
client container to create the `recordings` bucket if needed and disable anonymous
access. Repeating the command is safe. The first build downloads and compiles
pinned upstream MinIO/mc releases from `docker/minio/Dockerfile`. The tested
Docker Hub/Quay images and binary URLs for these tags could not be fetched in
this environment. Docker caches subsequent builds.

The Go API and worker use this storage for original files. Add all S3_* values
from .env.example to your existing .env before starting either process.

| Address | Purpose |
| --- | --- |
| http://localhost:9000 | S3-compatible storage endpoint |
| http://localhost:9001 | Browser console; log in with the development credentials |

The example S3 settings in `.env.example` match the local Compose defaults, so an
existing `.env` without those settings still works for `make storage`. The Go
programs require those settings explicitly; add them to `.env` before starting
the API or worker. Keep real secrets out of Git. For this local setup the same credentials
bootstrap MinIO and configure the application. `S3_ENDPOINT` and
`S3_USE_TLS` describe the host-side client; they do not change the container's
listener. Setup containers reach `http://minio:9000` on the Compose network instead
of using the host's localhost address. `S3_BUCKET` selects the bucket to initialize.

The named Docker volume `minio_data` mounts at `/data` inside MinIO. Docker chooses
its physical directory on your laptop; restarting/recreating the container keeps
the data. `docker compose stop minio` stops storage. Deleting the volume (including
`docker compose down -v`) deletes stored objects. Storage setup does not run SQL
migrations or start either Go program. Both published ports bind to loopback only.

## Upload and process recordings

Start `make db`, `make storage`, apply the existing migration once on a fresh
application database, then start `make run` and `make worker` in separate terminals.
Add the S3_* settings from .env.example to your existing .env (do not overwrite
other values). POST /v1/videos JSON registration has been removed; use:

```sh
curl -i http://127.0.0.1:8080/v1/uploads -F 'file=@/path/to/video.mp4'
```

Exactly one file field is accepted; no title/additional fields yet. File bytes are
limited to 1 GiB; the complete request is limited to 1025 MiB. Four uploads can be active per
API process; excess requests get 503 with Retry-After. Upload I/O and operation
contexts allow fifteen minutes; SQL registration has its own five-second budget.
The response contains video/job IDs; GET /v1/videos/VIDEO_UUID still reports status.
Original keys are generated server-side. HLS is stored under
`processed/JOB_UUID/360p/` in the configured bucket, with a local copy retained
under `data/output/JOB_UUID`. Segments upload first, then `index.m3u8`; the job
only succeeds after all uploads complete. Publication has a fifteen-minute timeout.
A failed publication leaves partial objects and local files for later cleanup.
The playlist key is derived from the job ID; no schema change is needed.
The bucket remains private; a browser playback endpoint is the next step.
Each FFmpeg child uses four encoder threads; decoder and filter threads remain
limited to one. WORKER_COUNT controls simultaneous jobs, separately from this.
After the job succeeds, play it with:

```sh
ffplay data/output/JOB_UUID/index.m3u8
```

Old queued local-path registrations are not valid storage objects and will fail
in the running worker; re-upload their originals. Storage is now required by both
programs. Source files are downloaded into temporary workspaces (1 GiB limit,
fifteen-minute download timeout) and removed after ordinary processing exits.

Once database registration is attempted, errors retain the uploaded original and
log its video ID/key. This simple policy can leave orphan objects; commit outcomes
are not specially classified. Rejected uploads before registration still get cleanup.
Incomplete transfers get a separate bounded abort attempt after failures; a crash
or failed cleanup can still leave orphan objects/parts. No automatic reconciliation,
request idempotency, leases or crash recovery is provided by this change.

## Read the code in this order

1. internal/httpapi/api.go and upload.go: routes, upload validation, storage and registration.
2. internal/store/store.go: SQL and the registration transaction.
3. migrations/001_initial.sql: the data the database will accept.
4. cmd/api/main.go: wiring, timeouts, and shutdown.

No ORM or generic repository framework: you can read every SQL statement.

Further notes: [API](docs/api.md), [store and transactions](docs/store.md), and
[declared database schema](docs/database-status.md).

## Learn the database through this feature

A **table** contains rows with defined columns. Videos describe source media;
jobs describe work. Original video bytes live in object storage; only download workspaces are local.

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
They check persistence, locking, and rollback. Media tests use FFmpeg and ffprobe
when installed. The worker integration test runs three transcodes and checks that
a storage read failure marks the job failed and that failure and cancellation
remove temporary source files. Tests use isolated schemas.

Set `TEST_S3_ENDPOINT`, `TEST_S3_BUCKET`, `TEST_S3_ACCESS_KEY`,
`TEST_S3_SECRET_KEY`, and `TEST_S3_USE_TLS` to run the MinIO integration tests
against your test bucket. They cover the storage adapter, cancelled uploads
after MinIO has received a part, concurrent upload keys, and an HLS round trip
that verifies the downloaded bytes and decodes the video. Test objects are
deleted afterward.

## Next

Add browser playback, then the second rendition, leases, recovery, and retries.
