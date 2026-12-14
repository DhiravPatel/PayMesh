-- Forward-only.

-- Scheduled reports (internal/reports): a summary of the business, or an export, e-mailed on a day,
-- week or month of the account's time zone to members of the account.
CREATE TABLE report_schedules (
  id           text PRIMARY KEY,                    -- rps_...
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  name         text NOT NULL,
  kind         text NOT NULL CHECK (kind IN ('summary','export')),
  frequency    text NOT NULL CHECK (frequency IN ('daily','weekly','monthly')),
  weekday      int CHECK (weekday BETWEEN 1 AND 7),   -- weekly: 1 Monday … 7 Sunday
  month_day    int CHECK (month_day BETWEEN 1 AND 28), -- monthly
  hour         int NOT NULL CHECK (hour BETWEEN 0 AND 23),
  currency     char(3),                              -- summary; NULL: the account's
  objects      text[],                               -- export
  format       text CHECK (format IN ('csv','jsonl')),
  recipients   text[] NOT NULL,                      -- user ids of members
  status       text NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused')),
  next_run_at  timestamptz,
  created_by   text,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now(),
  CHECK ((frequency = 'weekly') = (weekday IS NOT NULL)),
  CHECK ((frequency = 'monthly') = (month_day IS NOT NULL)),
  CHECK ((kind = 'export') = (objects IS NOT NULL AND format IS NOT NULL))
);
CREATE INDEX report_schedules_list ON report_schedules (tenant_id, environment, created_at DESC, id DESC);
CREATE INDEX report_schedules_due ON report_schedules (next_run_at) WHERE status = 'active';
CREATE TRIGGER trg_report_schedules_touch BEFORE UPDATE ON report_schedules FOR EACH ROW EXECUTE FUNCTION pm_touch_updated_at();
SELECT pm_enable_rls('report_schedules', true);

-- One report: a period of a schedule, sent once (a "send now" is extra).
CREATE TABLE report_runs (
  id           text PRIMARY KEY,                    -- rpr_...
  tenant_id    text NOT NULL REFERENCES tenants(id),
  environment  text NOT NULL CHECK (environment IN ('test','live')),
  schedule_id  text NOT NULL REFERENCES report_schedules(id) ON DELETE CASCADE,
  period_from  timestamptz NOT NULL,
  period_to    timestamptz NOT NULL,
  manual       boolean NOT NULL DEFAULT false,
  status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent','failed')),
  export_id    text,
  recipients   int NOT NULL DEFAULT 0,               -- how many it went to
  error        text,
  created_at   timestamptz NOT NULL DEFAULT now(),
  sent_at      timestamptz
);
CREATE UNIQUE INDEX report_runs_period ON report_runs (schedule_id, period_from) WHERE NOT manual;
CREATE INDEX report_runs_list ON report_runs (tenant_id, environment, schedule_id, created_at DESC, id DESC);
SELECT pm_enable_rls('report_runs', true);
