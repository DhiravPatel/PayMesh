import type { Address, InvoicingSettings } from '../api/types';

/**
 * Tax invoice helpers: Indian GST states and numbers (a copy of internal/tax), percent ↔ basis
 * points, and the checks of the invoicing setting (internal/tenant Invoicing.check).
 */

/** GST state codes (tax.states). 96 is the place of supply outside India. */
export const STATE_NAMES: Readonly<Record<string, string>> = {
  '01': 'Jammu and Kashmir', '02': 'Himachal Pradesh', '03': 'Punjab', '04': 'Chandigarh', '05': 'Uttarakhand', '06': 'Haryana',
  '07': 'Delhi', '08': 'Rajasthan', '09': 'Uttar Pradesh', '10': 'Bihar', '11': 'Sikkim', '12': 'Arunachal Pradesh', '13': 'Nagaland',
  '14': 'Manipur', '15': 'Mizoram', '16': 'Tripura', '17': 'Meghalaya', '18': 'Assam', '19': 'West Bengal', '20': 'Jharkhand',
  '21': 'Odisha', '22': 'Chhattisgarh', '23': 'Madhya Pradesh', '24': 'Gujarat', '26': 'Dadra and Nagar Haveli and Daman and Diu',
  '27': 'Maharashtra', '29': 'Karnataka', '30': 'Goa', '31': 'Lakshadweep', '32': 'Kerala', '33': 'Tamil Nadu', '34': 'Puducherry',
  '35': 'Andaman and Nicobar Islands', '36': 'Telangana', '37': 'Andhra Pradesh', '38': 'Ladakh', '97': 'Other Territory', '96': 'Other Countries',
};

export const ABROAD = '96';

/** ISO 3166-2 codes and common spellings (tax.iso). */
const ISO: Readonly<Record<string, string>> = {
  JK: '01', HP: '02', PB: '03', CH: '04', UK: '05', UT: '05', HR: '06', DL: '07', RJ: '08', UP: '09', BR: '10', SK: '11', AR: '12',
  NL: '13', MN: '14', MZ: '15', TR: '16', ML: '17', AS: '18', WB: '19', JH: '20', OD: '21', OR: '21', CG: '22', CT: '22', MP: '23',
  GJ: '24', DH: '26', DN: '26', DD: '26', MH: '27', KA: '29', GA: '30', LD: '31', KL: '32', TN: '33', PY: '34', AN: '35', TS: '36',
  TG: '36', AP: '37', LA: '38', 'NEW DELHI': '07', ORISSA: '21', PONDICHERRY: '34', UTTARANCHAL: '05',
};

/** The states of an address (tax.States): codes 01 to 95, by code. */
export const STATES = Object.entries(STATE_NAMES)
  .filter(([c]) => Number(c) < 96)
  .sort(([a], [b]) => a.localeCompare(b))
  .map(([code, name]) => ({ code, name }));

/** Places of supply: the states, other territory and other countries. */
export const PLACES = [...STATES, { code: '97', name: STATE_NAMES['97']! }, { code: ABROAD, name: 'Other countries' }];

/** The GST code of a state given as code, ISO code or name; '' when unknown (tax.State). */
export function stateCode(input: string): string {
  const s = input.replaceAll('&', ' and ').trim().split(/\s+/).join(' ').toUpperCase().replace(/^IN-/, '');
  if (STATE_NAMES[s] && s !== ABROAD) return s;
  if (ISO[s]) return ISO[s];
  return Object.keys(STATE_NAMES).find((c) => c !== ABROAD && STATE_NAMES[c]!.toUpperCase() === s) ?? '';
}

const GSTIN_CHARS = '0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ';

/** Checks the form, state and check digit of a GST number (tax.ValidGSTIN). */
export function validGstin(s: string): boolean {
  if (s.length !== 15 || !STATE_NAMES[s.slice(0, 2)] || s.startsWith(ABROAD)) return false;
  let sum = 0;
  for (let i = 0; i < 15; i++) {
    let n = GSTIN_CHARS.indexOf(s[i]!);
    if (n < 0) return false;
    if (i === 14) return n === (36 - (sum % 36)) % 36;
    n *= 1 + (i % 2);
    sum += Math.floor(n / 36) + (n % 36);
  }
  return false;
}

/** A percentage as typed ("18", "2.5", "12 %") in basis points (1800, 250), or null. At most 2 decimals, 0 to 100. */
export function percentToBps(input: string): number | null {
  const m = /^(\d{1,3})(?:\.(\d{0,2}))?$/.exec(input.trim().replace(/\s*%$/, ''));
  if (!m) return null;
  const bps = Number(m[1]) * 100 + Number((m[2] ?? '').padEnd(2, '0'));
  return bps <= 10000 ? bps : null;
}

/** Basis points as a percentage without the sign: 1800 → "18", 250 → "2.5", 1 → "0.01". */
export function bpsToPercent(bps: number): string {
  const frac = String(bps % 100).padStart(2, '0').replace(/0$/, '');
  return frac === '' || frac === '0' ? String(Math.floor(bps / 100)) : `${Math.floor(bps / 100)}.${frac}`;
}

/** What is wrong with an address (tax.Address.Problem), or null. */
export function addressProblem(a?: Address | null): string | null {
  if (!a) return null;
  if ([a.line1, a.line2, a.city, a.state].some((s) => (s ?? '').length > 200)) return 'Address lines can have at most 200 characters.';
  if ((a.postal_code ?? '').length > 16) return 'The postal code can have at most 16 characters.';
  if (a.country && !/^[A-Z]{2}$/.test(a.country)) return 'Use a two-letter country code, such as IN.';
  return null;
}

/** Without empty parts; undefined when nothing is left. */
export function cleanAddress(a: Address): Address | undefined {
  const out = Object.fromEntries(Object.entries(a).map(([k, v]) => [k, (v ?? '').trim()]).filter(([, v]) => v)) as Address;
  if (out.country) out.country = out.country.toUpperCase();
  return Object.keys(out).length ? out : undefined;
}

export function formatAddress(a?: Address | null): string {
  if (!a) return '—';
  return [a.line1, a.line2, a.city, [a.state, a.postal_code].filter(Boolean).join(' '), a.country].filter(Boolean).join(', ') || '—';
}

export type InvoicingField = 'legal_name' | 'address' | 'line1' | 'country' | 'state' | 'tax_id' | 'tax_rate' | 'code' | 'prefix' | 'text';

const PREFIX = /^[A-Z0-9]{1,3}$/;

/** The first problem of an invoicing setting, in the order the server checks (tenant Invoicing.check), or null. */
export function checkInvoicing(v: InvoicingSettings): { field: InvoicingField; message: string } | null {
  const india = v.address.country === 'IN';
  const [invoice, credit] = [v.prefix || 'INV', v.credit_prefix || 'CN'];
  const foreign = v.foreign_tax_rate ?? null;
  const problem = addressProblem(v.address);
  if (problem) return { field: 'address', message: problem };
  if (!v.legal_name.trim() || v.legal_name.length > 200) return { field: 'legal_name', message: 'Enter the legal name, up to 200 characters.' };
  if (!v.address.line1) return { field: 'line1', message: 'Enter the first address line.' };
  if (!v.address.country) return { field: 'country', message: 'Enter the country.' };
  const rate = v.tax_rate ?? 0;
  if (rate < 0 || rate > 10000 || (foreign !== null && (foreign < 0 || foreign > 10000))) return { field: 'tax_rate', message: 'Tax rates are 0% to 100%.' };
  if (india && v.tax_id && !validGstin(v.tax_id)) return { field: 'tax_id', message: 'This is not a valid GSTIN. It has 15 characters, such as 27AAPFU0939F1ZV.' };
  if (india && !v.tax_id && !stateCode(v.address.state ?? '')) return { field: 'state', message: 'Choose your state.' };
  if (!v.tax_id && (rate > 0 || (foreign ?? 0) > 0)) return { field: 'tax_rate', message: 'Without a tax number you cannot charge tax. Set the rate to 0.' };
  if (india && v.tax_id && !v.code) return { field: 'code', message: 'Enter the HSN or SAC code of what you sell.' };
  if (india && v.code && !/^[0-9]{4,8}$/.test(v.code)) return { field: 'code', message: 'An HSN or SAC code has 4 to 8 digits.' };
  if (!PREFIX.test(invoice) || !PREFIX.test(credit) || invoice === credit)
    return { field: 'prefix', message: 'Prefixes are 1 to 3 capital letters or digits, and the two must differ.' };
  if ((v.tax_id ?? '').length > 30 || (v.tax_name ?? '').length > 20 || (v.code ?? '').length > 20 || (v.note ?? '').length > 500)
    return { field: 'text', message: 'The tax number, tax name, code or note is too long.' };
  return null;
}

/** Why an invoice is still a draft (invoices.Reason*), in plain words. */
export const DRAFT_REASONS: Readonly<Record<string, string>> = {
  buyer_state_unknown: 'The customer’s state is not known, so PayMesh cannot tell which GST applies (CGST and SGST, or IGST).',
  buyer_details_required: 'An invoice of ₹50,000 or more to a buyer without a GSTIN must name the buyer and their address.',
  buyer_tax_id_invalid: 'The buyer’s GSTIN is not valid.',
};

export function draftReason(reason?: string | null): string {
  return (reason && DRAFT_REASONS[reason]) || 'Some details are missing.';
}

/** The sum of minor-unit amounts, or null when one of them is not a number. */
export function sumAmounts(amounts: ReadonlyArray<number | null>): number | null {
  return amounts.some((a) => a === null) ? null : (amounts as number[]).reduce((s, a) => s + a, 0);
}

/** A calendar day (YYYY-MM-DD, such as issue_date) as "Dec 09, 2026", the same everywhere. */
export function formatDay(day?: string | null): string {
  const d = day ? new Date(`${day}T00:00:00Z`) : null;
  if (!d || Number.isNaN(d.getTime())) return day || '—';
  return d.toLocaleDateString(undefined, { timeZone: 'UTC', year: 'numeric', month: 'short', day: '2-digit' });
}
