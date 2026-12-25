import { readFileSync } from 'node:fs';
import { expect, it } from 'vitest';
import type { CouponInput, CouponUpdate, PaymentLinkInput, SubscriptionInput } from '../api/endpoints';
import type { CheckoutSession, CreateRefundRequest, PaymentLink, PaymentPage, RefundTransferReversal, Subscription, TransferEntry, TransferPlan, TransferPlanItem, TransferTotal } from '../api/types';
import type { PaymentListFilters, PaymentPageOrderDiscount, QRCode, Transfer, TransferCreateRequest, TransferHoldRequest, TransferInput, TransferRecipient, TransferRecipientCreateRequest, TransferRecipientUpdateRequest, TransferReversal, TransferReversalCreateRequest, QRCodeCreateRequest, QRCodeTestPaymentRequest, ReportRecipient, ReportRun, ReportSchedule, ReportScheduleCreateRequest, ReportScheduleUpdateRequest, VirtualAccount, VirtualAccountCreateRequest, VirtualAccountTestTransferRequest } from '../api/types';
import { SCOPES } from '../pages/developers/ApiKeysTab';
import { BREAKDOWN_DIMENSIONS } from '../pages/analytics/labels';
import { BATCH_STATUSES } from '../pages/batches/BatchesList';
import { ROW_STATUSES } from '../pages/batches/BatchDetail';
import { TYPE_LABELS } from '../pages/batches/rows';
import { MESSAGE_KINDS } from '../pages/messages/CustomerMessagesPage';
import { ordersTable } from '../pages/paymentpages/PageOrders';
import { ASK_OPTIONS, FIELD_TYPES, PAGE_STATUSES, createBody, emptyPage, readDraft } from '../pages/paymentpages/pageDraft';
import { MRR_KINDS } from '../pages/subscriptions/Revenue';
import { CLOSE_REASONS, FORM_FIELDS, QR_STATUSES, QR_USAGES, emptyQR, readQR } from '../pages/qrcodes/qrCode';
import { CLOSE_REASONS as VA_CLOSE_REASONS, FORM_FIELDS as VA_FORM_FIELDS, TRANSFER_MODES, VA_RECEIVERS, VA_STATUSES, emptyVA, readVA } from '../pages/vaccounts/virtualAccount';
import { EXPORT_OBJECTS, FORMATS, FREQUENCIES, KINDS, RUN_STATUSES, SCHEDULE_STATUSES, createBody as reportCreateBody, draftOf as reportDraftOf, emptyDraft as emptyReport, updateBody as reportUpdateBody } from '../pages/reports/schedule';
import { RECIPIENT_FIELDS, RECIPIENT_STATUSES, REFUND_REVERSAL_STATUSES, REVERSAL_STATUSES, ROW_FIELDS, TRANSFER_STATUSES, emptyRecipient, emptyRow, readRecipient, readRows } from '../pages/transfers/transfer';
import { MAX_HOLD_DAYS, MAX_PLAN_ROWS, PLAN_FIELDS, PLAN_STATUSES, emptyPlanRow, readPlan } from '../pages/transfers/plan';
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
  expect(used.size).toBe(10);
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

it('knows the kinds, frequencies, records and states of reports', () => {
  const values = (list: ReadonlyArray<{ value: string }>) => list.map((x) => x.value).sort();
  for (const schema of ['ReportSchedule', 'ReportScheduleCreateRequest']) expect([schema, values(KINDS)]).toEqual([schema, enumOfProperty(schema, 'kind')]);
  for (const schema of ['ReportSchedule', 'ReportScheduleCreateRequest', 'ReportScheduleUpdateRequest']) {
    expect([schema, values(FREQUENCIES)]).toEqual([schema, enumOfProperty(schema, 'frequency')]);
    expect([schema, values(FORMATS)]).toEqual([schema, enumOfProperty(schema, 'format')]);
    expect([schema, values(EXPORT_OBJECTS)]).toEqual([schema, itemEnumOf(schema, 'objects')]);
  }
  expect([...SCHEDULE_STATUSES].sort()).toEqual(enumOfProperty('ReportSchedule', 'status'));
  expect([...SCHEDULE_STATUSES].sort()).toEqual(enumOfProperty('ReportScheduleUpdateRequest', 'status'));
  expect([...RUN_STATUSES].sort()).toEqual(enumOfProperty('ReportRun', 'status'));
});

it('reads report schedules and their reports as the API gives them', () => {
  // Every property of the types, listed by the compiler; `?` marks the optional ones.
  const schedule = {
    id: 1, object: 1, name: 1, kind: 1, frequency: 1, weekday: '?', month_day: '?', hour: 1, currency: '?', objects: '?', format: '?', recipients: 1, status: 1, next_run_at: 1,
    livemode: 1, created_at: 1, updated_at: 1,
  } satisfies Record<keyof ReportSchedule, 1 | '?'>;
  const run = {
    id: 1, object: 1, schedule_id: 1, period_from: 1, period_to: 1, manual: 1, status: 1, export_id: '?', recipients: 1, error: '?', created_at: 1, sent_at: 1,
  } satisfies Record<keyof ReportRun, 1 | '?'>;
  for (const [schema, shape] of [['ReportSchedule', schedule], ['ReportRun', run]] as const) {
    expect([schema, Object.keys(shape).sort()]).toEqual([schema, propertiesOf(schema)]);
    expect([schema, Object.entries(shape).filter(([, v]) => v === 1).map(([k]) => k).sort()]).toEqual([schema, requiredOf(schema)]);
  }
});

it('sends report schedules as the API takes them', () => {
  const create = Object.keys({
    name: 1, kind: 1, frequency: 1, weekday: 1, month_day: 1, hour: 1, currency: 1, objects: 1, format: 1, recipients: 1,
  } satisfies Record<keyof ReportScheduleCreateRequest, 1>).sort();
  const update = Object.keys({
    name: 1, frequency: 1, weekday: 1, month_day: 1, hour: 1, currency: 1, objects: 1, format: 1, recipients: 1, status: 1,
  } satisfies Record<keyof ReportScheduleUpdateRequest, 1>).sort();
  expect(create).toEqual(propertiesOf('ReportScheduleCreateRequest'));
  expect(update).toEqual(propertiesOf('ReportScheduleUpdateRequest'));

  const summary = { ...emptyReport(['usr_1']), name: 'Sales' };
  const exp = { ...summary, kind: 'export' as const, frequency: 'monthly' as const };
  for (const body of [reportCreateBody(summary), reportCreateBody(exp)]) {
    expect(Object.keys(body).filter((p) => !create.includes(p))).toEqual([]);
    expect(requiredOf('ReportScheduleCreateRequest').filter((p) => !(p in body))).toEqual([]);
  }
  const saved: ReportSchedule = {
    id: 'rps_1', object: 'report_schedule', name: 'Sales', kind: 'export', frequency: 'daily', hour: 9, objects: ['payments'], format: 'csv', recipients: ['usr_1'], status: 'active',
    next_run_at: null, livemode: false, created_at: '', updated_at: '',
  };
  const changed = reportUpdateBody({ ...reportDraftOf(saved), name: 'Fees', frequency: 'weekly', hour: 7, objects: ['refunds'], format: 'jsonl', recipients: ['usr_2'] }, saved);
  expect(Object.keys(changed).sort()).toEqual(['format', 'frequency', 'hour', 'name', 'objects', 'recipients', 'weekday']);
  expect(Object.keys(changed).filter((p) => !update.includes(p))).toEqual([]);

  // A summary goes back to the account's currency with an empty text; a new one leaves it out.
  const inUsd: ReportSchedule = { ...saved, kind: 'summary', objects: undefined, format: undefined, currency: 'USD' };
  const back = reportUpdateBody({ ...reportDraftOf(inUsd), currency: '' }, inUsd);
  expect(back).toEqual({ currency: '' });
  expect(reportCreateBody(summary)).not.toHaveProperty('currency');
  const pattern = (schema: string) => /\n {8}currency:\n(?: {10}.*\n)*? {10}pattern: (\S+)\n/.exec(`\n${schemaBlock(schema)}`)?.[1] ?? '';
  expect(pattern('ReportScheduleUpdateRequest')).not.toBe('');
  expect(new RegExp(pattern('ReportScheduleUpdateRequest')).test(back.currency!)).toBe(true);
  expect(new RegExp(pattern('ReportScheduleCreateRequest')).test('')).toBe(false); // so a new one never sends it
  expect(new RegExp(pattern('ReportScheduleUpdateRequest')).test('USD')).toBe(true);
});

it('reads who may receive a report as the API gives it', () => {
  const recipient = { id: 1, object: 1, name: '?', email: 1, role: 1 } satisfies Record<keyof ReportRecipient, 1 | '?'>;
  expect(Object.keys(recipient).sort()).toEqual(propertiesOf('ReportRecipient'));
  expect(Object.entries(recipient).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('ReportRecipient'));
  expect(schemaBlock('ReportRecipientList')).toContain("$ref: '#/components/schemas/ReportRecipient'");
  // The kinds it is asked for are the kinds of report.
  const path = openapi.split('\n  /v1/admin/report_recipients:\n')[1]?.split(/\n {2}\/v1\//)[0] ?? '';
  const kinds = Array.from(path.split(/- name: kind\n/)[1]?.split('enum:')[1]?.split(/\n {6}-/)[0]?.matchAll(/^ {10}- ([a-z_]+)$/gm) ?? [], (m) => m[1]!);
  expect(kinds.sort()).toEqual(KINDS.map((k) => k.value as string).sort());
});

it('calls report routes that exist', () => {
  const endpoints = readFileSync('src/api/endpoints.ts', 'utf8');
  const used = new Set(Array.from(endpoints.matchAll(/['`](\/v1\/admin\/(?:report_schedules|report_recipients|exports)[^'`]*)['`]/g), (m) => m[1]!.replace(/\$\{enc\(id\)\}/, '{id}')));
  expect([...used].sort()).toEqual([
    '/v1/admin/exports', '/v1/admin/exports/{id}', '/v1/admin/exports/{id}/download',
    '/v1/admin/report_recipients', '/v1/admin/report_schedules', '/v1/admin/report_schedules/{id}', '/v1/admin/report_schedules/{id}/runs', '/v1/admin/report_schedules/{id}/send',
  ]);
  for (const path of used) expect(openapi).toContain(`\n  ${path}:\n`);
});

it('reads UPI QR codes as the API gives them, and sends what it takes', () => {
  // Every property of the types, listed by the compiler; `?` marks the optional ones.
  const code = {
    id: 1, object: 1, status: 1, usage: 1, amount: 1, currency: 1, name: '?', description: '?', reference: '?', customer_id: '?', connection_id: 1, provider: '?',
    image_url: '?', upi_uri: '?', svg: '?', expires_at: 1, close_reason: '?', closed_at: '?', failure_message: '?', payments_count: 1, amount_received: 1,
    metadata: 1, livemode: 1, created_at: 1, updated_at: 1,
  } satisfies Record<keyof QRCode, 1 | '?'>;
  expect(Object.keys(code).sort()).toEqual(propertiesOf('QRCode'));
  expect(Object.entries(code).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('QRCode'));
  expect([...QR_STATUSES].sort()).toEqual(enumOfProperty('QRCode', 'status'));
  for (const schema of ['QRCode', 'QRCodeCreateRequest']) expect([schema, [...QR_USAGES].sort()]).toEqual([schema, enumOfProperty(schema, 'usage')]);
  expect(Object.keys(CLOSE_REASONS).sort()).toEqual(enumOfProperty('QRCode', 'close_reason'));

  const create = Object.keys({
    usage: 1, amount: 1, currency: 1, name: 1, description: 1, reference: 1, customer_id: 1, connection_id: 1, expires_at: 1, metadata: 1,
  } satisfies Record<keyof QRCodeCreateRequest, 1>).sort();
  expect(create).toEqual(propertiesOf('QRCodeCreateRequest'));
  expect(Object.keys({ amount: 1 } satisfies Record<keyof QRCodeTestPaymentRequest, 1>)).toEqual(propertiesOf('QRCodeTestPaymentRequest'));
  // The form sends only what the API takes, and everything it needs.
  const full = readQR({ ...emptyQR(), usage: 'single_use', amount: '250', name: 'Counter 1', description: 'Tea', reference: 'C-1', expires: '2999-01-01T10:00' }, Date.parse('2998-12-31T00:00:00Z'));
  expect(full.errors).toEqual({});
  expect(Object.keys(full.body).sort()).toEqual(['amount', 'currency', 'description', 'expires_at', 'name', 'reference', 'usage']);
  expect(Object.keys(full.body).filter((p) => !create.includes(p))).toEqual([]);
  expect(requiredOf('QRCodeCreateRequest').filter((p) => !(p in readQR(emptyQR()).body))).toEqual([]);
  // The form's fields are properties of the request, so the server's errors land on them.
  expect(FORM_FIELDS.filter((f) => !create.includes(f))).toEqual([]);
  // The payments of a code, and a payment's code.
  expect(propertiesOf('Payment')).toContain('qr_code_id');
  expect(Object.keys({ qr_code_id: 1 } satisfies Pick<Record<keyof PaymentListFilters, 1>, 'qr_code_id'>)).toEqual(['qr_code_id']);
  expect(openapi.split('\n  /v1/payments:\n')[1]?.split(/\n {2}\/v1\//)[0]).toContain('- name: qr_code_id\n');
});

it('calls QR code routes that exist', () => {
  const endpoints = readFileSync('src/api/endpoints.ts', 'utf8');
  const used = new Set(Array.from(endpoints.matchAll(/['`](\/v1\/qr_codes[^'`]*)['`]/g), (m) => m[1]!.replace(/\$\{enc\(id\)\}/, '{id}')));
  expect([...used].sort()).toEqual(['/v1/qr_codes', '/v1/qr_codes/{id}', '/v1/qr_codes/{id}/close', '/v1/qr_codes/{id}/test_payment']);
  for (const path of used) expect(openapi).toContain(`\n  ${path}:\n`);
  // A connection says whether it makes codes.
  expect(schemaBlock('AdapterCapabilities')).toMatch(/\n {8}qr_codes:\n/);
});

it('reads virtual accounts as the API gives them, and sends what it takes', () => {
  // Every property of the types, listed by the compiler; `?` marks the optional ones.
  const account = {
    id: 1, object: 1, status: 1, receivers: 1, bank_account: '?', vpa: '?', currency: 1, name: '?', description: '?', reference: '?', customer_id: '?',
    connection_id: 1, provider: '?', expires_at: 1, close_reason: '?', closed_at: '?', failure_message: '?', payments_count: 1, amount_received: 1,
    metadata: 1, livemode: 1, created_at: 1, updated_at: 1,
  } satisfies Record<keyof VirtualAccount, 1 | '?'>;
  expect(Object.keys(account).sort()).toEqual(propertiesOf('VirtualAccount'));
  expect(Object.entries(account).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('VirtualAccount'));
  expect([...VA_STATUSES].sort()).toEqual(enumOfProperty('VirtualAccount', 'status'));
  expect(Object.keys(VA_CLOSE_REASONS).sort()).toEqual(enumOfProperty('VirtualAccount', 'close_reason'));
  for (const schema of ['VirtualAccount', 'VirtualAccountCreateRequest']) expect([schema, [...VA_RECEIVERS].sort()]).toEqual([schema, itemEnumOf(schema, 'receivers')]);
  // The bank account a customer pays to.
  const bank = schemaBlock('VirtualAccount').split('\n        bank_account:\n')[1]?.split(/\n {8}[a-z]/)[0] ?? '';
  expect(Array.from(bank.matchAll(/^ {12}([a-z_]+):$/gm), (m) => m[1]).sort()).toEqual(['account_number', 'bank_name', 'beneficiary_name', 'ifsc']);

  const create = Object.keys({
    receivers: 1, currency: 1, name: 1, description: 1, reference: 1, customer_id: 1, connection_id: 1, expires_at: 1, metadata: 1,
  } satisfies Record<keyof VirtualAccountCreateRequest, 1>).sort();
  expect(create).toEqual(propertiesOf('VirtualAccountCreateRequest'));
  expect(Object.keys({ amount: 1, mode: 1 } satisfies Record<keyof VirtualAccountTestTransferRequest, 1>).sort()).toEqual(propertiesOf('VirtualAccountTestTransferRequest'));
  expect(requiredOf('VirtualAccountTestTransferRequest')).toEqual(['amount']);
  const modes = schemaBlock('VirtualAccountTestTransferRequest').split('enum:')[1] ?? '';
  expect(Array.from(modes.matchAll(/^ {10}- ([A-Z]+)$/gm), (m) => m[1]).sort()).toEqual([...TRANSFER_MODES].sort());
  // The form sends only what the API takes, and everything it needs.
  const full = readVA(
    { ...emptyVA('cus_01J'), upi: true, name: 'Acme Traders', description: 'Invoices', reference: 'ACME-1', expires: '2999-01-01T10:00' },
    Date.parse('2998-12-31T00:00:00Z'),
  );
  expect(full.errors).toEqual({});
  expect(Object.keys(full.body).sort()).toEqual(['customer_id', 'description', 'expires_at', 'name', 'receivers', 'reference']);
  expect(Object.keys(full.body).filter((p) => !create.includes(p))).toEqual([]);
  expect(requiredOf('VirtualAccountCreateRequest').filter((p) => !(p in readVA(emptyVA()).body))).toEqual([]);
  // The form's fields are properties of the request, so the server's errors land on them.
  expect(VA_FORM_FIELDS.filter((f) => !create.includes(f))).toEqual([]);
  // The credits of an account, a credit's account, and how it was sent.
  expect(propertiesOf('Payment')).toContain('virtual_account_id');
  expect(Object.keys({ virtual_account_id: 1 } satisfies Pick<Record<keyof PaymentListFilters, 1>, 'virtual_account_id'>)).toEqual(['virtual_account_id']);
  expect(openapi.split('\n  /v1/payments:\n')[1]?.split(/\n {2}\/v1\//)[0]).toContain('- name: virtual_account_id\n');
  const details = schemaBlock('PaymentMethod').split('\n        details:\n')[1] ?? '';
  const transfer = details.split('\n            bank_transfer:\n')[1]?.split(/\n {12}[a-z]/)[0] ?? '';
  expect(Array.from(transfer.matchAll(/^ {16}([a-z_0-9]+):$/gm), (m) => m[1]).sort()).toEqual(['mode', 'payer_account_last4', 'payer_ifsc']);
  expect(Array.from(transfer.split('enum:')[1]?.matchAll(/^ {18}- ([A-Z]+)$/gm) ?? [], (m) => m[1]).sort()).toEqual([...TRANSFER_MODES].sort());
  for (const flat of ['transfer_mode', 'payer_account_last4', 'payer_ifsc']) expect(details).toContain(`\n            ${flat}:\n`);
});

it('calls virtual account routes that exist', () => {
  const endpoints = readFileSync('src/api/endpoints.ts', 'utf8');
  const used = new Set(Array.from(endpoints.matchAll(/['`](\/v1\/virtual_accounts[^'`]*)['`]/g), (m) => m[1]!.replace(/\$\{enc\(id\)\}/, '{id}')));
  expect([...used].sort()).toEqual(['/v1/virtual_accounts', '/v1/virtual_accounts/{id}', '/v1/virtual_accounts/{id}/close', '/v1/virtual_accounts/{id}/test_transfer']);
  for (const path of used) expect(openapi).toContain(`\n  ${path}:\n`);
  // A connection says whether it opens accounts, and the list filters by customer.
  expect(schemaBlock('AdapterCapabilities')).toMatch(/\n {8}virtual_accounts:\n/);
  const list = openapi.split('\n  /v1/virtual_accounts:\n')[1]?.split(/\n {2}\/v1\//)[0] ?? '';
  for (const q of ['status', 'customer_id', 'reference']) expect(list).toContain(`- name: ${q}\n`);
});

it('reads transfers and recipients as the API gives them, and sends what it takes', () => {
  // Every property of the types, listed by the compiler; `?` marks the optional ones.
  const recipient = {
    id: 1, object: 1, connection_id: 1, provider_account_id: 1, name: 1, reference: '?', status: 1, metadata: 1, livemode: 1, created_at: 1, updated_at: 1,
  } satisfies Record<keyof TransferRecipient, 1 | '?'>;
  expect(Object.keys(recipient).sort()).toEqual(propertiesOf('TransferRecipient'));
  expect(Object.entries(recipient).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('TransferRecipient'));
  expect([...RECIPIENT_STATUSES].sort()).toEqual(enumOfProperty('TransferRecipient', 'status'));
  expect([...RECIPIENT_STATUSES].sort()).toEqual(enumOfProperty('TransferRecipientUpdateRequest', 'status'));
  const transfer = {
    id: 1, object: 1, payment_id: 1, recipient_id: 1, amount: 1, currency: 1, status: 1, amount_reversed: 1, on_hold: 1, hold_until: 1,
    settlement_status: '?', failure_code: '?', failure_message: '?', description: '?', metadata: 1, livemode: 1, created_at: 1, processed_at: '?',
  } satisfies Record<keyof Transfer, 1 | '?'>;
  expect(Object.keys(transfer).sort()).toEqual(propertiesOf('Transfer'));
  expect(Object.entries(transfer).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('Transfer'));
  expect([...TRANSFER_STATUSES].sort()).toEqual(enumOfProperty('Transfer', 'status'));
  const reversal = {
    id: 1, object: 1, transfer_id: 1, amount: 1, status: 1, failure_message: '?', refund_id: '?', livemode: 1, created_at: 1,
  } satisfies Record<keyof TransferReversal, 1 | '?'>;
  expect(Object.keys(reversal).sort()).toEqual(propertiesOf('TransferReversal'));
  expect(Object.entries(reversal).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('TransferReversal'));
  expect([...REVERSAL_STATUSES].sort()).toEqual(enumOfProperty('TransferReversal', 'status'));

  // Requests.
  const create = Object.keys({ connection_id: 1, provider_account_id: 1, name: 1, reference: 1, metadata: 1 } satisfies Record<keyof TransferRecipientCreateRequest, 1>).sort();
  expect(create).toEqual(propertiesOf('TransferRecipientCreateRequest'));
  expect(requiredOf('TransferRecipientCreateRequest')).toEqual(['name', 'provider_account_id']);
  expect(Object.keys({ name: 1, status: 1, metadata: 1 } satisfies Record<keyof TransferRecipientUpdateRequest, 1>).sort()).toEqual(propertiesOf('TransferRecipientUpdateRequest'));
  expect(Object.keys({ transfers: 1 } satisfies Record<keyof TransferCreateRequest, 1>)).toEqual(propertiesOf('TransferCreateRequest'));
  const items = schemaBlock('TransferCreateRequest').split('\n          items:\n')[1] ?? '';
  const input = Object.keys({ recipient_id: 1, amount: 1, on_hold: 1, hold_until: 1, description: 1, metadata: 1 } satisfies Record<keyof TransferInput, 1>).sort();
  expect(Array.from(items.matchAll(/^ {14}([a-z_]+):$/gm), (m) => m[1]).sort()).toEqual(input);
  expect(schemaBlock('TransferCreateRequest')).toContain('maxItems: 10');
  expect(Object.keys({ amount: 1 } satisfies Record<keyof TransferReversalCreateRequest, 1>)).toEqual(propertiesOf('TransferReversalCreateRequest'));
  expect(Object.keys({ hold_until: 1 } satisfies Record<keyof TransferHoldRequest, 1>)).toEqual(propertiesOf('TransferHoldRequest'));

  // The forms send only what the API takes, and everything it needs; their fields are properties, so the server's errors land on them.
  const full = readRecipient({ ...emptyRecipient(), providerAccountId: 'acc_1', name: 'Seller A', reference: 'S-A', connection: 'conn_1' });
  expect(full.errors).toEqual({});
  expect(Object.keys(full.body).filter((p) => !create.includes(p))).toEqual([]);
  expect(requiredOf('TransferRecipientCreateRequest').filter((p) => !(p in full.body))).toEqual([]);
  expect(RECIPIENT_FIELDS.filter((f) => !create.includes(f))).toEqual([]);
  const rows = readRows([{ ...emptyRow(), recipient: 'trcp_1', amount: '10', onHold: true, holdUntil: '2999-01-01T10:00', description: 'Order 1' }], 'INR', 1000, Date.parse('2998-12-31T00:00:00Z'));
  expect(rows.errors).toEqual([{}]);
  expect(Object.keys(rows.body[0]!).sort()).toEqual(['amount', 'description', 'hold_until', 'on_hold', 'recipient_id']);
  expect(ROW_FIELDS.filter((f) => !input.includes(f))).toEqual([]);
});

it('calls transfer routes that exist', () => {
  const endpoints = readFileSync('src/api/endpoints.ts', 'utf8');
  const used = new Set(
    Array.from(endpoints.matchAll(/['`](\/v1\/(?:transfer_recipients|transfers|payments\/\$\{enc\(paymentId\)\}\/transfer(?:s|_plan))[^'`]*)['`]/g), (m) =>
      m[1]!.replace(/\$\{enc\((?:id|paymentId)\)\}/, '{id}'),
    ),
  );
  expect([...used].sort()).toEqual([
    '/v1/payments/{id}/transfer_plan', '/v1/payments/{id}/transfers', '/v1/transfer_recipients', '/v1/transfer_recipients/{id}', '/v1/transfers', '/v1/transfers/{id}',
    '/v1/transfers/{id}/hold', '/v1/transfers/{id}/release', '/v1/transfers/{id}/reversals',
  ]);
  for (const path of used) expect(openapi).toContain(`\n  ${path}:\n`);
  // A connection says whether it makes transfers; the lists filter as the pages do.
  expect(schemaBlock('AdapterCapabilities')).toMatch(/\n {8}transfers:\n/);
  const list = openapi.split('\n  /v1/transfers:\n')[1]?.split(/\n {2}\/v1\//)[0] ?? '';
  for (const q of ['status', 'payment_id', 'recipient_id']) expect(list).toContain(`- name: ${q}\n`);
  const recipients = openapi.split('\n  /v1/transfer_recipients:\n')[1]?.split(/\n {2}\/v1\//)[0] ?? '';
  for (const q of ['status', 'reference']) expect(recipients).toContain(`- name: ${q}\n`);
  // The reversals and the hold of a transfer, and the scopes the pages check.
  expect(openapi.split('\n  /v1/transfer_recipients:\n')[1]?.split('\n    get:\n')[0]).toContain('- connections:write');
  expect(openapi.split('\n  /v1/payments/{id}/transfers:\n')[1]?.split(/\n {2}\/v1\//)[0]).toContain('- payments:write');
  // A payment's split plan is read as the payment; 404 when it has none.
  const plan = openapi.split('\n  /v1/payments/{id}/transfer_plan:\n')[1]?.split(/\n {2}\/v1\//)[0] ?? '';
  expect(plan).toContain('- payments:read');
  expect(plan).toContain("\n        '404':\n");
  expect(plan).toContain("$ref: '#/components/schemas/TransferPlan'");
});

it('reads split plans as the API gives them, and sends what it takes', () => {
  // Every property of the types, listed by the compiler; `?` marks the optional ones.
  const item = { recipient_id: 1, amount: '?', percent: '?', on_hold: '?', hold_days: '?', description: '?' } satisfies Record<keyof TransferPlanItem, 1 | '?'>;
  expect(Object.keys(item).sort()).toEqual(propertiesOf('TransferPlanItem'));
  expect(Object.entries(item).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('TransferPlanItem'));
  const plan = {
    object: 1, payment_id: 1, status: 1, transfers: 1, transfer_ids: 1, failure_message: '?', livemode: 1, created_at: 1, updated_at: 1,
  } satisfies Record<keyof TransferPlan, 1 | '?'>;
  expect(Object.keys(plan).sort()).toEqual(propertiesOf('TransferPlan'));
  expect(Object.entries(plan).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('TransferPlan'));
  expect([...PLAN_STATUSES].sort()).toEqual(enumOfProperty('TransferPlan', 'status'));
  // The limits the editor checks.
  expect(schemaBlock('TransferPlanItems')).toContain(`maxItems: ${MAX_PLAN_ROWS}`);
  expect(schemaBlock('TransferPlanItem').split('\n        hold_days:\n')[1]?.split(/\n {8}[a-z]/)[0]).toContain(`maximum: ${MAX_HOLD_DAYS}`);
  const percent = schemaBlock('TransferPlanItem').split('\n        percent:\n')[1]?.split(/\n {8}[a-z]/)[0] ?? '';
  expect(percent).toContain('minimum: 0.01');
  expect(percent).toContain('maximum: 100');

  // The plan is given on payments, checkout sessions and payment links, and read back on sessions and links.
  for (const schema of ['PaymentCreateRequest', 'CheckoutSession', 'CheckoutSessionCreateRequest', 'PaymentLink', 'PaymentLinkCreateRequest']) {
    expect([schema, schemaBlock(schema)]).toEqual([schema, expect.stringContaining("\n        transfers:\n          $ref: '#/components/schemas/TransferPlanItems'\n")]);
  }
  // An item of a payment page has its own plan, and a refund of a batch takes transfers back.
  for (const schema of ['PaymentPageItem', 'PaymentPageItemInput']) expect(propertiesOf(schema)).toContain('transfers');
  expect(propertiesOf('BatchRefundRow')).toContain('reverse_transfers');
  // Links, subscriptions and payment pages: replaced by a list, ended by null.
  for (const schema of ['Subscription', 'SubscriptionCreateRequest', 'PaymentPage', 'PaymentPageCreateRequest', 'MandateExecutionCreateRequest']) {
    expect([schema, propertiesOf(schema)]).toEqual([schema, expect.arrayContaining(['transfers'])]);
  }
  for (const schema of ['SubscriptionUpdateRequest', 'PaymentPageUpdateRequest', 'PaymentLinkUpdateRequest']) {
    const prop = schemaBlock(schema).split('\n        transfers:\n')[1]?.split(/\n {8}[a-z]/)[0] ?? '';
    expect([schema, prop]).toEqual([schema, expect.stringContaining("$ref: '#/components/schemas/TransferPlanItems'")]);
    expect([schema, prop]).toEqual([schema, expect.stringMatching(/type: ['"]?null/)]);
  }
  const recurring = ['transfers'] satisfies (keyof Subscription & keyof PaymentPage & keyof SubscriptionInput)[];
  expect(recurring).toEqual(['transfers']);
  const typed = ['transfers'] satisfies (keyof PaymentLink & keyof CheckoutSession & keyof PaymentLinkInput)[];
  expect(typed).toEqual(['transfers']);

  // The editor sends only what the API takes; its fields are properties, so the server's errors land on them.
  const read = readPlan(
    [
      { ...emptyPlanRow(), recipient: 'trcp_1', percent: '87.5', onHold: true, holdDays: '7', description: 'Seller share' },
      { ...emptyPlanRow(), recipient: 'trcp_2', by: 'amount', amount: '20' },
    ],
    { currency: 'INR', amount: 50_000, connectionOf: () => 'conn_1' },
  );
  expect(read.errors).toEqual([{}, {}]);
  expect(Object.keys(read.body[0]!).sort()).toEqual(['description', 'hold_days', 'on_hold', 'percent', 'recipient_id']);
  expect(Object.keys(read.body[1]!).sort()).toEqual(['amount', 'recipient_id']);
  for (const b of read.body) expect(Object.keys(b).filter((p) => !(p in item))).toEqual([]);
  expect(PLAN_FIELDS.filter((f) => !(f in item))).toEqual([]);

  // The event of a plan that failed carries the plan.
  const event = openapi.split('\n  transfer_plan.failed:\n')[1]?.split(/\n {2}[a-z_]+\.[a-z_.]+:\n/)[0] ?? '';
  expect(event).toContain("$ref: '#/components/schemas/TransferPlan'");
});

it('reads how a refund takes transfers back as the API gives it, and asks for it as the API takes it', () => {
  const tr = {
    object: 1, refund_id: 1, payment_id: 1, status: 1, reversal_ids: 1, failure_message: '?', livemode: 1, created_at: 1, updated_at: 1,
  } satisfies Record<keyof RefundTransferReversal, 1 | '?'>;
  expect(Object.keys(tr).sort()).toEqual(propertiesOf('RefundTransferReversal'));
  expect(Object.entries(tr).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf('RefundTransferReversal'));
  expect([...REFUND_REVERSAL_STATUSES].sort()).toEqual(enumOfProperty('RefundTransferReversal', 'status'));
  // The refund form sends reverse_transfers, which both refund requests take.
  const flag = ['reverse_transfers'] satisfies (keyof CreateRefundRequest)[];
  for (const schema of ['RefundCreateRequest', 'PaymentRefundCreateRequest']) expect([schema, propertiesOf(schema)]).toEqual([schema, expect.arrayContaining(flag)]);
  // Read as the payment; 404 for a refund made without reverse_transfers.
  const endpoints = readFileSync('src/api/endpoints.ts', 'utf8');
  expect(endpoints).toContain('`/v1/refunds/${enc(id)}/transfer_reversal`');
  const route = openapi.split('\n  /v1/refunds/{id}/transfer_reversal:\n')[1]?.split(/\n {2}\/v1\//)[0] ?? '';
  expect(route).toContain('- payments:read');
  expect(route).toContain("\n        '404':\n");
  expect(route).toContain("$ref: '#/components/schemas/RefundTransferReversal'");
  // The event of a refund whose transfers could not all be taken back carries the same object.
  const event = openapi.split('\n  refund_transfer_reversal.failed:\n')[1]?.split(/\n {2}[a-z_]+\.[a-z_.]+:\n/)[0] ?? '';
  expect(event).toContain("$ref: '#/components/schemas/RefundTransferReversal'");
});

it('reads the statements of recipients as the API gives them', () => {
  const entry = {
    id: 1, object: 1, type: 1, recipient_id: 1, transfer_id: 1, payment_id: 1, order_id: '?', reversal_id: '?', refund_id: '?', amount: 1, currency: 1, description: '?',
    livemode: 1, created_at: 1,
  } satisfies Record<keyof TransferEntry, 1 | '?'>;
  const total = {
    id: 1, object: 1, recipient_id: '?', recipient_name: '?', recipient_reference: '?', currency: 1, transferred: 1, transfer_count: 1, reversed: 1, reversal_count: 1,
    net: 1, livemode: 1,
  } satisfies Record<keyof TransferTotal, 1 | '?'>;
  for (const [schema, fields] of [['TransferEntry', entry], ['TransferTotal', total]] as const) {
    expect(Object.keys(fields).sort()).toEqual(propertiesOf(schema));
    expect(Object.entries(fields).filter(([, v]) => v === 1).map(([k]) => k).sort()).toEqual(requiredOf(schema));
  }
  for (const [path, schema, params] of [
    ['transfer_entries', 'TransferEntryList', ['from', 'to', 'recipient_id']],
    ['transfer_totals', 'TransferTotalList', ['from', 'to', 'group_by', 'recipient_id']],
  ] as const) {
    const route = openapi.split(`\n  /v1/${path}:\n`)[1]?.split(/\n {2}\/v1\//)[0] ?? '';
    for (const p of params) expect(route).toContain(`- name: ${p}\n`);
    expect(route).toContain('- payments:read');
    expect(route).toContain(`$ref: '#/components/schemas/${schema}'`);
  }
});
