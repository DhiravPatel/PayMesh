// Steady profile (spec 12.6): 70% create (sandbox, 300 ms provider latency), 20% get, 10% refunds;
// provider webhooks for every payment (sent by the sandbox). Default 1 h.
//
//   k6 run -e PAYMESH_SECRET_KEY=sk_test_... -e RATE=50 test/load/k6/steady.js
//
// Reports p50/p95/p99 latency per endpoint and the PayMesh-added create latency (spec 15.2 SLO: p95 < 50 ms,
// p99 < 150 ms, "total time minus provider call time"). The sandbox provider latency is pinned to
// PROVIDER_LATENCY_MS (default 300) by the fixture profile, so added latency = create duration - that value.
// With PAYMESH_LOAD_SETUP unset, make sure the routed sandbox connection uses the same fixed latency.
// Server-side CPU, memory, goroutines and DB pool come from /metrics snapshots and your dashboards.
import { sleep } from 'k6';
import { Counter, Gauge, Trend } from 'k6/metrics';
import { createPayment, createRefund, getPayment, json, requireKey, magicAmount } from './lib/paymesh.js';
import { ensureFixtures, sandboxProfile } from './lib/setup.js';
import { snapshot, delta } from './lib/prom.js';
import { makeSummary } from './lib/summary.js';

const RATE = Number(__ENV.RATE || 50); // iterations (= API calls) per second
const DURATION = __ENV.DURATION || '1h';
const PROVIDER_LATENCY_MS = Number(__ENV.PROVIDER_LATENCY_MS || 300);

const createLatency = new Trend('paymesh_create_ms', true);
const addedLatency = new Trend('paymesh_added_create_ms', true);
const getLatency = new Trend('paymesh_get_ms', true);
const refundLatency = new Trend('paymesh_refund_ms', true);
const refundsSkipped = new Counter('refunds_skipped_not_succeeded');
const serverCpuSeconds = new Gauge('server_cpu_seconds_delta');
const serverMemory = new Gauge('server_resident_memory_bytes');
const serverDbPool = new Gauge('server_db_pool_in_use');
const serverGoroutineDelta = new Gauge('server_goroutines_delta');

export const options = {
  scenarios: {
    steady: {
      executor: 'constant-arrival-rate',
      rate: RATE,
      timeUnit: '1s',
      duration: DURATION,
      preAllocatedVUs: Math.max(20, RATE * 2),
      maxVUs: Math.max(200, RATE * 10),
    },
  },
  thresholds: {
    // Spec 15.2 SLOs.
    paymesh_5xx: ['rate<0.0005'],
    paymesh_added_create_ms: ['p(95)<50', 'p(99)<150'],
    checks: ['rate>0.999'],
  },
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  requireKey();
  const lat = `${PROVIDER_LATENCY_MS}ms`;
  const fx = ensureFixtures('steady', sandboxProfile({ latency_p50: lat, latency_p99: lat }), sandboxProfile({ latency_p50: lat, latency_p99: lat }));
  return { fx, before: snapshot() };
}

// Per-VU memory of recent payments (VUs do not share state).
const recent = [];

export default function () {
  const r = Math.random();
  if (r < 0.7 || recent.length === 0) {
    const res = createPayment({ amount: magicAmount(0), profile: 'steady' });
    createLatency.add(res.timings.duration);
    if (res.status >= 200 && res.status < 300) addedLatency.add(Math.max(0, res.timings.duration - PROVIDER_LATENCY_MS));
    const p = json(res);
    if (p && p.id) {
      recent.push({ id: p.id, at: Date.now() });
      if (recent.length > 200) recent.shift();
    }
  } else if (r < 0.9) {
    const p = recent[Math.floor(Math.random() * recent.length)];
    const res = getPayment(p.id);
    getLatency.add(res.timings.duration);
  } else {
    // Refund a payment that has had time to succeed (collect VPA success@sandbox approves after the
    // simulated latency). 10000 paise ends in 00: the sandbox refund succeeds.
    const candidates = recent.filter((x) => Date.now() - x.at > 15000 && !x.refunded);
    if (!candidates.length) {
      refundsSkipped.add(1);
      return;
    }
    const p = candidates[Math.floor(Math.random() * candidates.length)];
    const cur = json(getPayment(p.id));
    if (!cur || cur.status !== 'succeeded') {
      refundsSkipped.add(1);
      return;
    }
    const res = createRefund(p.id, 10000);
    refundLatency.add(res.timings.duration);
    p.refunded = true;
  }
}

export function teardown(data) {
  sleep(5);
  const d = delta(data.before, snapshot());
  if (d) {
    serverCpuSeconds.add(d.cpuSeconds);
    serverGoroutineDelta.add(d.goroutines);
    const after = snapshot();
    serverMemory.add(after.residentMemoryBytes);
    serverDbPool.add(after.dbPoolInUse);
    console.log(`server deltas over ${d.seconds.toFixed(0)} s: ${JSON.stringify(d)}`);
  }
}

export function handleSummary(data) {
  return makeSummary('steady', data, { rate_per_s: RATE, duration: DURATION, provider_latency_ms: PROVIDER_LATENCY_MS });
}
