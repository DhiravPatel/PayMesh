// Burst profile (spec 12.6): 10x the steady rate for 60 s inside a 10 minute run.
// Reports error rate, queue depth (paymesh_jobs_pending) and recovery time (seconds from the end of the burst
// until the job backlog is back to its pre-burst level).
//
//   k6 run -e PAYMESH_SECRET_KEY=sk_test_... -e RATE=50 test/load/k6/burst.js
//
// Timeline: 0-4 min steady RATE, 4-5 min 10 x RATE, 5-10 min steady RATE; a monitor scenario samples /metrics.
import { sleep } from 'k6';
import { Counter, Gauge, Trend } from 'k6/metrics';
import { METRICS_URL, createPayment, getPayment, json, requireKey, magicAmount } from './lib/paymesh.js';
import { ensureFixtures, sandboxProfile } from './lib/setup.js';
import { snapshot } from './lib/prom.js';
import { makeSummary } from './lib/summary.js';

const RATE = Number(__ENV.RATE || 50);
const MULTIPLIER = Number(__ENV.BURST_MULTIPLIER || 10);
const BURST_START_S = 240;
const BURST_LEN_S = 60;

const createLatency = new Trend('paymesh_create_ms', true);
const queueDepth = new Trend('server_jobs_pending');
const maxQueueDepth = new Gauge('server_jobs_pending_max');
const recoverySeconds = new Gauge('burst_recovery_seconds');
const rateLimited = new Counter('rate_limited_429');

export const options = {
  scenarios: {
    traffic: {
      executor: 'ramping-arrival-rate',
      startRate: RATE,
      timeUnit: '1s',
      preAllocatedVUs: Math.max(50, RATE * 4),
      maxVUs: Math.max(500, RATE * MULTIPLIER * 4),
      stages: [
        { target: RATE, duration: `${BURST_START_S}s` },
        { target: RATE * MULTIPLIER, duration: '1s' },
        { target: RATE * MULTIPLIER, duration: `${BURST_LEN_S - 1}s` },
        { target: RATE, duration: '1s' },
        { target: RATE, duration: `${600 - BURST_START_S - BURST_LEN_S - 1}s` },
      ],
      exec: 'traffic',
    },
    monitor: {
      executor: 'constant-vus',
      vus: 1,
      duration: '10m',
      exec: 'monitor',
    },
  },
  thresholds: {
    paymesh_5xx: ['rate<0.001'],
    // 429s are allowed during the burst (rate limiting is correct behaviour); they are reported, not failed.
    'checks{scenario:traffic}': ['rate>0.99'],
    ...(METRICS_URL ? { burst_recovery_seconds: ['value<300'] } : {}),
  },
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  requireKey();
  ensureFixtures('burst', sandboxProfile());
  const s = snapshot();
  return { baselineJobs: s ? s.jobsPending : 0, t0: Date.now() };
}

const recent = [];

export function traffic() {
  if (Math.random() < 0.8 || recent.length === 0) {
    const res = createPayment({ amount: magicAmount(0), profile: 'burst', allowRateLimit: true });
    if (res.status === 429) rateLimited.add(1);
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

let recovered = false;
let maxSeen = 0;

export function monitor(data) {
  const s = snapshot();
  if (s) {
    queueDepth.add(s.jobsPending);
    maxSeen = Math.max(maxSeen, s.jobsPending);
    maxQueueDepth.add(maxSeen);
    const sinceStart = (Date.now() - data.t0) / 1000;
    const burstEnd = BURST_START_S + BURST_LEN_S;
    if (!recovered && sinceStart > burstEnd && s.jobsPending <= data.baselineJobs * 1.1 + 10) {
      recovered = true;
      recoverySeconds.add(sinceStart - burstEnd);
      console.log(`recovered ${(sinceStart - burstEnd).toFixed(0)} s after the burst (jobs_pending=${s.jobsPending})`);
    }
    if (!recovered && sinceStart > 590) {
      recovered = true;
      recoverySeconds.add(sinceStart - burstEnd); // did not recover within the run: reported as >= remaining time
    }
  }
  sleep(5);
}

export function handleSummary(data) {
  return makeSummary('burst', data, { rate_per_s: RATE, multiplier: MULTIPLIER, burst_window_s: [BURST_START_S, BURST_START_S + BURST_LEN_S] });
}
