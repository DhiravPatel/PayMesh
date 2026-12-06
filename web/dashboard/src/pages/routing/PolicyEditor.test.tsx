import { useState } from 'react';
import { describe, expect, it } from 'vitest';
import { fireEvent, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import type { PolicyDocument } from '../../api/types';
import { checkPolicy, describeCondition, parsePolicyJson, serializePolicy, textToValue } from '../../lib/policy';
import { PolicyEditor } from './PolicyEditor';

/** Spec 06 §6.3 example (plus an unknown key that must survive round trips). */
const SPEC_POLICY: PolicyDocument = {
  name: 'default-india',
  description: 'UPI to Cashfree, domestic cards to Razorpay, international cards to Stripe',
  defaults: {
    max_attempts: 3,
    failover: { enabled: true, on_codes: ['provider_unavailable', 'provider_rate_limited', 'upi_bank_unavailable'] },
  },
  rules: [
    {
      id: 'upi',
      when: { all: [{ field: 'payment_method.type', op: 'eq', value: 'upi' }] },
      strategy: { type: 'priority', connections: ['conn_cashfree', 'conn_razorpay', 'conn_payu'] },
    },
    {
      id: 'international-cards',
      when: {
        all: [
          { field: 'payment_method.type', op: 'eq', value: 'card' },
          { field: 'card.issuer_country', op: 'neq', value: 'IN' },
        ],
      },
      strategy: { type: 'priority', connections: ['conn_stripe', 'conn_razorpay'] },
    },
    {
      id: 'big-netbanking-split',
      when: {
        all: [
          { field: 'payment_method.type', op: 'eq', value: 'netbanking' },
          { field: 'amount', op: 'gte', value: 1000000 },
        ],
      },
      strategy: { type: 'weighted', weights: { conn_razorpay: 70, conn_payu: 30 } },
    },
  ],
  fallback: { type: 'lowest_cost', connections: 'all_eligible' },
  x_future_field: { keep: true },
};

const CONNS = [
  { value: 'conn_cashfree', label: 'Cashfree' },
  { value: 'conn_razorpay', label: 'Razorpay' },
  { value: 'conn_payu', label: 'PayU' },
  { value: 'conn_stripe', label: 'Stripe' },
];

function Harness({ initial, onDoc }: { initial: PolicyDocument; onDoc?: (d: PolicyDocument) => void }) {
  const [doc, setDoc] = useState(initial);
  return (
    <>
      <PolicyEditor
        value={doc}
        onChange={(d) => {
          setDoc(d);
          onDoc?.(d);
        }}
        connections={CONNS}
      />
      <output data-testid="doc">{JSON.stringify(doc)}</output>
    </>
  );
}

const jsonBox = () => screen.getByLabelText('Policy document (JSON)') as HTMLTextAreaElement;
const currentDoc = () => JSON.parse(screen.getByTestId('doc').textContent ?? '{}') as PolicyDocument;

describe('policy model', () => {
  it('serialize → parse is lossless (including unknown keys)', () => {
    const r = parsePolicyJson(serializePolicy(SPEC_POLICY));
    expect(r.ok).toBe(true);
    if (r.ok) expect(r.doc).toEqual(SPEC_POLICY);
  });

  it('reports structural issues with JSON paths', () => {
    expect(parsePolicyJson('{ not json').ok).toBe(false);
    const issues = checkPolicy({ name: '', rules: [{ id: 'a', strategy: {} }, { id: 'a', strategy: { type: 'weighted' } }] });
    expect(issues.map((i) => i.path)).toEqual(['$.name', '$.rules[0].strategy.type', '$.rules[1].id', '$.rules[1].strategy.weights']);
  });

  it('enforces the maximum nesting depth of 4', () => {
    const deep = { all: [{ any: [{ not: { all: [{ any: [{ field: 'amount', op: 'gt', value: 1 }] }] } }] }] };
    const issues = checkPolicy({ name: 'x', rules: [{ id: 'r', when: deep, strategy: { type: 'priority', connections: [] } }] });
    expect(issues.some((i) => i.message.includes('at most 4'))).toBe(true);
  });

  it('converts visual text to typed values per field and operator', () => {
    expect(textToValue('amount', 'gte', '1000000')).toBe(1000000);
    expect(textToValue('amount', 'between', '100, 500')).toEqual([100, 500]);
    expect(textToValue('currency', 'in', 'INR, USD')).toEqual(['INR', 'USD']);
    expect(textToValue('card.issuer_country', 'eq', 'IN')).toBe('IN');
    expect(textToValue('is_recurring', 'eq', 'false')).toBe(false);
  });

  it('describes conditions in plain language', () => {
    expect(describeCondition(SPEC_POLICY.rules[1]!.when)).toBe('payment_method.type equals card AND card.issuer_country does not equal IN');
  });
});

describe('PolicyEditor visual ↔ JSON sync', () => {
  it('renders the visual editor from the document and shows identical JSON', () => {
    render(<Harness initial={SPEC_POLICY} />);
    expect(screen.getByLabelText(/^Policy name/)).toHaveValue('default-india');
    expect(screen.getByLabelText(/^Rule 1 ID/)).toHaveValue('upi');
    expect(screen.getByLabelText(/^Rule 3 ID/)).toHaveValue('big-netbanking-split');
    expect(screen.getByLabelText('Weight for Razorpay')).toHaveValue(70);
    expect(JSON.parse(jsonBox().value)).toEqual(SPEC_POLICY);
  });

  it('visual edits update the JSON (and keep unknown keys)', async () => {
    const user = userEvent.setup();
    render(<Harness initial={SPEC_POLICY} />);

    const name = screen.getByLabelText(/^Policy name/);
    await user.clear(name);
    await user.type(name, 'india-v2');
    await user.click(screen.getByRole('button', { name: 'Add rule' }));

    const json = JSON.parse(jsonBox().value) as PolicyDocument;
    expect(json.name).toBe('india-v2');
    expect(json.rules).toHaveLength(4);
    expect(json.rules[3]).toMatchObject({ id: 'rule-4', strategy: { type: 'priority', connections: [] } });
    expect(json.x_future_field).toEqual({ keep: true });
    expect(currentDoc()).toEqual(json);
  });

  it('editing a condition value visually writes a typed value to JSON', () => {
    render(<Harness initial={SPEC_POLICY} />);
    const rule3 = screen.getByRole('group', { name: 'Rule big-netbanking-split condition, item 2' });
    const value = within(rule3).getByLabelText('Value');
    fireEvent.change(value, { target: { value: '2000000' } });
    const json = JSON.parse(jsonBox().value) as PolicyDocument;
    expect(json.rules[2]!.when).toEqual({
      all: [
        { field: 'payment_method.type', op: 'eq', value: 'netbanking' },
        { field: 'amount', op: 'gte', value: 2000000 },
      ],
    });
  });

  it('JSON edits update the visual editor', () => {
    render(<Harness initial={SPEC_POLICY} />);
    const edited = { ...SPEC_POLICY, name: 'from-json', rules: SPEC_POLICY.rules.slice(0, 1) };
    fireEvent.change(jsonBox(), { target: { value: JSON.stringify(edited, null, 2) } });
    expect(screen.getByLabelText(/^Policy name/)).toHaveValue('from-json');
    expect(screen.queryByLabelText(/^Rule 2 ID/)).not.toBeInTheDocument();
    expect(currentDoc()).toEqual(edited);
  });

  it('invalid JSON shows issues, locks the visual editor and keeps the last valid document', () => {
    render(<Harness initial={SPEC_POLICY} />);
    fireEvent.change(jsonBox(), { target: { value: '{"name": "broken", "rules": [' } });
    expect(screen.getByText(/The JSON has errors/)).toBeInTheDocument();
    expect(screen.getByRole('alert')).toHaveTextContent('Invalid JSON');
    expect(screen.getByLabelText(/^Policy name/)).toBeDisabled();
    expect(currentDoc().name).toBe('default-india');

    fireEvent.change(jsonBox(), { target: { value: serializePolicy({ ...SPEC_POLICY, name: 'fixed' }) } });
    expect(screen.getByLabelText(/^Policy name/)).not.toBeDisabled();
    expect(screen.getByLabelText(/^Policy name/)).toHaveValue('fixed');
  });

  it('full round trip: JSON → visual edit → JSON equals the expected document', () => {
    render(<Harness initial={{ name: 'x', rules: [] }} />);
    fireEvent.change(jsonBox(), { target: { value: serializePolicy(SPEC_POLICY) } });
    fireEvent.change(screen.getByLabelText('Weight for PayU'), { target: { value: '50' } });
    const expected = structuredClone(SPEC_POLICY);
    expected.rules[2]!.strategy.weights = { conn_razorpay: 70, conn_payu: 50 };
    expect(JSON.parse(jsonBox().value)).toEqual(expected);
    expect(currentDoc()).toEqual(expected);
  });
});
