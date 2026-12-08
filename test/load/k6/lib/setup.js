// Optional fixture setup (PAYMESH_LOAD_SETUP=1): two sandbox connections with a simulated provider profile
// (spec 12.2.3) and an active UPI priority routing policy [primary, secondary] with failover enabled.
// Without it, the profiles use whatever routing the tenant already has (e.g. the default sandbox connection
// created by `paymesh init`) and read connection IDs from PAYMESH_PRIMARY_CONNECTION_ID /
// PAYMESH_SECONDARY_CONNECTION_ID when a profile needs them.
import { adminRequest, json } from './paymesh.js';

export function sandboxProfile(overrides) {
  return Object.assign(
    {
      emulate: 'razorpay-like',
      idempotency: 'strong',
      status_by_reference: true,
      visibility_delay: '0s',
      webhook_delay: '1s..3s',
      webhook_duplicate_rate: 0.0,
      webhook_reorder_rate: 0.0,
      error_rate_5xx: 0.0,
      latency_p50: '300ms',
      latency_p99: '1s',
    },
    overrides || {},
  );
}

function createConnection(name, profile, webhookSecret) {
  const res = adminRequest('POST', '/v1/admin/connections', {
    provider: 'sandbox',
    display_name: name,
    environment: 'test',
    // Field names come from the sandbox adapter manifest; webhook_secret signs PayMesh-Sandbox-Signature.
    credentials: { webhook_secret: webhookSecret },
    enabled_methods: ['upi'],
    currencies: ['INR'],
    settings: { sandbox_profile: profile },
  });
  const c = json(res);
  if (!c || !c.id) throw new Error(`could not create sandbox connection ${name}: ${res.status} ${res.body}`);
  return c.id;
}

// Returns { primary, secondary, policyId, webhookSecret }.
export function ensureFixtures(profileName, primaryProfile, secondaryProfile) {
  const webhookSecret = __ENV.PAYMESH_SANDBOX_WEBHOOK_SECRET || `whsec_load_${Date.now()}`;
  if (__ENV.PAYMESH_LOAD_SETUP !== '1') {
    return {
      primary: __ENV.PAYMESH_PRIMARY_CONNECTION_ID || '',
      secondary: __ENV.PAYMESH_SECONDARY_CONNECTION_ID || '',
      policyId: '',
      webhookSecret,
    };
  }
  const stamp = Date.now();
  const primary = createConnection(`k6 ${profileName} primary ${stamp}`, primaryProfile || sandboxProfile(), webhookSecret);
  const secondary = createConnection(`k6 ${profileName} secondary ${stamp}`, secondaryProfile || sandboxProfile(), webhookSecret);
  const pol = json(
    adminRequest('POST', '/v1/admin/routing_policies', {
      name: `k6-${profileName}-${stamp}`,
      description: 'k6 load test fixture (test environment)',
      defaults: {
        max_attempts: 3,
        failover: { enabled: true, on_codes: ['provider_unavailable', 'provider_rate_limited', 'upi_bank_unavailable'] },
      },
      rules: [
        {
          id: 'upi',
          when: { all: [{ field: 'payment_method.type', op: 'eq', value: 'upi' }] },
          strategy: { type: 'priority', connections: [primary, secondary] },
        },
      ],
      // Activation requires every method of the tenant's connections to be covered.
      fallback: { type: 'priority', connections: 'all_eligible' },
    }),
  );
  if (!pol || !pol.id) throw new Error('could not create routing policy');
  const act = adminRequest('POST', `/v1/admin/routing_policies/${pol.id}/activate`, {});
  if (act.status >= 300) throw new Error(`could not activate routing policy ${pol.id}`);
  return { primary, secondary, policyId: pol.id, webhookSecret };
}

export function setPrimaryProfile(connectionId, profile) {
  return adminRequest('PATCH', `/v1/admin/connections/${connectionId}`, { settings: { sandbox_profile: profile } });
}
