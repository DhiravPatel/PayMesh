// Provider outage profile (spec 12.6): the primary sandbox connection returns 503 for 5 minutes inside a
// 15 minute run. Reports breaker open time, failover share and - the hard requirement - no double payments.
//
//   k6 run -e PAYMESH_SECRET_KEY=sk_test_... test/load/k6/provider-outage.js
//
// OUTAGE_MODE=magic (default): during the outage window payments use the sandbox magic amount 250008
//   ("provider 503 definitive, not processed", spec 12.2.2). Needs no admin access. Because magic amounts apply to
//   every sandbox connection, payments in the window fail over and then fail with provider_unavailable once
//   max_attempts is reached: this exercises breakers, failover and the no-double-payment invariant, but the
//   failover *success* share is only meaningful in profile mode.
// OUTAGE_MODE=profile: normal amounts throughout; at minute 5 the primary connection's sandbox_profile is
//   patched to error_rate_5xx=1.0 and restored at minute 10 (needs connections:write and two connections:
//   PAYMESH_LOAD_SETUP=1, or PAYMESH_PRIMARY_CONNECTION_ID / PAYMESH_SECONDARY_CONNECTION_ID with a priority policy).
import { sleep } from 'k6';
import { Counter, Gauge, Rate, Trend } from 'k6/metrics';
import { createPayment, getPayment, listPayments, json, requireKey, magicAmount, succeededAttempts } from './lib/paymesh.js';
import { ensureFixtures, sandboxProfile, setPrimaryProfile } from './lib/setup.js';
import { snapshot, delta } from './lib/prom.js';
import { makeSummary } from './lib/summary.js';

const RATE = Number(__ENV.RATE || 30);
const MODE = __ENV.OUTAGE_MODE || 'magic';
const OUTAGE_START_S = 300;
const OUTAGE_LEN_S = 300;
const VERIFY_SAMPLE = Number(__ENV.VERIFY_SAMPLE || 0.2); // share of payments re-read with attempts expanded

const doublePayments = new Counter('double_payments');
const verified = new Counter('payments_verified');
const failoverShare = new Rate('failover_share'); // payments with > 1 attempt (outage window)
const outageSuccess = new Rate('outage_window_success');
const breakerOpenSeconds = new Gauge('breaker_open_seconds');
const createLatency = new Trend('paymesh_create_ms', true);

export const options = {
  scenarios: {
    traffic: {
      executor: 'constant-arrival-rate',
      rate: RATE,
      timeUnit: '1s',
      duration: '15m',
      preAllocatedVUs: Math.max(30, RATE * 3),
      maxVUs: Math.max(300, RATE * 15),
      exec: 'traffic',
    },
    verifier: {
      // Re-reads payments after they settle to check the attempt history.
      executor: 'constant-vus',
      vus: 2,
      duration: '16m',
      exec: 'verifier',
    },
    controller: {
      executor: 'shared-iterations',
      vus: 1,
      iterations: 1,
      maxDuration: '16m',
      exec: 'controller',
    },
  },
  thresholds: {
    // Spec 01: double charges caused by failover - target 0.
    double_payments: ['count==0'],
    payments_verified: ['count>0'],
    paymesh_5xx: ['rate<0.001'],
  },
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  requireKey();
  const fx = ensureFixtures('outage', sandboxProfile(), sandboxProfile());
  if (MODE === 'profile' && !fx.primary) {
    throw new Error('OUTAGE_MODE=profile needs PAYMESH_LOAD_SETUP=1 or PAYMESH_PRIMARY_CONNECTION_ID');
  }
  return { fx, t0: Date.now(), before: snapshot() };
}

function inOutage(data) {
  const s = (Date.now() - data.t0) / 1000;
  return s >= OUTAGE_START_S && s < OUTAGE_START_S + OUTAGE_LEN_S;
}

export function traffic(data) {
  const outage = inOutage(data);
  const amount = outage && MODE === 'magic' ? magicAmount(8) : magicAmount(0);
  const res = createPayment({ amount, profile: 'outage' });
  createLatency.add(res.timings.duration);
  const p = json(res);
  if (outage && p && p.id) {
    outageSuccess.add(p.status === 'succeeded' || p.status === 'processing' || p.status === 'requires_customer_action');
  }
}

const seen = {};

export function verifier() {
  // VUs of different scenarios share no memory: list the most recent payments and check each settled one once.
  const res = listPayments(100);
  const page = json(res);
  if (page && page.data) {
    for (const p of page.data) {
      if (seen[p.id] || ['created', 'processing', 'requires_customer_action'].includes(p.status)) continue;
      seen[p.id] = true;
      if (Math.random() > VERIFY_SAMPLE) continue;
      const full = json(getPayment(p.id, true));
      if (!full) continue;
      verified.add(1);
      const n = succeededAttempts(full);
      if (n > 1) {
        doublePayments.add(1);
        console.error(`DOUBLE PAYMENT: ${p.id} has ${n} succeeded attempts`);
      }
      failoverShare.add((full.attempts || []).length > 1);
    }
  }
  sleep(2);
}

export function controller(data) {
  let openSeconds = 0;
  let outageApplied = false;
  let restored = false;
  const end = data.t0 + 15 * 60 * 1000;
  while (Date.now() < end) {
    const s = (Date.now() - data.t0) / 1000;
    if (MODE === 'profile' && !outageApplied && s >= OUTAGE_START_S) {
      setPrimaryProfile(data.fx.primary, sandboxProfile({ error_rate_5xx: 1.0 }));
      outageApplied = true;
      console.log('outage started: primary error_rate_5xx=1.0');
    }
    if (MODE === 'profile' && outageApplied && !restored && s >= OUTAGE_START_S + OUTAGE_LEN_S) {
      setPrimaryProfile(data.fx.primary, sandboxProfile());
      restored = true;
      console.log('outage ended: primary restored');
    }
    const snap = snapshot();
    if (snap && snap.breakersOpen > 0) openSeconds += 5;
    breakerOpenSeconds.add(openSeconds);
    sleep(5);
  }
  if (MODE === 'profile' && outageApplied && !restored) setPrimaryProfile(data.fx.primary, sandboxProfile());
}

export function teardown(data) {
  const d = delta(data.before, snapshot());
  if (d) console.log(`server deltas: failovers=${d.failovers} failover_blocked=${d.failoverBlocked} payments=${d.paymentsCreated} unknown_attempts=${d.unknownAttempts}`);
}

export function handleSummary(data) {
  return makeSummary('provider-outage', data, { rate_per_s: RATE, outage_mode: MODE, outage_window_s: [OUTAGE_START_S, OUTAGE_START_S + OUTAGE_LEN_S] });
}
