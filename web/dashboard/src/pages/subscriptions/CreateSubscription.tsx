import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate } from 'react-router-dom';
import { plans, subscriptions } from '../../api/endpoints';
import type { SubscriptionInput } from '../../api/endpoints';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { CheckboxField, SelectField, TextField } from '../../components/Field';
import { humanize } from '../../lib/format';
import { MANDATE_METHODS } from '../../lib/mandateMethods';
import { formatMoney } from '../../lib/money';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { SplitPlanEditor, useSplitPlan } from '../transfers/SplitPlanEditor';
import { emptyPlanRow } from '../transfers/plan';
import type { PlanRowDraft } from '../transfers/plan';

const EMPTY = { customer: '', plan: '', method: '', cycles: '', coupon: '' };

/** Subscribes a customer, who approves the payments with the link on the subscription's page. */
export function CreateSubscription({ open, onClose, customerId }: { open: boolean; onClose: () => void; customerId?: string }) {
  const navigate = useNavigate();
  const { environment } = useSession();
  const [f, setF] = useState(EMPTY);
  const [notify, setNotify] = useState(false);
  const [split, setSplit] = useState(false);
  const [rows, setRows] = useState<PlanRowDraft[]>(() => [emptyPlanRow()]);
  const [tried, setTried] = useState(false);
  const set = (key: keyof typeof EMPTY) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value });
  const q = useQuery({ queryKey: ['plans', 'active'], queryFn: () => plans.list({ active: true, limit: 100 }), enabled: open });
  const list = q.data?.data ?? [];
  const plan = list.find((p) => p.id === f.plan) ?? list[0];
  // A method with a currency of its own only works for plans in that currency.
  const methods = Object.entries(MANDATE_METHODS).filter(([, m]) => !m.currency || m.currency === plan?.currency);
  const [method, choice] = methods.find(([id]) => id === f.method) ?? methods[0]!;

  const customer = customerId ?? f.customer.trim();
  const customerError = customer && !customer.startsWith('cus_') ? 'A customer ID starts with cus_' : null;
  const cycles = f.cycles === '' ? undefined : Number(f.cycles);
  const cyclesError = cycles === undefined || (Number.isInteger(cycles) && cycles >= 1 && cycles <= 1200) ? null : 'Enter 1 to 1200';

  const transfers = useSplitPlan(rows, { currency: plan?.currency ?? 'INR', percentOnly: true }, open && split);
  const create = useApiMutation({
    fn: (body: SubscriptionInput, key) => subscriptions.create(body, key),
    invalidate: [['subscriptions'], ['mandates']],
    silentError: true,
    successMessage: 'Subscription created.',
    onSuccess: (s) => {
      setF(EMPTY);
      setSplit(false);
      setRows([emptyPlanRow()]);
      setTried(false);
      onClose();
      navigate(`/subscriptions/${s.id}`);
    },
  });
  const ready = Boolean(customer && plan) && !customerError && !cyclesError;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!ready || !plan) return;
    if (split && transfers.invalid) {
      setTried(true);
      return;
    }
    create.mutate({
      customer_id: customer,
      plan_id: plan.id,
      method: choice.method,
      ...(cycles ? { total_cycles: cycles } : {}),
      ...(f.coupon.trim() ? { coupon: f.coupon.trim() } : {}),
      ...(notify ? { notify_customer: true } : {}),
      ...(split ? { transfers: transfers.body } : {}),
    });
  };

  return (
    <Dialog open={open} onClose={onClose} title="Create subscription" size={split ? 'lg' : 'md'} busy={create.isPending} error={create.error ?? (list.length ? null : q.error)}>
      {q.isSuccess && list.length === 0 ? (
        <p>
          You need a plan first. <Link to="/subscriptions/plans">Create a plan</Link>
        </p>
      ) : (
        <form onSubmit={submit} className="form">
          {!customerId && (
            <TextField label="Customer ID" hint="From the Customers page, e.g. cus_01J…" value={f.customer} onChange={set('customer')} error={customerError} required autoFocus />
          )}
          <SelectField
            label="Plan"
            value={plan?.id ?? ''}
            onChange={set('plan')}
            options={list.map((p) => ({ value: p.id, label: `${p.name}, ${formatMoney(p.amount, p.currency)} ${humanize(p.frequency).toLowerCase()}` }))}
          />
          <SelectField
            label="Method"
            hint={
              plan?.frequency === 'daily' && choice.method.type === 'upi'
                ? 'The customer approves payments “when due” at their bank: a daily UPI AutoPay mandate would take each payment a day late.'
                : undefined
            }
            value={method}
            onChange={set('method')}
            options={methods.map(([value, m]) => ({ value, label: m.label }))}
          />
          <TextField label="Number of payments (optional)" hint="Leave empty to bill until you cancel." inputMode="numeric" value={f.cycles} onChange={set('cycles')} error={cyclesError} />
          <TextField label="Coupon (optional)" hint="Its code or ID, e.g. WELCOME10." value={f.coupon} onChange={set('coupon')} maxLength={64} />
          {environment === 'live' && (
            <CheckboxField
              label="E-mail the customer"
              hint="The approval link, and a note when a payment fails."
              checked={notify}
              onChange={(e) => setNotify(e.target.checked)}
            />
          )}
          <CheckboxField
            label="Split each payment"
            hint="Send parts of every payment on to recipients, such as sellers or partners, once it is captured. The customer then approves at the recipients’ connection."
            checked={split}
            onChange={(e) => {
              setSplit(e.target.checked);
              if (create.isError) create.reset();
            }}
          />
          {split && (
            <SplitPlanEditor
              rows={rows}
              onChange={(r) => {
                setRows(r);
                if (create.isError) create.reset();
              }}
              check={transfers}
              currency={plan?.currency ?? 'INR'}
              percentOnly
              showMissing={tried}
              error={create.error}
            />
          )}
          <div className="form-actions">
            <Button onClick={onClose}>Cancel</Button>
            <Button type="submit" variant="primary" loading={create.isPending} disabled={!ready}>
              Create subscription
            </Button>
          </div>
        </form>
      )}
    </Dialog>
  );
}
