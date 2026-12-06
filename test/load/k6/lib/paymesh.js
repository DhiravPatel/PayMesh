// Shared PayMesh client helpers for the k6 load profiles (spec 12.6). k6 >= 0.52.
//
// Environment:
//   PAYMESH_BASE_URL     default http://localhost:8080
//   PAYMESH_SECRET_KEY   sk_test_... (required; scopes: payments:write, refunds:write, payments:read;
//                        connections:write and routing:write only when PAYMESH_LOAD_SETUP=1 or OUTAGE_MODE=profile)
//   PAYMESH_METRICS_URL  default <base>/metrics; set to "" to disable metric scraping
//   PAYMESH_VPA          payer VPA for UPI collect, default success@sandbox (auto-approves in the sandbox)
import http from 'k6/http';
import crypto from 'k6/crypto';
import { check } from 'k6';
import { Rate } from 'k6/metrics';

export const BASE_URL = (__ENV.PAYMESH_BASE_URL || 'http://localhost:8080').replace(/\/+$/, '');
export const SECRET_KEY = __ENV.PAYMESH_SECRET_KEY || '';
export const METRICS_URL = __ENV.PAYMESH_METRICS_URL === undefined ? `${BASE_URL}/metrics` : __ENV.PAYMESH_METRICS_URL;
export const VPA = __ENV.PAYMESH_VPA || 'success@sandbox';
export const API_VERSION = __ENV.PAYMESH_VERSION || '2026-12-01';

// Availability SLO (spec 15.2): non-5xx / all requests, 99.95% monthly.
export const serverErrors = new Rate('paymesh_5xx');
function record(res) {
  serverErrors.add(res.status >= 500 || res.status === 0);
  return res;
}

export function requireKey() {
  if (!SECRET_KEY.startsWith('sk_test_')) {
    throw new Error('PAYMESH_SECRET_KEY must be a test secret key (sk_test_...). Never load-test a live environment.');
  }
}

// RFC 4122 version 4 UUID from k6's CSPRNG.
export function uuidv4() {
  const b = new Uint8Array(crypto.randomBytes(16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const h = Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

function headers(extra) {
  return Object.assign(
    {
      Authorization: `Bearer ${SECRET_KEY}`,
      'Content-Type': 'application/json',
      'PayMesh-Version': API_VERSION,
      'User-Agent': 'paymesh-k6-load/1.0',
    },
    extra || {},
  );
}

// Amount helpers: the sandbox decides the outcome from the last two digits (spec 12.2.2).
// base 2500 rupees = 250000 paise; magic suffix 00 = success after customer action (collect VPA approves).
export function magicAmount(suffix, base) {
  const b = base || 2500;
  return b * 100 + suffix;
}

export function createPayment({ amount, profile, scenarioHeader, method, allowRateLimit }) {
  const body = {
    amount: amount || magicAmount(0),
    currency: 'INR',
    order_id: `load_${profile}_${__VU}_${__ITER}_${Date.now()}`,
    payment_method: method || { type: 'upi', upi: { flow: 'collect', vpa: VPA } },
    description: `k6 ${profile}`,
    metadata: { load_profile: profile },
  };
  const extra = { 'Idempotency-Key': uuidv4() };
  if (scenarioHeader) extra['PayMesh-Sandbox-Scenario'] = scenarioHeader;
  const res = http.post(`${BASE_URL}/v1/payments`, JSON.stringify(body), {
    headers: headers(extra),
    tags: { name: 'POST /v1/payments' },
  });
  record(res);
  check(res, {
    'create: 2xx or business decline (402)': (r) =>
      (r.status >= 200 && r.status < 300) || r.status === 402 || (allowRateLimit === true && r.status === 429),
    'create: request id present': (r) => !!r.headers['X-Request-Id'] || !!r.headers['Request-Id'],
  });
  return res;
}

export function getPayment(id, expandAttempts) {
  const q = expandAttempts ? '?expand[]=attempts' : '';
  const res = http.get(`${BASE_URL}/v1/payments/${id}${q}`, {
    headers: headers(),
    tags: { name: 'GET /v1/payments/{id}' },
  });
  record(res);
  check(res, { 'get: 200': (r) => r.status === 200 });
  return res;
}

export function listPayments(limit) {
  const res = http.get(`${BASE_URL}/v1/payments?limit=${limit || 100}`, {
    headers: headers(),
    tags: { name: 'GET /v1/payments' },
  });
  record(res);
  return res;
}

export function createRefund(paymentId, amount) {
  const res = http.post(
    `${BASE_URL}/v1/refunds`,
    JSON.stringify({ payment_id: paymentId, amount: amount, reason: 'requested_by_customer' }),
    { headers: headers({ 'Idempotency-Key': uuidv4() }), tags: { name: 'POST /v1/refunds' } },
  );
  record(res);
  check(res, { 'refund: 2xx': (r) => r.status >= 200 && r.status < 300 });
  return res;
}

export function adminRequest(method, path, body) {
  const params = { headers: headers(method === 'GET' ? {} : { 'Idempotency-Key': uuidv4() }), tags: { name: `${method} ${path.replace(/\/(conn|rp|pol)_[A-Za-z0-9]+/g, '/{id}')}` } };
  const res = http.request(method, `${BASE_URL}${path}`, body === undefined ? null : JSON.stringify(body), params);
  if (res.status >= 300) {
    console.error(`${method} ${path} -> ${res.status} ${res.body}`);
  }
  return res;
}

export function json(res) {
  try {
    return res.json();
  } catch (_) {
    return null;
  }
}

// Counts attempts that succeeded at a provider: more than one is a double payment (spec 01: target 0).
export function succeededAttempts(payment) {
  const attempts = (payment && payment.attempts) || [];
  return attempts.filter((a) => a.status === 'succeeded').length;
}

// Outbound PayMesh-style signature (07 §7.2.2), also used by the sandbox provider (07 §7.1.3):
// v1=<hex HMAC-SHA256(secret, timestamp + "." + body)>.
export function signV1(secret, timestamp, body) {
  return `v1=${crypto.hmac('sha256', secret, `${timestamp}.${body}`, 'hex')}`;
}

export function percentile(values, p) {
  if (!values.length) return 0;
  const s = values.slice().sort((a, b) => a - b);
  return s[Math.min(s.length - 1, Math.floor((p / 100) * s.length))];
}
