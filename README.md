# Frameback

Frameback is a video review app in development. It accepts recordings over HTTP,
processes them in the background, and plays them in the browser at a stable
recording URL. A recording library, browser uploads, and timestamped notes are
planned.

## Run locally

Requires Go 1.22 or later, Docker with Compose, Make, and FFmpeg on your PATH.

From a fresh checkout, start PostgreSQL and MinIO, apply the schema, and launch
the API.

```sh
cp .env.example .env
make db
make storage
make migrate
make run
```

Run `make migrate` once per database. `make storage` creates the private
`recordings` bucket. PostgreSQL and MinIO data persist in Docker volumes.

Start the worker in a second terminal.

```sh
make worker
```

## Upload and watch a recording

Send one MP4 as the multipart `file` field. The file limit is 1 GiB.

```sh
curl -fsS -F 'file=@/path/to/video.mp4' http://127.0.0.1:8080/v1/uploads
```

Copy `video.id` from the JSON response and open
`http://127.0.0.1:8080/recordings/<video-id>` in your browser. The page shows the
job status and makes the player available when processing finishes.

## How it works

The Go API streams originals to MinIO and registers a processing job in
PostgreSQL. A separate Go worker claims the job, transcodes the video to 360p
HLS with FFmpeg, and publishes the segments and playlist to MinIO. The API
serves the finished playlist and segments on the recording page's origin.

The local setup uses loopback addresses and development credentials. Public
deployment requires authentication and access control.

## Development

```sh
make test
go vet ./...
```

Set `TEST_DATABASE_URL` to enable the PostgreSQL integration tests. See the
[storage guide](internal/storage/README.md#run-tests) for the MinIO integration
tests.

See the [HTTP API](docs/api.md), [playback design](docs/browser-playback-hld.md),
and [product plan](docs/recording-review-room-plan.md).
