import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';
import type { CouponInput, CouponUpdate } from '../api/endpoints';
import type { PaymentPageOrderDiscount } from '../api/types';
import { SCOPES } from '../pages/developers/ApiKeysTab';
import { BREAKDOWN_DIMENSIONS } from '../pages/analytics/labels';
import { BATCH_STATUSES } from '../pages/batches/BatchesList';
import { ROW_STATUSES } from '../pages/batches/BatchDetail';
import { TYPE_LABELS } from '../pages/batches/rows';
import { MESSAGE_KINDS } from '../pages/messages/CustomerMessagesPage';
import { ordersTable } from '../pages/paymentpages/PageOrders';
import { ASK_OPTIONS, FIELD_TYPES, PAGE_STATUSES, createBody, emptyPage, readDraft } from '../pages/paymentpages/pageDraft';
import { MRR_KINDS } from '../pages/subscriptions/Revenue';
import { COUPON_USES } from './coupons';
import { ALL_EVENT_TYPES } from '../pages/webhooks/EventPicker';
import { currencyExponent } from './money';
import { METHODS, REFUND_REASONS } from './queries';

// Vitest runs in web/dashboard.
const openapi = readFileSync('../../api/openapi.yaml', 'utf8');

/** The enum of a schema in components.schemas. */
function enumOf(schema: string): string[] {
  const block = new RegExp(`\\n    ${schema}:\\n((?: {6}.*\\n)+)`).exec(openapi)?.[1] ?? '';
  return Array.from(block.split('enum:')[1]?.matchAll(/^ {6}- '?([a-z_.:*]+)'?$/gm) ?? [], (m) => m[1]!);
}

/** The enum of a property of a schema. */
function enumOfProperty(schema: string, property: string): string[] {
  const block = new RegExp(`\\n    ${schema}:\\n((?: {6}.*\\n)+)`).exec(openapi)?.[1] ?? '';
  const prop = new RegExp(`\\n        ${property}:\\n((?: {10}.*\\n)+)`).exec(`\n${block}`)?.[1] ?? '';
  return Array.from(prop.split('enum:')[1]?.matchAll(/^ {10}- '?([a-z_]+)'?$/gm) ?? [], (m) => m[1]!).sort();
}

/** The block of a schema in components.schemas. */
const schemaBlock = (schema: string) => new RegExp(`\\n    ${schema}:\\n((?: {6}.*\\n)+)`).exec(openapi)?.[1] ?? '';

/** The names of the properties of a schema. */
function propertiesOf(schema: string): string[] {
  return Array.from(schemaBlock(schema).matchAll(/^ {8}([a-z_]+):$/gm), (m) => m[1]!).sort();
}

/** The required properties of a schema. */
function requiredOf(schema: string): string[] {
  const list = schemaBlock(schema).split(/^ {6}required:\n/m)[1]?.split(/^ {6}[a-z]/m)[0] ?? '';
  return Array.from(list.matchAll(/^ {6}- ([a-z_]+)$/gm), (m) => m[1]!).sort();
}

/** The enum of the items of an array property of a schema. */
function itemEnumOf(schema: string, property: string): string[] {
  const prop = new RegExp(`\\n        ${property}:\\n((?: {10}.*\\n)+)`).exec(`\n${schemaBlock(schema)}`)?.[1] ?? '';
  return Array.from(prop.split('enum:')[1]?.matchAll(/^ {12}- '?([a-z_]+)'?$/gm) ?? [], (m) => m[1]!).sort();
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

it('knows the states, types and questions of payment pages', () => {
  expect([...PAGE_STATUSES].sort()).toEqual(enumOfProperty('PaymentPage', 'status'));
  expect(FIELD_TYPES.map((t) => t.value).sort()).toEqual(enumOfProperty('PaymentPageField', 'type'));
  for (const contact of ['name', 'email', 'phone']) expect(ASK_OPTIONS.map((o) => o.value as string).sort()).toEqual(enumOfProperty('PaymentPageCustomerFields', contact));
});

it('knows the types and states of batches, and the reasons of refunds', () => {
  expect(Object.keys(TYPE_LABELS).sort()).toEqual(enumOfProperty('Batch', 'type'));
  expect([...BATCH_STATUSES].sort()).toEqual(enumOfProperty('Batch', 'status'));
  expect([...ROW_STATUSES].sort()).toEqual(enumOfProperty('BatchRow', 'status'));
  expect([...REFUND_REASONS].sort()).toEqual(enumOfProperty('BatchRefundRow', 'reason'));
});

it('calls routes that exist', () => {
  const endpoints = readFileSync('src/api/endpoints.ts', 'utf8');
  const used = new Set(Array.from(endpoints.matchAll(/['`](\/v1\/(?:payment_pages|payment_page_orders|batches)[^'`]*)['`]/g), (m) => m[1]!.replace(/\$\{enc\(id\)\}/, '{id}')));
  expect(used.size).toBe(9);
  for (const path of used) expect(openapi).toContain(`\n  ${path}:\n`);
});

it('knows where coupons can be used, and sends only what the API takes', () => {
  for (const schema of ['Coupon', 'CouponCreateRequest', 'CouponUpdateRequest']) expect([schema, COUPON_USES.map((u) => u.value).sort()]).toEqual([schema, itemEnumOf(schema, 'applies_to')]);
  // Every property of the inputs, listed by the compiler.
  const create = Object.keys({
    name: 1, code: 1, percent_off: 1, amount_off: 1, currency: 1, duration: 1, duration_periods: 1, max_redemptions: 1, redeem_by: 1, applies_to: 1,
  } satisfies Record<keyof CouponInput, 1>);
  const update = Object.keys({ name: 1, applies_to: 1 } satisfies Record<keyof CouponUpdate, 1>);
  expect(create.filter((p) => !propertiesOf('CouponCreateRequest').includes(p))).toEqual([]);
  expect(update.filter((p) => !propertiesOf('CouponUpdateRequest').includes(p))).toEqual([]);
  expect(propertiesOf('Coupon')).toContain('applies_to');
});

it('sends the properties of payment pages that the API takes, discount codes too', () => {
  const draft = { ...emptyPage('INR'), title: 'Fees', coupons: true };
  const sent = Object.keys(readDraft(draft).page);
  expect(sent).toContain('allow_coupons');
  expect(sent.filter((p) => !propertiesOf('PaymentPageUpdateRequest').includes(p))).toEqual([]);
  expect(Object.keys(createBody(draft)).filter((p) => !propertiesOf('PaymentPageCreateRequest').includes(p))).toEqual([]);
  expect(createBody(draft).allow_coupons).toBe(true);
  expect(propertiesOf('PaymentPage')).toContain('allow_coupons');
});

it('reads the discount of an order as the API gives it', () => {
  expect(propertiesOf('PaymentPageOrder')).toContain('discount');
  expect(openapi).toMatch(/\n {8}discount:\n {10}\$ref: '#\/components\/schemas\/PaymentPageOrderDiscount'\n/);
  const read = Object.keys({ coupon_id: 1, code: 1, amount: 1 } satisfies Record<keyof PaymentPageOrderDiscount, 1>).sort();
  expect(requiredOf('PaymentPageOrderDiscount')).toEqual(read);
  expect(propertiesOf('PaymentPageOrderDiscount')).toEqual(read);
  expect(ordersTable([])[0]).toEqual(expect.arrayContaining(['amount', 'discount_code', 'discount_amount']));
});
