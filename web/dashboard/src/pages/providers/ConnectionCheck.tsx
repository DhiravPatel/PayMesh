import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { connections, payments } from '../../api/endpoints';
import type { Connection, ConnectionCheckStep } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Callout, Section } from '../../components/Misc';
import { QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime } from '../../lib/format';
import { currencyExponent, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { TEST_DATA } from './testData';

const STEP: Record<string, string> = {
  credentials: 'Keys accepted',
  payment: 'Payment taken',
  webhook: 'Webhook received',
  status_lookup: 'Status lookup answered',
  refund: 'Refund accepted',
};

/** Whether a connection has proved itself with a real payment, for the providers list. */
export function CheckBadge({ connection: c }: { connection: Connection }) {
  if (c.verified_at) return <Badge tone="success">Passed</Badge>;
  return <Badge tone={c.environment === 'live' ? 'warning' : 'neutral'}>Not finished</Badge>;
}

const defaultAmount = (currency: string) => (currency === 'INR' || currencyExponent(currency) === 0 ? '100' : '1');

/** What the connection has proved with real traffic, and a test payment to prove the rest. */
export function ConnectionCheck({ connection: c }: { connection: Connection }) {
  const live = c.environment === 'live';
  const canManage = useCan('connections:manage');
  const [open, setOpen] = useState(false);
  const q = useQuery({
    queryKey: ['connections', 'check', c.id],
    queryFn: () => connections.verification(c.id),
    refetchInterval: (query) => (query.state.data?.verified ? false : 5_000),
  });
  const paid = q.data?.checks.find((s) => s.name === 'payment')?.payment_id;
  const ask = useApiMutation({ fn: (id: string, key) => payments.sync(id, key), invalidate: [['connections', 'check', c.id]] });

  const action = (s: ConnectionCheckStep) => {
    if (s.status !== 'passed' && paid && s.name === 'status_lookup') {
      return (
        <Button size="sm" onClick={() => ask.mutate(paid)} loading={ask.isPending}>
          Ask the provider now
        </Button>
      );
    }
    if (s.status !== 'passed' && paid && s.name === 'refund') return <Link to={`/payments/${paid}`}>Open the payment to refund it</Link>;
    if (s.message) return s.message;
    return s.payment_id ? <Link to={`/payments/${s.payment_id}`}>View payment</Link> : '—';
  };

  return (
    <>
      <Section
        title="Connection check"
        id="conn-check"
        actions={
          canManage &&
          c.status !== 'disabled' && (
            <Button variant={q.data?.verified ? 'secondary' : 'primary'} onClick={() => setOpen(true)}>
              Make a test payment
            </Button>
          )
        }
      >
        <QueryState query={q}>
          {q.data && (
            <>
              {live && !q.data.verified && (
                <Callout tone="warning">
                  This live connection has not passed its check since its keys or settings last changed.{' '}
                  {c.status === 'active'
                    ? 'It can already receive customer payments. Make a small test payment and refund it.'
                    : 'Customers cannot use it yet. Make a small test payment, refund it, then enable the connection.'}
                </Callout>
              )}
              <p className="muted">Each step passes only when it really happens with {live ? 'your live account' : 'your test account'}. New keys or settings start the check again.</p>
              <Table<ConnectionCheckStep>
                caption="Connection check"
                captionHidden
                rows={q.data.checks}
                rowKey={(s) => s.name}
                columns={[
                  { header: 'Step', cell: (s) => STEP[s.name] ?? s.name },
                  { header: 'Result', cell: (s) => <StatusBadge status={s.status} /> },
                  { header: 'When', cell: (s) => (s.passed_at ? formatDateTime(s.passed_at) : '—'), priority: 'low' },
                  { header: 'Next', cell: action },
                ]}
              />
            </>
          )}
        </QueryState>
      </Section>
      <TestPaymentDialog connection={c} open={open} onClose={() => setOpen(false)} />
    </>
  );
}

function TestPaymentDialog({ connection: c, open, onClose }: { connection: Connection; open: boolean; onClose: () => void }) {
  const live = c.environment === 'live';
  const currencies = c.currencies.length ? c.currencies : ['INR'];
  const [currency, setCurrency] = useState(currencies.includes('INR') ? 'INR' : currencies[0]!);
  const [amount, setAmount] = useState(defaultAmount(currency));
  const minor = parseMajorToMinor(amount, currency);
  const create = useApiMutation({ fn: (v: { amount: number; currency: string }, key) => connections.testPayment(c.id, v, key) });
  const data = live ? undefined : TEST_DATA[c.provider];
  const close = () => {
    create.reset();
    onClose();
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (minor) create.mutate({ amount: minor, currency });
  };

  return (
    <Dialog open={open} onClose={close} title="Make a test payment" busy={create.isPending}>
      <form className="form" onSubmit={submit}>
        {live && <Callout tone="warning">This takes real money. Pay with your own card or UPI, then refund it. The provider may keep its fee.</Callout>}
        {create.data ? (
          <p>The payment page is ready. Open it, pay, then come back here: the steps update on their own.</p>
        ) : (
          <>
            <p>The payment goes through {c.display_name} only, whatever your routing policy says.</p>
            <TextField label="Amount" inputMode="decimal" value={amount} onChange={(e) => setAmount(e.target.value)} error={minor ? null : `Enter an amount in ${currency}`} required />
            <SelectField
              label="Currency"
              value={currency}
              options={currencies}
              onChange={(e) => {
                setCurrency(e.target.value);
                setAmount(defaultAmount(e.target.value));
              }}
            />
          </>
        )}
        {data && (
          <div>
            <p>
              <strong>Pay with</strong>
            </p>
            <ul>
              {data.pay.map((p) => (
                <li key={p}>{p}</li>
              ))}
            </ul>
            {data.docs && (
              <p className="small">
                <a href={data.docs} target="_blank" rel="noreferrer noopener">
                  More test cards in the provider’s documentation
                </a>
              </p>
            )}
          </div>
        )}
        <div className="form-actions">
          <Button onClick={close}>{create.data ? 'Close' : 'Cancel'}</Button>
          {create.data ? (
            <a className="btn btn--primary" href={create.data.url} target="_blank" rel="noreferrer noopener">
              Open the payment page
            </a>
          ) : (
            <Button type="submit" variant="primary" loading={create.isPending} disabled={!minor}>
              Continue
            </Button>
          )}
        </div>
      </form>
    </Dialog>
  );
}
