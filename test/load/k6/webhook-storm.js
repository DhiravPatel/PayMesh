// Webhook storm profile (spec 12.6): every provider webhook arrives 5 times, in parallel, for 15 minutes.
// Reports dedupe correctness (exactly one processed, four acknowledged as duplicates) and ack latency
// (spec 07 §7.1.2 / 15.2: p99 < 2 s).
//
//   k6 run -e PAYMESH_SECRET_KEY=sk_test_... -e PAYMESH_LOAD_SETUP=1 test/load/k6/webhook-storm.js
//
// Each iteration creates a sandbox payment with magic amount ...13 ("webhook never sent; only status inquiry
// reveals the outcome", spec 12.2.2), so the only webhooks are the ones this script sends. It reads the attempt's
// provider_payment_id, then POSTs the same signed sandbox webhook 5 times concurrently to
// /hooks/sandbox/{connection_id}.
//
// Signature: PayMesh-Sandbox-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + body)> with
// PayMesh-Timestamp (spec 07 §7.1.3: "same format as outbound PayMesh webhooks"). The body below is the
// sandbox event shape (adapters/sandbox/webhooks.go); keep buildBody() aligned with it.
// Requires the connection's webhook secret: PAYMESH_SANDBOX_WEBHOOK_SECRET (or PAYMESH_LOAD_SETUP=1, which
// creates the connection with it) and the connection ID (setup, or PAYMESH_PRIMARY_CONNECTION_ID).
import http from 'k6/http';
import { check, sleep } from 'k6';
import { Counter, Gauge, Rate, Trend } from 'k6/metrics';
import { BASE_URL, METRICS_URL, createPayment, getPayment, json, requireKey, magicAmount, signV1, succeededAttempts, uuidv4 } from './lib/paymesh.js';
import { ensureFixtures, sandboxProfile } from './lib/setup.js';
import { snapshot, delta } from './lib/prom.js';
import { makeSummary } from './lib/summary.js';

const RATE = Number(__ENV.RATE || 10); // payments per second; webhooks per second = 5 x RATE
const DUPLICATES = Number(__ENV.DUPLICATES || 5);
const DURATION = __ENV.DURATION || '15m';
const EVENT_TYPE = __ENV.SANDBOX_EVENT_TYPE || 'payment.succeeded';

const ackLatency = new Trend('hooks_ack_ms', true);
const ackOk = new Rate('hooks_ack_2xx');
const uniqueSent = new Counter('webhooks_unique_sent');
const totalSent = new Counter('webhooks_total_sent');
const skipped = new Counter('webhooks_skipped_no_provider_id');
const doubleProcessed = new Counter('double_processed_payments');
const dedupeRatio = new Gauge('server_dedupe_ratio');
const processedExcess = new Gauge('server_processed_excess');

export const options = {
  scenarios: {
    storm: {
      executor: 'constant-arrival-rate',
      rate: RATE,
      timeUnit: '1s',
      duration: DURATION,
      preAllocatedVUs: Math.max(20, RATE * 4),
      maxVUs: Math.max(200, RATE * 20),
    },
  },
  thresholds: {
    hooks_ack_ms: ['p(99)<2000'],
    hooks_ack_2xx: ['rate>0.999'],
    double_processed_payments: ['count==0'],
    // From /metrics (only when scraping is enabled): >= 99% of the extra copies counted as duplicates, and
    // no more "ok" (processed) webhooks than unique webhooks sent.
    ...(METRICS_URL ? { server_dedupe_ratio: ['value>0.99'], server_processed_excess: ['value<=0'] } : {}),
  },
  summaryTrendStats: ['med', 'p(95)', 'p(99)', 'max'],
};

export function setup() {
  requireKey();
  const fx = ensureFixtures('storm', sandboxProfile({ webhook_duplicate_rate: 0 }), sandboxProfile());
  if (!fx.primary) throw new Error('set PAYMESH_LOAD_SETUP=1 or PAYMESH_PRIMARY_CONNECTION_ID');
  if (!__ENV.PAYMESH_SANDBOX_WEBHOOK_SECRET && __ENV.PAYMESH_LOAD_SETUP !== '1') {
    throw new Error('set PAYMESH_SANDBOX_WEBHOOK_SECRET to the connection webhook secret');
  }
  return { fx, before: snapshot() };
}

// Mirrors adapters/sandbox/webhooks.go (type event / eventData). data.object selects the parser branch
// (without it the sandbox ignores the webhook and nothing is applied); data.id is the provider payment id.
function buildBody(payment, attempt) {
  return JSON.stringify({
    id: `sbxevt_${uuidv4().replace(/-/g, '')}`,
    type: EVENT_TYPE,
    created: Math.floor(Date.now() / 1000),
    data: {
      object: 'payment',
      id: attempt.provider_payment_id,
      provider_payment_id: attempt.provider_payment_id,
      reference: attempt.provider_reference,
      attempt_id: attempt.id,
      amount: payment.amount,
      currency: payment.currency,
      status: 'succeeded',
      amount_captured: payment.amount,
      sequence: 2,
      observed_at: new Date().toISOString(),
    },
  });
}

export default function (data) {
  const created = json(createPayment({ amount: magicAmount(13), profile: 'storm' }));
  if (!created || !created.id) return;
  sleep(1); // let the attempt reach the sandbox provider
  const p = json(getPayment(created.id, true));
  const attempt = p && (p.attempts || []).find((a) => a.provider_payment_id);
  if (!attempt) {
    skipped.add(1);
    return;
  }
  const body = buildBody(p, attempt);
  const ts = Math.floor(Date.now() / 1000).toString();
  const params = {
    headers: {
      'Content-Type': 'application/json',
      'PayMesh-Sandbox-Signature': signV1(data.fx.webhookSecret, ts, body),
      'PayMesh-Timestamp': ts,
    },
    tags: { name: 'POST /hooks/sandbox/{connection_id}' },
  };
  const url = `${BASE_URL}/hooks/sandbox/${attempt.connection_id || data.fx.primary}`;
  const reqs = [];
  for (let i = 0; i < DUPLICATES; i++) reqs.push(['POST', url, body, params]);
  const responses = http.batch(reqs);
  uniqueSent.add(1);
  totalSent.add(DUPLICATES);
  for (const r of responses) {
    ackLatency.add(r.timings.duration);
    ackOk.add(r.status >= 200 && r.status < 300);
    check(r, { 'hook: acknowledged 2xx': (x) => x.status >= 200 && x.status < 300 });
  }
  // Processing is asynchronous: re-read a sample later and make sure it was applied once.
  if (Math.random() < 0.1) {
    sleep(3);
    const after = json(getPayment(created.id, true));
    if (after && succeededAttempts(after) > 1) doubleProcessed.add(1);
  }
}

export function teardown(data) {
  sleep(10); // let the worker drain
  const d = delta(data.before, snapshot());
  if (!d) return;
  // Of every DUPLICATES identical copies, one should be processed ("ok") and DUPLICATES-1 deduplicated.
  const total = d.inboundOk + d.inboundDuplicate;
  const unique = total / DUPLICATES;
  dedupeRatio.add(total > 0 ? d.inboundDuplicate / (total - unique) : 0);
  processedExcess.add(Math.round(d.inboundOk - unique));
  console.log(`server: inbound ok=${d.inboundOk} duplicate=${d.inboundDuplicate} invalid_signature=${d.inboundInvalid}`);
}

export function handleSummary(data) {
  return makeSummary('webhook-storm', data, { payments_per_s: RATE, duplicates: DUPLICATES, duration: DURATION });
}
