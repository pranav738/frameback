# mediaproc

A Go media-processing service. Target: [starting-plan.md](starting-plan.md).

Current milestone: HTTP → PostgreSQL → HTTP. Register video metadata and its
queued job atomically, then retrieve both. This does **not** upload, validate,
or process media yet. The source_key is a future object-storage key; it can
be a placeholder now. Jobs stay queued because there is no worker yet.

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
index prepares for selecting the oldest queued work. Locks, claiming, and leases
will come with workers.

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
Then add one worker: read a queued job, run FFmpeg, store HLS, and record completion.
Reach one playable video before adding multiple workers, leases, or retries.
