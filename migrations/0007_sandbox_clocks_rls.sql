-- Row-level security on sandbox_clocks (16 §16.2). Forward-only.
--
-- 0001 created the per-tenant sandbox clock offset without a policy. It gets the standard
-- tenant policy (no environment column: one clock per tenant), so a tenant-scoped transaction
-- sees only its own clock and system work keeps working through app.bypass_rls. The sandbox
-- adapter reads the clock in tenant-scoped transactions and advances or scans every tenant's
-- clock with the bypass.
SELECT pm_enable_rls('sandbox_clocks', false);
