import { useId, useState } from 'react';
import type { FormEvent } from 'react';
import { coupons } from '../../api/endpoints';
import type { CouponInput } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Coupon } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Mono, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { COUPON_CODE, couponDuration, couponValue } from '../../lib/coupons';
import { formatDateTime, localInputToIso } from '../../lib/format';
import { percentToBps } from '../../lib/invoices';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { CURRENCIES, useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';

type Kind = 'percent' | 'amount';
const DURATIONS = [
  { value: 'once', label: 'The next payment' },
  { value: 'repeating', label: 'A number of payments' },
  { value: 'forever', label: 'Every payment' },
];
const EMPTY = { name: '', code: '', percent: '', amount: '', currency: '', duration: 'once', periods: '', max: '', redeemBy: '' };
const count = (v: string, max: number) => (v === '' ? undefined : /^\d+$/.test(v) && Number(v) >= 1 && Number(v) <= max ? Number(v) : null);

function CreateCoupon({ open, onClose }: { open: boolean; onClose: () => void }) {
  const name = useId();
  const tenant = useTenant();
  const [f, setF] = useState(EMPTY);
  const [kind, setKind] = useState<Kind>('percent');
  const set = (key: keyof typeof EMPTY) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value });
  const currency = f.currency || (tenant.data?.default_currency ?? 'INR');
  const bps = percentToBps(f.percent);
  const amount = parseMajorToMinor(f.amount, currency);
  const periods = f.duration === 'repeating' ? count(f.periods, 1200) : undefined;
  const max = count(f.max, 1_000_000_000);
  const redeemBy = localInputToIso(f.redeemBy);
  const errors = {
    code: f.code.trim() && !COUPON_CODE.test(f.code.trim()) ? '3 to 40 letters, digits, - or _' : null,
    percent: f.percent && !(bps && bps >= 1) ? 'Enter 0.01 to 100' : null,
    amount: f.amount && !amount ? amountHelp(currency) : null,
    periods: f.periods && periods === null ? 'Enter 1 to 1200' : null,
    max: f.max && max === null ? 'Enter a whole number, or leave it empty for no limit' : null,
    redeemBy: redeemBy && new Date(redeemBy).getTime() <= Date.now() ? 'Choose a time in the future' : null,
  };
  const create = useApiMutation({
    fn: (body: CouponInput, key) => coupons.create(body, key),
    invalidate: [['coupons']],
    silentError: true,
    successMessage: 'Coupon created.',
    onSuccess: () => {
      setF(EMPTY);
      onClose();
    },
  });
  const value = kind === 'percent' ? bps : amount;
  const ready = Boolean(f.name.trim() && value && (f.duration !== 'repeating' || periods)) && Object.values(errors).every((e) => !e);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!ready) return;
    create.mutate({
      name: f.name.trim(),
      ...(f.code.trim() ? { code: f.code.trim() } : {}),
      ...(kind === 'percent' ? { percent_off: bps! } : { amount_off: amount!, currency }),
      duration: f.duration as CouponInput['duration'],
      ...(periods ? { duration_periods: periods } : {}),
      ...(max ? { max_redemptions: max } : {}),
      ...(redeemBy ? { redeem_by: redeemBy } : {}),
    });
  };
  const kinds: { value: Kind; label: string }[] = [
    { value: 'percent', label: 'Percentage' },
    { value: 'amount', label: 'Fixed amount' },
  ];
  return (
    <Dialog open={open} onClose={onClose} title="Create coupon" busy={create.isPending} error={create.error}>
      <form onSubmit={submit} className="form">
        <TextField label="Name" hint="Payments and invoices show it, e.g. Welcome offer" value={f.name} onChange={set('name')} maxLength={100} required autoFocus />
        <TextField label="Code (optional)" hint="What customers type, e.g. WELCOME10. Saved in capitals." value={f.code} onChange={set('code')} maxLength={40} error={errors.code} />
        <fieldset className="fieldset">
          <legend>Discount</legend>
          {kinds.map((k) => (
            <div key={k.value} className="field field--checkbox">
              <input id={`${name}-${k.value}`} type="radio" name={name} value={k.value} checked={kind === k.value} onChange={() => setKind(k.value)} />
              <label htmlFor={`${name}-${k.value}`}>{k.label}</label>
            </div>
          ))}
        </fieldset>
        {kind === 'percent' ? (
          <TextField label="Percent off" hint="Of the plan's price, e.g. 10 or 12.5" inputMode="decimal" value={f.percent} onChange={set('percent')} error={errors.percent} required />
        ) : (
          <>
            <TextField
              label="Amount off"
              hint={`${amount ? `${formatMoney(amount, currency)}. ` : ''}Never more than the price. Only for subscriptions in this currency.`}
              inputMode="decimal"
              value={f.amount}
              onChange={set('amount')}
              error={errors.amount}
              required
            />
            <SelectField label="Currency" value={currency} onChange={set('currency')} options={CURRENCIES.includes(currency) ? CURRENCIES : [currency, ...CURRENCIES]} />
          </>
        )}
        <SelectField label="Applies to" value={f.duration} onChange={set('duration')} options={DURATIONS} />
        {f.duration === 'repeating' && (
          <TextField label="Number of payments" inputMode="numeric" value={f.periods} onChange={set('periods')} error={errors.periods} required />
        )}
        <TextField label="Most subscriptions (optional)" hint="How many subscriptions can use it. Leave empty for no limit." inputMode="numeric" value={f.max} onChange={set('max')} error={errors.max} />
        <TextField label="Use until (optional)" type="datetime-local" value={f.redeemBy} onChange={set('redeemBy')} error={errors.redeemBy} />
        <p className="muted">The discount cannot change later. Subscriptions that have it keep it.</p>
        <div className="form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={create.isPending} disabled={!ready}>
            Create coupon
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

export default function CouponsList() {
  const [creating, setCreating] = useState(false);
  const [ending, setEnding] = useState<Coupon | null>(null);
  const [active, setActive] = useState('');
  const canManage = useCan('mandates:manage');
  const filters = { active: active === '' ? undefined : active === 'true' };
  const list = useCursorList<Coupon>(['coupons', 'list', filters], (c) => coupons.list({ ...filters, ...c }));
  const toggle = useApiMutation({
    fn: (c: Coupon, key) => coupons.setActive(c.id, !c.active, key),
    invalidate: [['coupons']],
    successMessage: (c) => (c.active ? 'Subscriptions can use the coupon again.' : 'The coupon is no longer given. Subscriptions that have it keep it.'),
  });
  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/subscriptions', label: 'Subscriptions' }}
        title="Coupons"
        subtitle="Discounts on the price of subscriptions."
        actions={
          canManage && (
            <Button variant="primary" onClick={() => setCreating(true)}>
              Create coupon
            </Button>
          )
        }
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Coupon filters">
        <SelectField
          label="Status"
          value={active}
          onChange={(e) => setActive(e.target.value)}
          placeholder="Any status"
          options={[
            { value: 'true', label: 'Active' },
            { value: 'false', label: 'Inactive' },
          ]}
        />
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No coupons">Create a coupon, then give it to a subscription.</EmptyState>}>
        <Table
          caption="Coupons"
          captionHidden
          rows={list.items}
          rowKey={(c) => c.id}
          columns={[
            {
              header: 'Coupon',
              cell: (c) => (
                <>
                  {c.name}
                  <div className="muted">
                    <Mono>{c.code ?? c.id}</Mono>
                  </div>
                </>
              ),
            },
            { header: 'Discount', cell: (c) => `${couponValue(c)} ${couponDuration(c)}` },
            { header: 'Used', align: 'right', cell: (c) => (c.max_redemptions ? `${c.times_redeemed} of ${c.max_redemptions}` : c.times_redeemed) },
            { header: 'Use until', cell: (c) => (c.redeem_by ? formatDateTime(c.redeem_by) : '—'), priority: 'low' },
            { header: 'Status', cell: (c) => <Badge tone={c.active ? 'success' : 'neutral'}>{c.active ? 'Active' : 'Inactive'}</Badge> },
            { header: 'Created', cell: (c) => formatDateTime(c.created_at), priority: 'low' },
            {
              header: 'Actions',
              cell: (c) =>
                canManage &&
                (c.active ? (
                  <Button size="sm" onClick={() => setEnding(c)} aria-label={`Deactivate ${c.name}`}>
                    Deactivate
                  </Button>
                ) : (
                  <Button size="sm" onClick={() => toggle.mutate(c)} disabled={toggle.isPending} aria-label={`Activate ${c.name}`}>
                    Activate
                  </Button>
                )),
            },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
      <CreateCoupon open={creating} onClose={() => setCreating(false)} />
      <ConfirmDialog
        open={ending !== null}
        onClose={() => setEnding(null)}
        title="Deactivate coupon"
        confirmLabel="Deactivate"
        onConfirm={() => toggle.mutateAsync(ending!)}
        effect={<p>No more subscriptions can use {ending?.name}. Subscriptions that have it keep their discount.</p>}
      />
    </>
  );
}
