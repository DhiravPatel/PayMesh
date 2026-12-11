import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';
import { SCOPES } from '../pages/developers/ApiKeysTab';
import { BREAKDOWN_DIMENSIONS } from '../pages/analytics/labels';
import { MESSAGE_KINDS } from '../pages/messages/CustomerMessagesPage';
import { MRR_KINDS } from '../pages/subscriptions/Revenue';
import { ALL_EVENT_TYPES } from '../pages/webhooks/EventPicker';
import { currencyExponent } from './money';
import { METHODS } from './queries';

// Vitest runs in web/dashboard.
const openapi = readFileSync('../../api/openapi.yaml', 'utf8');

/** The enum of a schema in components.schemas. */
function enumOf(schema: string): string[] {
  const block = new RegExp(`\\n    ${schema}:\\n((?: {6}.*\\n)+)`).exec(openapi)?.[1] ?? '';
  return Array.from(block.split('enum:')[1]?.matchAll(/^ {6}- '?([a-z_.:*]+)'?$/gm) ?? [], (m) => m[1]!);
}

it('offers every event type of the API', () => {
  expect([...ALL_EVENT_TYPES].sort()).toEqual(enumOf('EventType').sort());
});

it('offers every scope a restricted key can have', () => {
  // Restricted keys never manage keys, users or the account.
  const never = ['platform:act_as', 'tenant:dangerous', 'tenant:write', 'users:write', 'api_keys:write'];
  const scopes = enumOf('Scope');
  expect(scopes.length).toBeGreaterThan(20);
  const granted = (want: string) => SCOPES.some((s) => s === want || s === `${want.split(':')[0]}:*` || (want.endsWith(':read') && s === want.replace('read', 'write')));
  expect(scopes.filter((s) => !never.includes(s) && !granted(s))).toEqual([]);
  expect(SCOPES.filter((s) => !s.endsWith(':*') && !scopes.includes(s))).toEqual([]);
});

it('knows every payment method', () => {
  expect([...METHODS].sort()).toEqual(enumOf('PaymentMethodType').sort());
});

it('has the decimals of the server for every currency', () => {
  const table = Array.from(readFileSync('../../adapters/sdk/money.go', 'utf8').matchAll(/"([A-Z]{3})": (\d)/g), (m) => [m[1]!, Number(m[2])] as const);
  expect(table.length).toBeGreaterThan(140);
  for (const [cur, digits] of table) expect([cur, currencyExponent(cur)]).toEqual([cur, digits]);
});

it('filters by every kind of MRR movement', () => {
  expect([...MRR_KINDS].sort()).toEqual(enumOf('MrrMovementKind').sort());
});

it('offers every kind of customer message', () => {
  const block = /\n {4}MessageEndpointCreateRequest:\n((?: {6}.*\n)+)/.exec(openapi)?.[1] ?? '';
  const kinds = Array.from(block.split(/ kinds:\n/)[1]?.split('enum:')[1]?.matchAll(/^ {12}- ([a-z_]+)$/gm) ?? [], (m) => m[1]!);
  expect(kinds.length).toBeGreaterThan(5);
  expect(MESSAGE_KINDS.map((k) => k.value).sort()).toEqual(kinds.sort());
});

it('offers every analytics breakdown dimension (weekday_hour is the heatmap)', () => {
  const block = /\n {4}AnalyticsBreakdown:\n((?: {6}.*\n)+)/.exec(openapi)?.[1] ?? '';
  const dims = Array.from(block.split(/ dimension:\n/)[1]?.split('enum:')[1]?.split(/\n {8}\S/)[0]?.matchAll(/^ {10}- ([a-z_]+)$/gm) ?? [], (m) => m[1]!);
  expect(dims.length).toBeGreaterThan(10);
  expect([...BREAKDOWN_DIMENSIONS.map((d) => d.value), 'weekday_hour'].sort()).toEqual(dims.sort());
});
