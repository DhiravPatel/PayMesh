import type { PaymentPageInput, PaymentPageItemInput, PaymentPageUpdate } from '../../api/endpoints';
import type { AskFor, PaymentPage, PaymentPageField } from '../../api/types';
import { isoToLocalInput, localInputToIso } from '../../lib/format';
import { emptyPlanRow, planRowOf, readPlan } from '../transfers/plan';
import type { PlanOptions, PlanRowDraft } from '../transfers/plan';
import { amountHelp, formatMoney, minorToDecimalString, parseMajorToMinor } from '../../lib/money';

export const MAX_ITEMS = 20;
export const MAX_FIELDS = 10;
const MAX_OPTIONS = 30;
const MAX_QUANTITY = 100;
const MAX_STOCK = 1_000_000_000;

export const PAGE_STATUSES = ['active', 'inactive', 'expired'];

export const FIELD_TYPES = [
  { value: 'text', label: 'Short text' },
  { value: 'textarea', label: 'Long text' },
  { value: 'number', label: 'Number' },
  { value: 'date', label: 'Date' },
  { value: 'select', label: 'Choice from a list' },
  { value: 'checkbox', label: 'Checkbox' },
];

/** The contact details a page can ask for. */
export const CONTACTS = [
  { key: 'name', label: 'Name' },
  { key: 'email', label: 'E-mail' },
  { key: 'phone', label: 'Phone' },
] as const;

export const ASK_OPTIONS: { value: AskFor; label: string }[] = [
  { value: 'required', label: 'Required' },
  { value: 'optional', label: 'Optional' },
  { value: 'off', label: 'Do not ask' },
];

export interface ItemDraft {
  uid: string;
  /** The saved item, which keeps its sales. */
  id?: string;
  name: string;
  description: string;
  choice: boolean; // the customer chooses the amount
  amount: string;
  min: string;
  max: string;
  required: boolean;
  quantity: string;
  stock: string;
  sold: number;
  /** The item has a split plan of its own, in place of the page's. */
  split: boolean;
  plan: PlanRowDraft[];
}

export interface FieldDraft {
  uid: string;
  /** The saved question's key: it stays, so that answers before and after a change belong together. */
  key?: string;
  label: string;
  type: string;
  required: boolean;
  options: string; // one on each line
}

export interface PageDraft {
  title: string;
  description: string;
  slug: string;
  currency: string;
  items: ItemDraft[];
  contact: Record<'name' | 'email' | 'phone', string>;
  fields: FieldDraft[];
  buttonText: string;
  successMessage: string;
  themeColor: string;
  methods: string[];
  /** The page asks for a discount code. */
  coupons: boolean;
  returnUrl: string;
  expires: string;
}

let uids = 0;
const uid = () => `d${++uids}`;

export const emptyItem = (): ItemDraft => ({ uid: uid(), name: '', description: '', choice: false, amount: '', min: '', max: '', required: false, quantity: '', stock: '', sold: 0, split: false, plan: [emptyPlanRow()] });
export const emptyField = (): FieldDraft => ({ uid: uid(), label: '', type: 'text', required: false, options: '' });

export const emptyPage = (currency: string): PageDraft => ({
  title: '',
  description: '',
  slug: '',
  currency,
  items: [emptyItem()],
  contact: { name: 'required', email: 'required', phone: 'optional' },
  fields: [],
  buttonText: '',
  successMessage: '',
  themeColor: '',
  methods: [],
  coupons: false,
  returnUrl: '',
  expires: '',
});

/** A saved page as the form shows it. */
export function draftOf(p: PaymentPage): PageDraft {
  const decimal = (v: number | null | undefined) => (v ? minorToDecimalString(v, p.currency) : '');
  return {
    title: p.title,
    description: p.description ?? '',
    slug: p.slug,
    currency: p.currency,
    items: p.items.map((it) => ({
      uid: uid(),
      id: it.id,
      name: it.name,
      description: it.description ?? '',
      choice: it.amount_type === 'customer_choice',
      amount: decimal(it.amount),
      min: decimal(it.min_amount),
      max: decimal(it.max_amount),
      required: it.required,
      quantity: it.max_quantity > 1 ? String(it.max_quantity) : '',
      stock: it.stock === null || it.stock === undefined ? '' : String(it.stock),
      sold: it.sold,
      split: Boolean(it.transfers?.length),
      plan: it.transfers?.length ? it.transfers.map((t) => planRowOf(t, p.currency)) : [emptyPlanRow()],
    })),
    contact: { name: p.customer_fields.name ?? 'off', email: p.customer_fields.email ?? 'off', phone: p.customer_fields.phone ?? 'off' },
    fields: p.fields.map((f) => ({ uid: uid(), key: f.key, label: f.label, type: f.type ?? 'text', required: Boolean(f.required), options: (f.options ?? []).join('\n') })),
    buttonText: p.button_text ?? '',
    successMessage: p.success_message ?? '',
    themeColor: p.theme_color ?? '',
    methods: p.allowed_methods ?? [],
    coupons: Boolean(p.allow_coupons),
    returnUrl: p.return_url ?? '',
    expires: isoToLocalInput(p.expires_at),
  };
}

/** A question's key in the API: its text in lower-case letters, digits and underscores, or question_1. */
export function keyOf(label: string, taken: ReadonlySet<string>): string {
  const base =
    label
      .normalize('NFKD')
      .replace(/[\u0300-\u036f]/g, '')
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '_')
      .replace(/^[^a-z]+/, '')
      .slice(0, 36)
      .replace(/_+$/, '') || 'question';
  for (let n = base === 'question' ? 1 : 0; ; n++) {
    const key = n === 0 ? base : `${base}_${n}`;
    if (!taken.has(key)) return key;
  }
}

/** Problems by the name the API has for the field, such as "title" or "items[0].amount". */
export type PageErrors = Record<string, string>;

const optionsOf = (f: FieldDraft) => f.options.split('\n').map((o) => o.trim()).filter(Boolean);

/** The connection of a recipient, when known: the recipients of one plan are all of one connection. */
type ConnectionOf = PlanOptions['connectionOf'];
const unknownConnection: ConnectionOf = () => undefined;

function checkItem(it: ItemDraft, currency: string, connectionOf: ConnectionOf): { input: PaymentPageItemInput; errors: Record<string, string> } {
  const errors: Record<string, string> = {};
  const parse = (v: string) => (v.trim() ? parseMajorToMinor(v, currency) : null);
  const name = it.name.trim();
  if (!name) errors.name = 'Enter a name';
  const amount = parse(it.amount);
  if (!amount) errors.amount = amountHelp(currency);
  const min = it.choice ? parse(it.min) : null;
  const max = it.choice ? parse(it.max) : null;
  if (it.choice) {
    if (it.min.trim() && !min) errors.min_amount = amountHelp(currency);
    else if (min && amount && min > amount) errors.min_amount = `At most the suggested amount, ${formatMoney(amount, currency)}`;
    if (it.max.trim() && !max) errors.max_amount = amountHelp(currency);
    else if (max && min && max < min) errors.max_amount = 'At least the minimum';
    else if (max && amount && max < amount) errors.max_amount = `At least the suggested amount, ${formatMoney(amount, currency)}`;
  }
  const quantity = it.choice || !it.quantity.trim() ? 1 : /^\d{1,3}$/.test(it.quantity.trim()) ? Number(it.quantity) : 0;
  if (quantity < 1 || quantity > MAX_QUANTITY) errors.max_quantity = `Enter a whole number from 1 to ${MAX_QUANTITY}`;
  const stock = it.stock.trim() ? (/^\d{1,10}$/.test(it.stock.trim()) ? Number(it.stock) : -1) : null;
  if (stock !== null && (stock < 0 || stock > MAX_STOCK)) errors.stock = 'Enter a whole number, or leave it empty for no limit';
  const plan = it.split ? readPlan(it.plan, { currency, percentOnly: true, connectionOf }) : null;
  if (plan?.invalid) errors.transfers = 'The split of this item has a problem';
  return {
    input: {
      ...(it.id ? { id: it.id } : {}),
      name,
      ...(it.description.trim() ? { description: it.description.trim() } : {}),
      amount_type: it.choice ? 'customer_choice' : 'fixed',
      amount: amount ?? 0,
      ...(min ? { min_amount: min } : {}),
      ...(max ? { max_amount: max } : {}),
      required: it.required,
      max_quantity: quantity,
      ...(stock === null ? {} : { stock }),
      ...(plan ? { transfers: plan.body } : {}),
    },
    errors,
  };
}

/**
 * What the form says as the API takes it, with everything in it, and the problems found here.
 * `saved` is the page as it was: its closing date may have passed.
 */
export function readDraft(d: PageDraft, saved?: PaymentPage, connectionOf: ConnectionOf = unknownConnection): { page: Required<PaymentPageUpdate>; errors: PageErrors } {
  const errors: PageErrors = {};
  if (!d.title.trim()) errors.title = 'Enter a title';
  if (d.slug && !/^[a-z0-9][a-z0-9-]{1,62}[a-z0-9]$/.test(d.slug)) errors.slug = '3 to 64 lower-case letters, digits and hyphens, not starting or ending with a hyphen';
  else if (saved && !d.slug) errors.slug = 'Enter an address';

  const items = d.items.map((it, i) => {
    const r = checkItem(it, d.currency, connectionOf);
    for (const [name, message] of Object.entries(r.errors)) errors[`items[${i}].${name}`] = message;
    // With one item there is nothing to choose.
    return d.items.length === 1 ? { ...r.input, required: true } : r.input;
  });
  if (items.length === 0) errors.items = 'Add at least one item';

  const taken = new Set(d.fields.flatMap((f) => f.key ?? []));
  const fields = d.fields.map((f, i): PaymentPageField => {
    const label = f.label.trim();
    if (!label) errors[`fields[${i}].label`] = 'Enter the question';
    const key = f.key ?? keyOf(label, taken);
    taken.add(key);
    const options = optionsOf(f);
    if (f.type === 'select') {
      const at = `fields[${i}].options`;
      if (options.length === 0) errors[at] = 'Enter at least one choice';
      else if (options.length > MAX_OPTIONS) errors[at] = `At most ${MAX_OPTIONS} choices`;
      else if (new Set(options).size < options.length) errors[at] = 'Two choices are the same';
      else if (options.some((o) => o.length > 80)) errors[at] = 'A choice can have at most 80 characters';
    }
    return { key, label, type: f.type, required: f.required, ...(f.type === 'select' ? { options } : {}) };
  });

  const color = d.themeColor.trim();
  if (color && !/^#[0-9A-Fa-f]{6}$/.test(color)) errors.theme_color = 'Enter a colour as #RRGGBB, such as #0d0d0d';
  const returnUrl = d.returnUrl.trim();
  if (returnUrl && !/^https?:\/\/\S+$/.test(returnUrl)) errors.return_url = 'Enter a full address that starts with https://';
  const same = saved !== undefined && d.expires === isoToLocalInput(saved.expires_at);
  const expires = same ? (saved.expires_at ?? null) : (localInputToIso(d.expires) ?? null);
  if (!same && expires && new Date(expires).getTime() <= Date.now() + 60_000) errors.expires_at = 'Choose a time at least a minute from now';

  return {
    page: {
      title: d.title.trim(),
      description: d.description.trim(),
      slug: d.slug,
      items,
      customer_fields: { name: d.contact.name, email: d.contact.email, phone: d.contact.phone },
      fields,
      button_text: d.buttonText.trim(),
      success_message: d.successMessage.trim(),
      theme_color: color,
      allowed_methods: d.methods,
      allow_coupons: d.coupons,
      return_url: returnUrl,
      expires_at: expires,
    },
    errors,
  };
}

/** A new page: without what was left empty or off. */
export function createBody(d: PageDraft): PaymentPageInput {
  const { page } = readDraft(d);
  const set = Object.fromEntries(Object.entries(page).filter(([, v]) => v !== '' && v !== null && v !== false && !(Array.isArray(v) && v.length === 0)));
  return { ...set, title: page.title, currency: d.currency, items: page.items };
}

/** Only what was changed, so that a change made elsewhere meanwhile is kept. */
export function updateBody(d: PageDraft, saved: PaymentPage): PaymentPageUpdate {
  const now = readDraft(d, saved).page;
  const before = readDraft(draftOf(saved), saved).page;
  const changed: PaymentPageUpdate = Object.fromEntries(Object.entries(now).filter(([k, v]) => JSON.stringify(v) !== JSON.stringify(before[k as keyof typeof before])));
  // All items are sent for a change of one. An item whose split was not touched goes without it, which keeps
  // it as it is by now: an old copy must not send money back to a former recipient.
  changed.items = changed.items?.map(({ transfers, ...it }) => {
    const had = before.items.find((b) => b.id !== undefined && b.id === it.id)?.transfers;
    if (JSON.stringify(transfers) === JSON.stringify(had)) return it;
    return { ...it, transfers: transfers ?? null };
  });
  if (!changed.items) delete changed.items;
  return changed;
}

const SIMPLE = /^(title|description|slug|currency|button_text|success_message|theme_color|return_url|expires_at|allowed_methods|allow_coupons|items|fields|customer_fields\.(name|email|phone))$/;
const ITEM = /^items\[(\d+)\](?:\.(name|description|amount|min_amount|max_amount|max_quantity|stock|transfers))?/;
const FIELD = /^fields\[(\d+)\](?:\.(label|type|options))?/;

/** Where the form shows a problem the server found; null when it has no field for it. */
export function errorPlace(param: string | null | undefined, d: PageDraft): string | null {
  if (!param) return null;
  if (SIMPLE.test(param)) return param;
  const item = ITEM.exec(param);
  if (item && Number(item[1]) < d.items.length) return `items[${item[1]}].${item[2] ?? 'name'}`;
  const field = FIELD.exec(param);
  // The key is made from the question's text.
  if (field && Number(field[1]) < d.fields.length) return `fields[${field[1]}].${field[2] ?? 'label'}`;
  return param.startsWith('allowed_methods') ? 'allowed_methods' : null;
}
