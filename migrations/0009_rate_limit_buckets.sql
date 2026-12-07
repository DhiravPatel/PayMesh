-- Shared API rate-limit buckets (04 §4.1.5) for PAYMESH_RATE_LIMIT_STORE=postgres. Forward-only.
--
-- One token bucket per limiter key (tenant + environment + read/write class, checkout session +
-- class, sign-in IP / e-mail / user, audit verification). Every API replica decides a request
-- with one upsert on its row (internal/ratelimit), so the replicas share one budget instead of
-- each granting the configured limit. The row also records the limit it was filled with: a
-- request under a different limit starts a full bucket, as the in-memory limiter does.
--
--   key         SHA-256 of the limiter key: sign-in e-mail and IP addresses are not stored in clear.
--   rate        tokens per second; burst: capacity.
--   tokens      tokens left after the last request, at updated_at.
--   allowed     outcome of the last request (returned by the upsert).
--   updated_at  database clock (clock_timestamp()) of the last request, never a replica clock.
--
-- UNLOGGED: the counters are not worth WAL. After a crash PostgreSQL empties the table, and an
-- unlogged table is not copied to standbys, so after a crash or failover every bucket starts
-- full again. That only ever errs on the permissive side.
-- No RLS: the table holds no tenant data (keys are hashes) and is used only by the limiter and
-- its cleanup job (ratelimit.purge), which deletes rows whose bucket has been full for a while.
-- The primary key is the only index, so the per-request updates stay HOT; fillfactor leaves the
-- room on each page that HOT updates need.
CREATE UNLOGGED TABLE rate_limit_buckets (
  key        bytea PRIMARY KEY CHECK (octet_length(key) = 32),
  rate       double precision NOT NULL CHECK (rate >= 0),
  burst      integer NOT NULL CHECK (burst >= 0),
  tokens     double precision NOT NULL,
  allowed    boolean NOT NULL,
  updated_at timestamptz NOT NULL
) WITH (fillfactor = 50);
