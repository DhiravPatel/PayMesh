// Minimal Prometheus text-format scraper, used to read PayMesh server-side metrics during a run
// (docs/reference/metrics.md). Requires network access to /metrics (operators normally restrict it to the
// private network: run k6 from inside that network or set PAYMESH_METRICS_URL).
import http from 'k6/http';
import { METRICS_URL } from './paymesh.js';

// Returns [{name, labels: {k: v}, value}], or null when scraping is disabled or fails.
export function scrape() {
  if (!METRICS_URL) return null;
  const res = http.get(METRICS_URL, { tags: { name: 'GET /metrics' }, responseType: 'text' });
  if (res.status !== 200) {
    console.warn(`metrics scrape ${METRICS_URL} -> ${res.status}; server-side checks skipped`);
    return null;
  }
  const out = [];
  for (const line of res.body.split('\n')) {
    if (!line || line[0] === '#') continue;
    const m = line.match(/^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{([^}]*)\})?\s+([^\s]+)/);
    if (!m) continue;
    const labels = {};
    if (m[3]) {
      for (const kv of m[3].match(/[a-zA-Z_][a-zA-Z0-9_]*="(?:[^"\\]|\\.)*"/g) || []) {
        const i = kv.indexOf('=');
        labels[kv.slice(0, i)] = kv.slice(i + 2, -1);
      }
    }
    out.push({ name: m[1], labels, value: parseFloat(m[4]) });
  }
  return out;
}

// Sum of all series of a metric whose labels match `where` (subset match).
export function sum(samples, name, where) {
  if (!samples) return NaN;
  let total = 0;
  for (const s of samples) {
    if (s.name !== name) continue;
    let ok = true;
    for (const k in where || {}) {
      if (s.labels[k] !== where[k]) ok = false;
    }
    if (ok) total += s.value;
  }
  return total;
}

export function count(samples, name, predicate) {
  if (!samples) return NaN;
  return samples.filter((s) => s.name === name && predicate(s)).length;
}

// Snapshot of the values the profiles report on.
export function snapshot() {
  const s = scrape();
  if (!s) return null;
  return {
    at: Date.now(),
    goroutines: sum(s, 'go_goroutines'),
    jobsPending: sum(s, 'paymesh_jobs_pending'),
    dbPoolInUse: sum(s, 'paymesh_db_pool_in_use'),
    breakersOpen: count(s, 'paymesh_breaker_state', (x) => x.value === 2),
    failovers: sum(s, 'paymesh_failovers_total'),
    failoverBlocked: sum(s, 'paymesh_failover_blocked_total'),
    paymentsCreated: sum(s, 'paymesh_payments_created_total'),
    unknownAttempts: sum(s, 'paymesh_attempts_unknown'),
    inboundOk: sum(s, 'paymesh_inbound_webhooks_total', { outcome: 'ok' }),
    inboundDuplicate: sum(s, 'paymesh_inbound_webhooks_total', { outcome: 'duplicate' }),
    inboundInvalid: sum(s, 'paymesh_inbound_webhooks_total', { outcome: 'invalid_signature' }),
    residentMemoryBytes: sum(s, 'process_resident_memory_bytes'),
    cpuSeconds: sum(s, 'process_cpu_seconds_total'),
  };
}

export function delta(before, after) {
  if (!before || !after) return null;
  const d = {};
  for (const k in after) d[k] = after[k] - before[k];
  d.seconds = (after.at - before.at) / 1000;
  return d;
}
