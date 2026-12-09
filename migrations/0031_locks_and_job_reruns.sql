-- Forward-only.

-- Locks that are held during a provider call or a long job. A row, not a PostgreSQL session lock:
-- that keeps a connection, and enough of them at once left none for the work itself.
CREATE TABLE locks (
  key    text PRIMARY KEY,
  owner  text NOT NULL,
  until  timestamptz NOT NULL  -- renewed while the holder lives
);

-- A job that is scheduled again while it runs.
ALTER TABLE jobs ADD COLUMN rerun_at timestamptz;
