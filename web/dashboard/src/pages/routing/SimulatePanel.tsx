import { useState } from 'react';
import type { FormEvent } from 'react';
import { routing } from '../../api/endpoints';
import type { PolicyDocument, RoutingDecision, SimulationPayment, SimulationRequest } from '../../api/types';
import { Button } from '../../components/Button';
import { SelectField, TextAreaField, TextField } from '../../components/Field';
import { parseMajorToMinor } from '../../lib/money';
import { CURRENCIES, METHODS } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { DecisionView } from './DecisionView';

export interface SampleDraft {
  amount: string;
  currency: string;
  method: string;
  flow: string;
  cardNetwork: string;
  issuerCountry: string;
  cardType: string;
  bankCode: string;
  walletProvider: string;
  channel: string;
  metadata: string;
}

export const DEFAULT_SAMPLE: SampleDraft = {
  amount: '2500.00',
  currency: 'INR',
  method: 'upi',
  flow: 'intent',
  cardNetwork: '',
  issuerCountry: '',
  cardType: '',
  bankCode: '',
  walletProvider: '',
  channel: 'web',
  metadata: '{}',
};

/** Builds the simulation's sample payment; returns an error string when invalid. */
export function buildSamplePayment(s: SampleDraft): SimulationPayment | string {
  const amount = parseMajorToMinor(s.amount, s.currency);
  if (amount === null || amount <= 0) return `Enter a positive amount in ${s.currency}`;
  let metadata: Record<string, string> = {};
  try {
    const m: unknown = JSON.parse(s.metadata || '{}');
    if (typeof m !== 'object' || m === null || Array.isArray(m)) return 'Metadata must be a JSON object';
    metadata = Object.fromEntries(Object.entries(m as Record<string, unknown>).map(([k, v]) => [k, String(v)]));
  } catch {
    return 'Metadata is not valid JSON';
  }
  const pm: SimulationPayment['payment_method'] = { type: s.method };
  if (s.method === 'upi') pm.upi = { flow: s.flow || 'intent' };
  if (s.method === 'card') {
    pm.card = {
      ...(s.cardNetwork ? { network: s.cardNetwork } : {}),
      ...(s.issuerCountry ? { issuer_country: s.issuerCountry.toUpperCase() } : {}),
      ...(s.cardType ? { type: s.cardType } : {}),
    };
  }
  if (s.method === 'netbanking') pm.netbanking = { bank_code: s.bankCode };
  if (s.method === 'wallet') pm.wallet = { provider: s.walletProvider };
  return { amount, currency: s.currency, payment_method: pm, channel: s.channel || undefined, metadata };
}

/** Simulate a sample payment against a policy (saved by id, or the unsaved document). */
export function SimulatePanel({ policyId, document }: { policyId?: string; document?: PolicyDocument }) {
  const [s, setS] = useState<SampleDraft>(DEFAULT_SAMPLE);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<{ decision: RoutingDecision; currency: string } | null>(null);
  const sim = useApiMutation({
    fn: (body: SimulationRequest, key) => routing.simulate(body, key),
    onSuccess: (d, v) => setResult({ decision: d, currency: v.payment.currency }),
  });
  const set = (k: keyof SampleDraft, v: string) => setS((x) => ({ ...x, [k]: v }));

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const payment = buildSamplePayment(s);
    if (typeof payment === 'string') {
      setError(payment);
      return;
    }
    setError(null);
    sim.mutate(document ? { payment, document } : { payment, policy_id: policyId });
  };

  return (
    <div>
      <form onSubmit={submit} className="form" aria-label="Sample payment">
        <div className="grid-3">
          <TextField label={`Amount (${s.currency})`} inputMode="decimal" value={s.amount} onChange={(e) => set('amount', e.target.value)} required />
          <SelectField label="Currency" value={s.currency} onChange={(e) => set('currency', e.target.value)} options={CURRENCIES} />
          <SelectField label="Method" value={s.method} onChange={(e) => set('method', e.target.value)} options={METHODS} />
          {s.method === 'upi' && (
            <SelectField label="UPI flow" value={s.flow} onChange={(e) => set('flow', e.target.value)} options={['intent', 'qr', 'collect']} />
          )}
          {s.method === 'card' && (
            <>
              <TextField label="Card network" placeholder="visa" value={s.cardNetwork} onChange={(e) => set('cardNetwork', e.target.value)} />
              <TextField label="Issuer country" placeholder="IN" maxLength={2} value={s.issuerCountry} onChange={(e) => set('issuerCountry', e.target.value)} />
              <SelectField label="Card type" value={s.cardType} placeholder="Unknown" onChange={(e) => set('cardType', e.target.value)} options={['credit', 'debit', 'prepaid']} />
            </>
          )}
          {s.method === 'netbanking' && <TextField label="Bank code" placeholder="HDFC" value={s.bankCode} onChange={(e) => set('bankCode', e.target.value)} />}
          {s.method === 'wallet' && <TextField label="Wallet provider" placeholder="paytm" value={s.walletProvider} onChange={(e) => set('walletProvider', e.target.value)} />}
          <SelectField label="Channel" value={s.channel} onChange={(e) => set('channel', e.target.value)} options={['web', 'app', 'pos', 'api']} />
        </div>
        <TextAreaField label="Metadata (JSON)" rows={2} className="mono-input" value={s.metadata} onChange={(e) => set('metadata', e.target.value)} />
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <div className="form-actions">
          <Button type="submit" variant="primary" loading={sim.isPending}>
            Simulate
          </Button>
        </div>
      </form>
      {result && (
        <div aria-live="polite">
          <h3>Simulation result (nothing was created)</h3>
          <DecisionView decision={result.decision} currency={result.currency} />
        </div>
      )}
    </div>
  );
}
