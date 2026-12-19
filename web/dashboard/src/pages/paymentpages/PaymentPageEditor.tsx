import { useEffect, useId, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { paymentPages } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import type { PaymentPage } from '../../api/types';
import { Button } from '../../components/Button';
import { CheckboxField, CheckboxGroup, SelectField, TextAreaField, TextField } from '../../components/Field';
import { Callout, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading } from '../../components/States';
import { formatCount, humanize, sentence } from '../../lib/format';
import { useLeaveWarning } from '../../lib/leave';
import { formatMoney, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { CURRENCIES, METHODS, useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { SplitPlanEditor, useSplitPlan } from '../transfers/SplitPlanEditor';
import { useRecipients } from '../transfers/transfer';
import { ASK_OPTIONS, CONTACTS, FIELD_TYPES, MAX_FIELDS, MAX_ITEMS, createBody, draftOf, emptyField, emptyItem, emptyPage, errorPlace, readDraft, updateBody } from './pageDraft';
import type { FieldDraft, ItemDraft, PageDraft } from './pageDraft';

/** Creates a payment page, or changes one (/payment-pages/:id/edit). */
export default function PaymentPageEditor() {
  const { id } = useParams();
  const canManage = useCan('payment_links:manage');
  const tenant = useTenant();
  const q = useQuery({ queryKey: ['payment_pages', 'detail', id], queryFn: () => paymentPages.get(id!), enabled: id !== undefined });
  const title = id ? 'Edit payment page' : 'Create payment page';
  const breadcrumb = id ? { to: `/payment-pages/${id}`, label: q.data?.title ?? 'Payment page' } : { to: '/payment-pages', label: 'Payment pages' };

  if (id ? q.isPending : tenant.isPending) return <Loading />;
  if (id && !q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  return (
    <>
      <PageHeader breadcrumb={breadcrumb} title={title} />
      {canManage ? <PageForm key={id ?? 'new'} page={q.data} currency={tenant.data?.default_currency ?? 'INR'} /> : <Callout>Your role cannot change payment pages in this mode.</Callout>}
    </>
  );
}

/** A list with one entry moved up (-1) or down (1). */
function moved<T>(list: T[], at: number, by: -1 | 1): T[] {
  const out = [...list];
  const [x] = out.splice(at, 1);
  out.splice(at + by, 0, x!);
  return out;
}

function PageForm({ page: current, currency }: { page?: PaymentPage; currency: string }) {
  const navigate = useNavigate();
  const form = useRef<HTMLFormElement>(null);
  // The form starts from the page as it was when it was opened.
  const [saved] = useState(current);
  const [initial] = useState(() => (saved ? draftOf(saved) : emptyPage(currency)));
  const [d, setD] = useState<PageDraft>(initial);
  const [tried, setTried] = useState(0); // how often it was submitted: problems are shown from the first time
  const dirty = JSON.stringify(d) !== JSON.stringify(initial);
  useLeaveWarning(dirty);

  const save = useApiMutation({
    fn: (draft: PageDraft, key) => (saved ? paymentPages.update(saved.id, updateBody(draft, saved), key) : paymentPages.create(createBody(draft), key)),
    invalidate: [['payment_pages']],
    silentError: true,
    successMessage: saved ? 'Payment page saved.' : 'Payment page created.',
    onSuccess: (p) => navigate(`/payment-pages/${p.id}`),
  });

  const recipients = useRecipients(d.items.some((it) => it.split));
  const local = readDraft(d, saved, (r) => recipients.get(r)?.connection_id).errors;
  const refused = isApiError(save.error) ? errorPlace(save.error.param, d) : null;
  const errors = tried === 0 ? {} : { ...(refused ? { [refused]: sentence(save.error!.message) } : {}), ...local };
  const err = (name: string) => errors[name] ?? null;

  // A change answers the server's refusal.
  const update = (change: Partial<PageDraft>) => {
    setD((x) => ({ ...x, ...change }));
    if (save.isError) save.reset();
  };
  const text = (key: 'title' | 'description' | 'currency' | 'buttonText' | 'successMessage' | 'themeColor' | 'returnUrl' | 'expires') => (e: { target: { value: string } }) =>
    update({ [key]: e.target.value });
  const setItem = (i: number, change: Partial<ItemDraft>) => update({ items: d.items.map((it, j) => (j === i ? { ...it, ...change } : it)) });
  const setField = (i: number, change: Partial<FieldDraft>) => update({ fields: d.fields.map((f, j) => (j === i ? { ...f, ...change } : f)) });

  // Take whoever submitted to the first field with a problem.
  const serverError = save.error;
  useEffect(() => {
    if (tried > 0) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [tried]);
  useEffect(() => {
    if (serverError) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [serverError]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTried(tried + 1);
    if (Object.keys(local).length > 0) return;
    if (saved && Object.keys(updateBody(d, saved)).length === 0) navigate(`/payment-pages/${saved.id}`);
    else save.mutate(d);
  };

  const addItem = useRef<HTMLButtonElement>(null);
  const addField = useRef<HTMLButtonElement>(null);
  const base = saved ? saved.url.slice(0, saved.url.length - saved.slug.length) : `${window.location.origin}/page/`;
  const problems = Object.keys(errors).length;

  return (
    <form ref={form} onSubmit={submit} noValidate aria-label={saved ? 'Edit payment page' : 'Create payment page'}>
      <Section title="Page" id="page-basics">
        <TextField label="Title" value={d.title} onChange={text('title')} error={err('title')} maxLength={100} required />
        <TextAreaField label="Description (optional)" hint="Plain text. Each line is a paragraph." value={d.description} onChange={text('description')} error={err('description')} maxLength={2000} rows={4} />
        <SlugField
          base={base}
          value={d.slug}
          onChange={(slug) => update({ slug })}
          error={err('slug')}
          optional={!saved}
          hint={
            saved && d.slug !== saved.slug
              ? 'The old address stops working. Links and QR codes that you shared no longer open the page.'
              : `3 to 64 letters, digits and hyphens.${saved ? '' : ' Empty: a random address.'}`
          }
        />
        {saved ? (
          <TextField label="Currency" value={saved.currency} readOnly hint="The currency of a page never changes." />
        ) : (
          <SelectField label="Currency" value={d.currency} onChange={text('currency')} error={err('currency')} options={CURRENCIES.includes(currency) ? CURRENCIES : [currency, ...CURRENCIES]} />
        )}
      </Section>

      <Section title="Items" id="page-items">
        <p className="muted small">What customers can pay for, in this order.</p>
        {err('items') && (
          <p className="form-error" role="alert">
            {err('items')}
          </p>
        )}
        {d.items.map((it, i) => (
          <Entry
            key={it.uid}
            legend={`Item ${i + 1}`}
            at={i}
            count={d.items.length}
            onMove={(by) => update({ items: moved(d.items, i, by) })}
            onRemove={
              d.items.length > 1
                ? () => {
                    update({ items: d.items.filter((_, j) => j !== i) });
                    addItem.current?.focus();
                  }
                : undefined
            }
          >
            <ItemFields item={it} only={d.items.length === 1} currency={d.currency} onChange={(change) => setItem(i, change)} error={(name) => err(`items[${i}].${name}`)} tried={tried > 0} refusal={save.error} at={i} />
          </Entry>
        ))}
        <Button ref={addItem} onClick={() => update({ items: [...d.items, emptyItem()] })} disabled={d.items.length >= MAX_ITEMS}>
          Add item
        </Button>
      </Section>

      <Section title="What you ask the customer" id="page-questions">
        <div className="grid-3">
          {CONTACTS.map((c) => (
            <SelectField
              key={c.key}
              label={c.label}
              value={d.contact[c.key]}
              onChange={(e) => update({ contact: { ...d.contact, [c.key]: e.target.value } })}
              error={err(`customer_fields.${c.key}`)}
              options={ASK_OPTIONS}
            />
          ))}
        </div>
        <h3>Your own questions</h3>
        {d.fields.length === 0 && <p className="muted small">None yet. Ask for a size, a class or a membership number, for example.</p>}
        {err('fields') && (
          <p className="form-error" role="alert">
            {err('fields')}
          </p>
        )}
        {d.fields.map((f, i) => (
          <Entry
            key={f.uid}
            legend={`Question ${i + 1}`}
            at={i}
            count={d.fields.length}
            onMove={(by) => update({ fields: moved(d.fields, i, by) })}
            onRemove={() => {
              update({ fields: d.fields.filter((_, j) => j !== i) });
              addField.current?.focus();
            }}
          >
            <div className="grid-2">
              <TextField label="Question" value={f.label} onChange={(e) => setField(i, { label: e.target.value })} error={err(`fields[${i}].label`)} maxLength={80} required />
              <SelectField label="Type" value={f.type} onChange={(e) => setField(i, { type: e.target.value })} error={err(`fields[${i}].type`)} options={FIELD_TYPES} />
            </div>
            {f.type === 'select' && (
              <TextAreaField label="Choices" hint="One on each line." value={f.options} onChange={(e) => setField(i, { options: e.target.value })} error={err(`fields[${i}].options`)} rows={4} required />
            )}
            <CheckboxField
              label="Required"
              hint={f.type === 'checkbox' ? 'The customer must tick it, for example to accept your terms.' : undefined}
              checked={f.required}
              onChange={(e) => setField(i, { required: e.target.checked })}
            />
          </Entry>
        ))}
        <Button ref={addField} onClick={() => update({ fields: [...d.fields, emptyField()] })} disabled={d.fields.length >= MAX_FIELDS}>
          Add question
        </Button>
      </Section>

      <Section title="Button and after the payment" id="page-button">
        <div className="grid-2">
          <TextField label="Button text (optional)" hint="Empty: “Continue to payment”." value={d.buttonText} onChange={text('buttonText')} error={err('button_text')} maxLength={30} />
          <ColorField value={d.themeColor} onChange={(themeColor) => update({ themeColor })} error={err('theme_color')} />
        </div>
        <TextAreaField label="Thank-you message (optional)" hint="Shown after the payment." value={d.successMessage} onChange={text('successMessage')} error={err('success_message')} maxLength={500} rows={3} />
        <TextField
          label="Return address (optional)"
          type="url"
          hint="Where customers can go after they have paid, such as your website."
          placeholder="https://"
          value={d.returnUrl}
          onChange={text('returnUrl')}
          error={err('return_url')}
        />
      </Section>

      <Section title="Payment" id="page-payment">
        <CheckboxGroup
          legend="Payment methods"
          hint="None ticked: every method that your account offers."
          options={METHODS.map((m) => ({ value: m, label: humanize(m) }))}
          value={d.methods}
          onChange={(methods) => update({ methods })}
        />
        {err('allowed_methods') && (
          <p className="field__error" role="alert">
            {err('allowed_methods')}
          </p>
        )}
        <TextField
          label="Closes (optional)"
          type="datetime-local"
          hint="After this, the page takes no payments. Empty: it stays open."
          value={d.expires}
          onChange={text('expires')}
          error={err('expires_at')}
        />
        <CheckboxField
          variant="switch"
          label="Accept discount codes"
          hint={
            <>
              The page shows a “Discount code” field. Customers can type the code of a coupon that can be used on payment pages, and it comes off the order once.{' '}
              <Link to="/subscriptions/coupons">Manage coupons</Link>
            </>
          }
          checked={d.coupons}
          onChange={(e) => update({ coupons: e.target.checked })}
          error={err('allow_coupons')}
        />
      </Section>

      {save.isError && !refused && (
        <p className="form-error" role="alert">
          {describeError(save.error)}
          {isApiError(save.error) && save.error.requestId ? ` (request ${save.error.requestId})` : ''}
        </p>
      )}
      {problems > 0 && (
        <p className="form-error" role="alert">
          Not saved. {problems === 1 ? 'One field has a problem' : `${problems} fields have a problem`}, marked above.
        </p>
      )}
      <div className="form-actions">
        <Link to={saved ? `/payment-pages/${saved.id}` : '/payment-pages'} className="btn btn--secondary">
          Cancel
        </Link>
        <Button type="submit" variant="primary" loading={save.isPending}>
          {saved ? 'Save changes' : 'Create payment page'}
        </Button>
      </div>
    </form>
  );
}

/** One item or question, with buttons to move and remove it. */
function Entry({ legend, at, count, onMove, onRemove, children }: { legend: string; at: number; count: number; onMove: (by: -1 | 1) => void; onRemove?: () => void; children: ReactNode }) {
  const name = legend.toLowerCase();
  return (
    <fieldset className="fieldset entry">
      <legend>{legend}</legend>
      {children}
      {count > 1 || onRemove ? (
        <div className="row-actions">
          {count > 1 && (
            <>
              <Button size="sm" onClick={() => onMove(-1)} disabled={at === 0} aria-label={`Move ${name} up`}>
                ↑ Up
              </Button>
              <Button size="sm" onClick={() => onMove(1)} disabled={at === count - 1} aria-label={`Move ${name} down`}>
                ↓ Down
              </Button>
            </>
          )}
          {onRemove && (
            <Button size="sm" variant="ghost" onClick={onRemove} aria-label={`Remove ${name}`}>
              Remove
            </Button>
          )}
        </div>
      ) : null}
    </fieldset>
  );
}

function ItemFields({
  item: it,
  only,
  currency,
  onChange,
  error,
  tried,
  refusal,
  at,
}: {
  item: ItemDraft;
  only: boolean;
  currency: string;
  onChange: (change: Partial<ItemDraft>) => void;
  error: (name: string) => string | null;
  tried: boolean;
  /** Why the server refused the page, if it did. */
  refusal: unknown;
  at: number;
}) {
  const split = useSplitPlan(it.plan, { currency, percentOnly: true }, it.split);
  const money = (v: string) => {
    const minor = v.trim() ? parseMajorToMinor(v, currency) : null;
    return minor ? `${formatMoney(minor, currency)}. ` : '';
  };
  const requiredHint = only ? 'A page’s only item is always required.' : 'Every order must have at least one.';
  return (
    <>
      <div className="grid-2">
        <TextField label="Name" value={it.name} onChange={(e) => onChange({ name: e.target.value })} error={error('name')} maxLength={100} required />
        <TextField label="Description (optional)" value={it.description} onChange={(e) => onChange({ description: e.target.value })} error={error('description')} maxLength={300} />
        <SelectField
          label="Price"
          value={it.choice ? 'choice' : 'fixed'}
          onChange={(e) => onChange({ choice: e.target.value === 'choice' })}
          options={[
            { value: 'fixed', label: 'Fixed price' },
            { value: 'choice', label: 'Customer chooses the amount' },
          ]}
        />
        <TextField
          label={it.choice ? 'Suggested amount' : 'Amount'}
          inputMode="decimal"
          hint={`${money(it.amount)}${it.choice ? 'The customer can change it.' : ''}` || undefined}
          value={it.amount}
          onChange={(e) => onChange({ amount: e.target.value })}
          error={error('amount')}
          required
        />
        {it.choice ? (
          <>
            <TextField label="Minimum (optional)" inputMode="decimal" hint={money(it.min) || undefined} value={it.min} onChange={(e) => onChange({ min: e.target.value })} error={error('min_amount')} />
            <TextField label="Maximum (optional)" inputMode="decimal" hint={money(it.max) || undefined} value={it.max} onChange={(e) => onChange({ max: e.target.value })} error={error('max_amount')} />
          </>
        ) : (
          <TextField
            label="Most per order (optional)"
            inputMode="numeric"
            hint="How many one customer can take, up to 100. Empty: one."
            value={it.quantity}
            onChange={(e) => onChange({ quantity: e.target.value })}
            error={error('max_quantity')}
          />
        )}
        <TextField
          label="Stock (optional)"
          inputMode="numeric"
          hint={it.sold > 0 ? `How many can be sold in all, with the ${formatCount(it.sold)} sold so far. Empty: no limit.` : 'How many can be sold in all. Empty: no limit.'}
          value={it.stock}
          onChange={(e) => onChange({ stock: e.target.value })}
          error={error('stock')}
        />
      </div>
      <CheckboxField label="Required" hint={requiredHint} checked={only || it.required} disabled={only} onChange={(e) => onChange({ required: e.target.checked })} />
      <CheckboxField
        label="Split this item its own way"
        hint="Sends parts of what is paid for this item on to recipients, in place of the page’s split plan. A discount is shared by all items of the order."
        checked={it.split}
        onChange={(e) => onChange({ split: e.target.checked })}
      />
      {it.split && (
        <SplitPlanEditor
          rows={it.plan}
          onChange={(plan) => onChange({ plan })}
          check={split}
          currency={currency}
          percentOnly
          showMissing={tried}
          error={refusal}
          errorPrefix={`items[${at}].`}
        />
      )}
    </>
  );
}

/** The end of the page's address, after the part that is the same for every page. */
function SlugField({ base, value, onChange, error, hint, optional }: { base: string; value: string; onChange: (v: string) => void; error: string | null; hint: string; optional: boolean }) {
  const id = useId();
  return (
    <div className={`field${error ? ' field--invalid' : ''}`}>
      <label htmlFor={id} className="field__label">
        Address{optional ? ' (optional)' : ''}
      </label>
      <div className="prefix-input">
        <span id={`${id}-base`} className="prefix-input__prefix">
          {base}
        </span>
        <input
          id={id}
          className="input"
          value={value}
          onChange={(e) => onChange(e.target.value.toLowerCase().replace(/\s+/g, '-'))}
          maxLength={64}
          spellCheck={false}
          autoCapitalize="none"
          autoComplete="off"
          aria-invalid={error ? true : undefined}
          aria-describedby={`${id}-base ${id}-hint${error ? ` ${id}-error` : ''}`}
        />
      </div>
      <p id={`${id}-hint`} className="field__hint">
        {hint}
      </p>
      {error && (
        <p id={`${id}-error`} className="field__error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

function ColorField({ value, onChange, error }: { value: string; onChange: (v: string) => void; error: string | null }) {
  const valid = /^#[0-9A-Fa-f]{6}$/.test(value.trim());
  return (
    <div className="color-field">
      <TextField label="Button colour (optional)" hint="Empty: the usual colour." placeholder="#0d0d0d" value={value} onChange={(e) => onChange(e.target.value)} error={error} maxLength={7} spellCheck={false} />
      <input type="color" className="color-field__pick" aria-label="Pick the button colour" value={valid ? value.trim().toLowerCase() : '#0d0d0d'} onChange={(e) => onChange(e.target.value)} />
    </div>
  );
}
