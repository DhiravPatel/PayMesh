// Slow provider profile (spec 12.6): provider p99 latency 9 s for 30 minutes.
// Pass criteria: no goroutine growth and bounded in-flight work (PayMesh must apply timeouts, bounded
// concurrency and backpressure instead of piling up requests). Client-side in-flight requests are k6's built-in
// `vus` metric; server-side in-flight work shows as go_goroutines and paymesh_db_pool_in_use.
//
//   k6 run -e PAYMESH_SECRET_KEY=sk_test_... -e PAYMESH_LOAD_SETUP=1 test/load/k6/slow-provider.js
//
// Needs a sandbox connection whose sandbox_profile has latency_p99: 9s (created by PAYMESH_LOAD_SETUP=1, or
// configure your routed sandbox connection the same way).
import { sleep } from 'k6';
import { Gauge, Trend } from 'k6/metrics';
import { METRICS_URL, createPayment, getPayment, json, requireKey, magicAmount } from './lib/paymesh.js';
import { ensureFixtures, sandboxProfile } from './lib/setup.js';
import { snapshot } from './lib/prom.js';
import { makeSummary } from './lib/summary.js';

const RATE = Number(__ENV.RATE || 20);
const DURATION = __ENV.DURATION || '30m';
const WARMUP_S = 300; // goroutine baseline is taken after 5 minutes, once pools and connections are warm
const MAX_GOROUTINE_GROWTH = Number(__ENV.MAX_GOROUTINE_GROWTH || 200);

const createLatency = new Trend('paymesh_create_ms', true);
const goroutines = new Trend('server_goroutines');
const goroutineGrowth = new Gauge('server_goroutine_growth_after_warmup');
const dbPool = new Trend('server_db_pool_in_use');

export const options = {
  scenarios: {
    traffic: {
      executor: 'constant-arrival-rate',
      rate: RATE,
      timeUnit: '1s',
      duration: DURATION,
      // Arrival-rate keeps offering load even when responses are slow; maxVUs caps client concurrency so a
      // server without backpressure shows up as dropped iterations and growing goroutines, not as a k6 crash.
      preAllocatedVUs: RATE * 5,
      maxVUs: RATE * 15,
      exec: 'traffic',
    },
    monitor: {
      executor: 'constant-vus',
      vus: 1,
      duration: DURATION,
      exec: 'monitor',
    },
  },
  thresholds: {
    paymesh_5xx: ['rate<0.01'],
    ...(METRICS_URL ? { server_goroutine_growth_after_warmup: [`value<${MAX_GOROUTINE_GROWTH}`] } : {}),
    // Creates must be bounded by PayMesh's provider timeout, not by the provider's tail.
    paymesh_create_ms: ['p(99)<15000'],
  },
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  requireKey();
  const slow = sandboxProfile({ latency_p50: '300ms', latency_p99: '9s' });
  ensureFixtures('slow', slow, slow);
  return { t0: Date.now() };
}

const recent = [];

export function traffic() {
  if (Math.random() < 0.8 || recent.length === 0) {
    const res = createPayment({ amount: magicAmount(0), profile: 'slow' });
    createLatency.add(res.timings.duration);
    const p = json(res);
    if (p && p.id) {
      recent.push(p.id);
      if (recent.length > 100) recent.shift();
    }
  } else {
    getPayment(recent[Math.floor(Math.random() * recent.length)]);
  }
}

let baseline = null;

export function monitor(data) {
  const s = snapshot();
  if (s) {
    goroutines.add(s.goroutines);
    dbPool.add(s.dbPoolInUse);
    if ((Date.now() - data.t0) / 1000 >= WARMUP_S) {
      if (baseline === null) baseline = s.goroutines;
      goroutineGrowth.add(s.goroutines - baseline);
    }
  }
  sleep(10);
}

export function handleSummary(data) {
  return makeSummary('slow-provider', data, { rate_per_s: RATE, duration: DURATION, provider_latency: 'p50 300ms, p99 9s' });
}
