import { useId, useState } from 'react';
import type { FormEvent } from 'react';
import { coupons } from '../../api/endpoints';
import type { CouponInput, CouponUpdate } from '../../api/endpoints';
import { isApiError } from '../../api/errors';
import { useCursorList } from '../../api/pagination';
import type { Coupon, CouponUse } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { CheckboxField, SelectField, TextField } from '../../components/Field';
import { DescriptionList, Mono, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { COUPON_CODE, COUPON_USES, couponDuration, couponUses, couponUsesLabel, couponValue } from '../../lib/coupons';
import { formatDateTime, localInputToIso, sentence } from '../../lib/format';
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

type Place = keyof typeof EMPTY | 'uses';
/** The field of the form that a refusal of the server is about. */
const PLACES: Record<string, Place> = {
  name: 'name',
  code: 'code',
  currency: 'currency',
  duration: 'duration',
  percent_off: 'percent',
  amount_off: 'amount',
  duration_periods: 'periods',
  max_redemptions: 'max',
  redeem_by: 'redeemBy',
  applies_to: 'uses',
};
function refusal(e: unknown): { place: Place; message: string } | null {
  if (!isApiError(e) || !e.param) return null;
  const place = PLACES[e.param];
  return place ? { place, message: sentence(e.message) } : null;
}

/** "Where it can be used": subscriptions, payment pages or both. */
function UsesField({ value, onChange, error }: { value: CouponUse[]; onChange: (v: CouponUse[]) => void; error: string | null }) {
  const id = useId();
  return (
    <fieldset className="fieldset" aria-describedby={`${id}-hint${error ? ` ${id}-error` : ''}`}>
      <legend>Where it can be used</legend>
      <p id={`${id}-hint`} className="field__hint">
        On payment pages, customers type the code, so a code is needed. The discount comes off the order once.
      </p>
      {COUPON_USES.map((u) => (
        <CheckboxField
          key={u.value}
          label={u.label}
          checked={value.includes(u.value)}
          onChange={(e) => onChange(COUPON_USES.map((x) => x.value).filter((x) => (x === u.value ? e.target.checked : value.includes(x))))}
        />
      ))}
      {error && (
        <p id={`${id}-error`} className="field__error" role="alert">
          {error}
        </p>
      )}
    </fieldset>
  );
}

/** What the discount is taken off, by where the coupon can be used. */
function wordsFor(uses: CouponUse[]) {
  const subs = uses.includes('subscriptions');
  const pages = uses.includes('payment_pages');
  return {
    of: subs && pages ? 'the plan’s price or the order’s total' : pages ? 'the order’s total' : 'the plan’s price',
    where: subs && pages ? 'subscriptions and payment pages' : pages ? 'payment pages' : 'subscriptions',
    uses: subs && pages ? 'How many subscriptions and paid orders can use it, together.' : pages ? 'How many paid orders can use it.' : 'How many subscriptions can use it.',
  };
}

function CreateCoupon({ open, onClose }: { open: boolean; onClose: () => void }) {
  const name = useId();
  const tenant = useTenant();
  const [f, setF] = useState(EMPTY);
  const [kind, setKind] = useState<Kind>('percent');
  const [uses, setUses] = useState<CouponUse[]>(['subscriptions']);
  const forPages = uses.includes('payment_pages');
  const words = wordsFor(uses);
  const currency = f.currency || (tenant.data?.default_currency ?? 'INR');
  const bps = percentToBps(f.percent);
  const amount = parseMajorToMinor(f.amount, currency);
  const periods = f.duration === 'repeating' ? count(f.periods, 1200) : undefined;
  const max = count(f.max, 1_000_000_000);
  const redeemBy = localInputToIso(f.redeemBy);
  const local = {
    code: f.code.trim() && !COUPON_CODE.test(f.code.trim()) ? '3 to 40 letters, digits, - or _' : null,
    percent: f.percent && !(bps && bps >= 1) ? 'Enter 0.01 to 100' : null,
    amount: f.amount && !amount ? amountHelp(currency) : null,
    periods: f.periods && periods === null ? 'Enter 1 to 1200' : null,
    max: f.max && max === null ? 'Enter a whole number, or leave it empty for no limit' : null,
    redeemBy: redeemBy && new Date(redeemBy).getTime() <= Date.now() ? 'Choose a time in the future' : null,
    uses: uses.length === 0 ? 'Choose at least one' : null,
  };
  const create = useApiMutation({
    fn: (body: CouponInput, key) => coupons.create(body, key),
    invalidate: [['coupons']],
    silentError: true,
    successMessage: 'Coupon created.',
    onSuccess: () => {
      setF(EMPTY);
      setUses(['subscriptions']);
      onClose();
    },
  });
  const refused = refusal(create.error);
  const errors: Record<Place, string | null> = { name: null, currency: null, duration: null, ...local, ...(refused ? { [refused.place]: refused.message } : {}) };
  // A change answers the server's refusal.
  const answer = () => {
    if (create.isError) create.reset();
  };
  const set = (key: keyof typeof EMPTY) => (e: { target: { value: string } }) => {
    setF({ ...f, [key]: e.target.value });
    answer();
  };
  const value = kind === 'percent' ? bps : amount;
  const ready =
    Boolean(f.name.trim() && value && (f.duration !== 'repeating' || periods) && (!forPages || f.code.trim())) && Object.values(local).every((e) => !e) && !refused;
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
      applies_to: uses,
    });
  };
  const kinds: { value: Kind; label: string }[] = [
    { value: 'percent', label: 'Percentage' },
    { value: 'amount', label: 'Fixed amount' },
  ];
  return (
    <Dialog open={open} onClose={onClose} title="Create coupon" busy={create.isPending} error={refused ? null : create.error}>
      <form onSubmit={submit} className="form">
        <TextField label="Name" hint="Payments and invoices show it, e.g. Welcome offer" value={f.name} onChange={set('name')} maxLength={100} error={errors.name} required autoFocus />
        <UsesField
          value={uses}
          onChange={(v) => {
            setUses(v);
            answer();
          }}
          error={errors.uses}
        />
        <TextField
          label={forPages ? 'Code' : 'Code (optional)'}
          hint={`What customers type, e.g. WELCOME10. Saved in capitals.${forPages ? ' Needed for payment pages.' : ''}`}
          value={f.code}
          onChange={set('code')}
          maxLength={40}
          error={errors.code}
          required={forPages}
        />
        <fieldset className="fieldset">
          <legend>Discount</legend>
          {kinds.map((k) => (
            <div key={k.value} className="field field--checkbox">
              <input
                id={`${name}-${k.value}`}
                type="radio"
                name={name}
                value={k.value}
                checked={kind === k.value}
                onChange={() => {
                  setKind(k.value);
                  answer();
                }}
              />
              <label htmlFor={`${name}-${k.value}`}>{k.label}</label>
            </div>
          ))}
        </fieldset>
        {kind === 'percent' ? (
          <TextField label="Percent off" hint={`${sentence(words.of)}, e.g. 10 or 12.5`} inputMode="decimal" value={f.percent} onChange={set('percent')} error={errors.percent} required />
        ) : (
          <>
            <TextField
              label="Amount off"
              hint={`${amount ? `${formatMoney(amount, currency)}. ` : ''}Never more than ${words.of}. Only for ${words.where} in this currency.`}
              inputMode="decimal"
              value={f.amount}
              onChange={set('amount')}
              error={errors.amount}
              required
            />
            <SelectField
              label="Currency"
              value={currency}
              onChange={set('currency')}
              error={errors.currency}
              options={CURRENCIES.includes(currency) ? CURRENCIES : [currency, ...CURRENCIES]}
            />
          </>
        )}
        <SelectField
          label="Applies to"
          hint={forPages ? 'Subscriptions only. On a payment page, the discount comes off the order once.' : undefined}
          value={f.duration}
          onChange={set('duration')}
          error={errors.duration}
          options={DURATIONS}
        />
        {f.duration === 'repeating' && (
          <TextField label="Number of payments" inputMode="numeric" value={f.periods} onChange={set('periods')} error={errors.periods} required />
        )}
        <TextField label="Most uses (optional)" hint={`${words.uses} Leave empty for no limit.`} inputMode="numeric" value={f.max} onChange={set('max')} error={errors.max} />
        <TextField label="Use until (optional)" type="datetime-local" value={f.redeemBy} onChange={set('redeemBy')} error={errors.redeemBy} />
        <p className="muted">Later you can change its name and where it can be used, not the discount. Subscriptions that have it keep it.</p>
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

/** Changes the name of a coupon and where it can be used. Its discount never changes. */
function EditCoupon({ coupon, onClose }: { coupon: Coupon | null; onClose: () => void }) {
  const save = useApiMutation({
    fn: (v: { id: string; body: CouponUpdate }, key) => coupons.update(v.id, v.body, key),
    invalidate: [['coupons']],
    silentError: true,
    successMessage: 'Coupon saved.',
    onSuccess: onClose,
  });
  const refused = refusal(save.error);
  return (
    <Dialog open={coupon !== null} onClose={onClose} title="Edit coupon" busy={save.isPending} error={refused ? null : save.error}>
      {coupon && <EditCouponForm key={coupon.id} coupon={coupon} save={save} refused={refused} onClose={onClose} />}
    </Dialog>
  );
}

function EditCouponForm({
  coupon: c,
  save,
  refused,
  onClose,
}: {
  coupon: Coupon;
  save: { mutate: (v: { id: string; body: CouponUpdate }) => void; reset: () => void; isError: boolean; isPending: boolean };
  refused: ReturnType<typeof refusal>;
  onClose: () => void;
}) {
  const [before] = useState(() => couponUses(c) as CouponUse[]);
  const [name, setName] = useState(c.name);
  const [uses, setUses] = useState<CouponUse[]>(before);
  const answer = () => {
    if (save.isError) save.reset();
  };
  const body: CouponUpdate = {
    ...(name.trim() !== c.name ? { name: name.trim() } : {}),
    ...(uses.join() !== before.join() ? { applies_to: uses } : {}),
  };
  const local = {
    name: name.trim() ? null : 'Enter a name',
    uses:
      uses.length === 0
        ? 'Choose at least one'
        : uses.includes('payment_pages') && !c.code
          ? 'Payment pages need a code, and this coupon has none. Create a new coupon with a code.'
          : null,
  };
  const err = (place: 'name' | 'uses') => (refused?.place === place ? refused.message : local[place]);
  const ready = Object.keys(body).length > 0 && !local.name && !local.uses && !refused;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (ready) save.mutate({ id: c.id, body });
  };
  return (
    <form onSubmit={submit} className="form">
      <DescriptionList
        items={[
          ['Code', c.code ? <Mono>{c.code}</Mono> : 'None'],
          ['Discount', discountOf(c)],
          ['Used on', couponUsesLabel(c)],
        ]}
      />
      <TextField
        label="Name"
        hint="Payments and invoices show it."
        value={name}
        onChange={(e) => {
          setName(e.target.value);
          answer();
        }}
        maxLength={100}
        error={err('name')}
        required
      />
      <UsesField
        value={uses}
        onChange={(v) => {
          setUses(v);
          answer();
        }}
        error={err('uses')}
      />
      <p className="muted">The discount cannot change. Subscriptions that have the coupon keep it.</p>
      <div className="form-actions">
        <Button onClick={onClose}>Cancel</Button>
        <Button type="submit" variant="primary" loading={save.isPending} disabled={!ready}>
          Save changes
        </Button>
      </div>
    </form>
  );
}

/** "10% off 3 payments"; on payment pages only, "10% off each order". */
const discountOf = (c: Coupon) => (couponUses(c).includes('subscriptions') ? `${couponValue(c)} ${couponDuration(c)}` : `${couponValue(c)} each order`);

export default function CouponsList() {
  const [creating, setCreating] = useState(false);
  const [ending, setEnding] = useState<Coupon | null>(null);
  const [editing, setEditing] = useState<Coupon | null>(null);
  const [active, setActive] = useState('');
  const canManage = useCan('mandates:manage');
  const filters = { active: active === '' ? undefined : active === 'true' };
  const list = useCursorList<Coupon>(['coupons', 'list', filters], (c) => coupons.list({ ...filters, ...c }));
  const toggle = useApiMutation({
    fn: (c: Coupon, key) => coupons.setActive(c.id, !c.active, key),
    invalidate: [['coupons']],
    successMessage: (c) => (c.active ? 'The coupon can be used again.' : 'The coupon can no longer be used. Subscriptions that have it keep it.'),
  });
  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/subscriptions', label: 'Subscriptions' }}
        title="Coupons"
        subtitle="Discounts for subscriptions and payment pages."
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
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No coupons">Create a coupon for subscriptions, or a code that customers type on payment pages.</EmptyState>}>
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
            { header: 'Discount', cell: discountOf },
            { header: 'Used on', cell: couponUsesLabel },
            { header: 'Used', align: 'right', cell: (c) => (c.max_redemptions ? `${c.times_redeemed} of ${c.max_redemptions}` : c.times_redeemed) },
            { header: 'Use until', cell: (c) => (c.redeem_by ? formatDateTime(c.redeem_by) : '—'), priority: 'low' },
            { header: 'Status', cell: (c) => <Badge tone={c.active ? 'success' : 'neutral'}>{c.active ? 'Active' : 'Inactive'}</Badge> },
            { header: 'Created', cell: (c) => formatDateTime(c.created_at), priority: 'low' },
            {
              header: 'Actions',
              cell: (c) =>
                canManage && (
                  <div className="row-actions">
                    <Button size="sm" onClick={() => setEditing(c)} aria-label={`Edit ${c.name}`}>
                      Edit
                    </Button>
                    {c.active ? (
                      <Button size="sm" onClick={() => setEnding(c)} aria-label={`Deactivate ${c.name}`}>
                        Deactivate
                      </Button>
                    ) : (
                      <Button size="sm" onClick={() => toggle.mutate(c)} disabled={toggle.isPending} aria-label={`Activate ${c.name}`}>
                        Activate
                      </Button>
                    )}
                  </div>
                ),
            },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
      <CreateCoupon open={creating} onClose={() => setCreating(false)} />
      <EditCoupon coupon={editing} onClose={() => setEditing(null)} />
      <ConfirmDialog
        open={ending !== null}
        onClose={() => setEnding(null)}
        title="Deactivate coupon"
        confirmLabel="Deactivate"
        onConfirm={() => toggle.mutateAsync(ending!)}
        effect={<p>Nobody can use {ending?.name} any more, on subscriptions or payment pages. Subscriptions that have it keep their discount.</p>}
      />
    </>
  );
}
