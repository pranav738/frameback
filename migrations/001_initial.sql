-- Apply once with make migrate. Future changes belong in new migration files.
BEGIN;
CREATE TABLE videos (
    id UUID PRIMARY KEY,
    original_filename TEXT NOT NULL CHECK (length(original_filename) BETWEEN 1 AND 255),
    source_key TEXT NOT NULL CHECK (length(source_key) BETWEEN 1 AND 1024),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- One job will produce both 360p and 720p outputs. Only queued is used so far.
CREATE TABLE jobs (
    id UUID PRIMARY KEY,
    video_id UUID NOT NULL UNIQUE REFERENCES videos(id),
    status TEXT NOT NULL DEFAULT 'queued' CHECK (
        status IN ('queued', 'running', 'succeeded', 'failed', 'cancelled')
    ),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX jobs_queued_created_at_idx ON jobs (created_at, id) WHERE status = 'queued';
COMMIT;
