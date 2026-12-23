import { useState } from 'react';
import type { FormEvent } from 'react';
import { plans } from '../../api/endpoints';
import type { PlanInput } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Plan } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { CURRENCIES, useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';

const FREQUENCIES = [
  { value: 'daily', label: 'Every day' },
  { value: 'weekly', label: 'Every week' },
  { value: 'monthly', label: 'Every month' },
  { value: 'quarterly', label: 'Every 3 months' },
  { value: 'half_yearly', label: 'Every 6 months' },
  { value: 'yearly', label: 'Every year' },
];
const EMPTY = { name: '', amount: '', currency: '', frequency: 'monthly', trial: '' };

function CreatePlan({ open, onClose }: { open: boolean; onClose: () => void }) {
  const tenant = useTenant();
  const [f, setF] = useState(EMPTY);
  const set = (key: keyof typeof EMPTY) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value });
  const currency = f.currency || (tenant.data?.default_currency ?? 'INR');
  const amount = parseMajorToMinor(f.amount, currency);
  const trial = f.trial === '' ? 0 : Number(f.trial);
  const trialError = Number.isInteger(trial) && trial >= 0 && trial <= 730 ? null : 'Enter 0 to 730 days';
  const create = useApiMutation({
    fn: (body: PlanInput, key) => plans.create(body, key),
    invalidate: [['plans']],
    silentError: true,
    successMessage: 'Plan created.',
    onSuccess: () => {
      setF(EMPTY);
      onClose();
    },
  });
  const ready = Boolean(f.name.trim() && amount) && !trialError;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!ready || !amount) return;
    create.mutate({ name: f.name.trim(), amount, currency, frequency: f.frequency, ...(trial ? { trial_days: trial } : {}) });
  };
  return (
    <Dialog open={open} onClose={onClose} title="Create plan" busy={create.isPending} error={create.error}>
      <form onSubmit={submit} className="form">
        <TextField label="Name" hint="Customers see it, e.g. Gold membership" value={f.name} onChange={set('name')} maxLength={100} required autoFocus />
        <TextField
          label="Amount"
          hint={`${amount ? `${formatMoney(amount, currency)}. ` : ''}It cannot change later. For a new price, create a new plan.`}
          inputMode="decimal"
          value={f.amount}
          onChange={set('amount')}
          error={f.amount && !amount ? amountHelp(currency) : null}
          required
        />
        <SelectField label="Currency" value={currency} onChange={set('currency')} options={CURRENCIES.includes(currency) ? CURRENCIES : [currency, ...CURRENCIES]} />
        <SelectField
          label="Billed"
          hint={f.frequency === 'daily' ? 'Every day at the hour the subscription started. Each payment gets its own invoice.' : undefined}
          value={f.frequency}
          onChange={set('frequency')}
          options={FREQUENCIES}
        />
        <TextField label="Free trial in days (optional)" inputMode="numeric" value={f.trial} onChange={set('trial')} error={trialError} />
        <div className="form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={create.isPending} disabled={!ready}>
            Create plan
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

export default function PlansList() {
  const [creating, setCreating] = useState(false);
  const canManage = useCan('mandates:manage');
  const list = useCursorList<Plan>(['plans', 'list'], (c) => plans.list(c));
  const toggle = useApiMutation({
    fn: (p: Plan, key) => plans.setActive(p.id, !p.active, key),
    invalidate: [['plans']],
    successMessage: (p) => (p.active ? 'The plan takes new subscriptions.' : 'The plan takes no new subscriptions. Existing ones continue.'),
  });
  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/subscriptions', label: 'Subscriptions' }}
        title="Plans"
        subtitle="What a subscription costs and how often it is billed."
        actions={
          canManage && (
            <Button variant="primary" onClick={() => setCreating(true)}>
              Create plan
            </Button>
          )
        }
      />
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No plans">Create a plan, then subscribe customers to it.</EmptyState>}>
        <Table
          caption="Plans"
          captionHidden
          rows={list.items}
          rowKey={(p) => p.id}
          columns={[
            { header: 'Plan', cell: (p) => p.name },
            { header: 'Amount', align: 'right', cell: (p) => <Money amount={p.amount} currency={p.currency} /> },
            { header: 'Billed', cell: (p) => humanize(p.frequency) },
            { header: 'Free trial', cell: (p) => (p.trial_days ? `${p.trial_days} days` : '—'), priority: 'low' },
            { header: 'Status', cell: (p) => <Badge tone={p.active ? 'success' : 'neutral'}>{p.active ? 'Open' : 'Closed'}</Badge> },
            { header: 'Created', cell: (p) => formatDateTime(p.created_at), priority: 'low' },
            {
              header: 'Actions',
              cell: (p) =>
                canManage && (
                  <Button size="sm" onClick={() => toggle.mutate(p)} disabled={toggle.isPending} aria-label={`${p.active ? 'Close' : 'Reopen'} ${p.name}`}>
                    {p.active ? 'Close' : 'Reopen'}
                  </Button>
                ),
            },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
      <CreatePlan open={creating} onClose={() => setCreating(false)} />
    </>
  );
}
