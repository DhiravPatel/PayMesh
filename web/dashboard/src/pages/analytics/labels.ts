import type { AnalyticsBreakdownDimension, AnalyticsBreakdownRow, AnalyticsInterval } from '../../api/types';
import { humanize } from '../../lib/format';

/** The dimensions the breakdown table offers, in plain English. weekday_hour is the heatmap. */
export const BREAKDOWN_DIMENSIONS: { value: Exclude<AnalyticsBreakdownDimension, 'weekday_hour'>; label: string; column: string }[] = [
  { value: 'method', label: 'Payment method', column: 'Method' },
  { value: 'source', label: 'Where payments come from (checkout, links, subscriptions…)', column: 'Source' },
  { value: 'provider', label: 'Provider', column: 'Provider' },
  { value: 'connection', label: 'Provider connection', column: 'Connection' },
  { value: 'channel', label: 'Channel', column: 'Channel' },
  { value: 'card_network', label: 'Card network', column: 'Card network' },
  { value: 'card_type', label: 'Card type (credit, debit…)', column: 'Card type' },
  { value: 'card_country', label: 'Card issuing country', column: 'Issuing country' },
  { value: 'upi_app', label: 'UPI app', column: 'UPI app' },
  { value: 'bank', label: 'Bank', column: 'Bank' },
  { value: 'wallet', label: 'Wallet', column: 'Wallet' },
  { value: 'failure_category', label: 'Failure reason (category)', column: 'Reason' },
  { value: 'failure_code', label: 'Failure reason (code)', column: 'Reason' },
  { value: 'hour_of_day', label: 'Hour of the day', column: 'Hour' },
  { value: 'day_of_week', label: 'Day of the week', column: 'Day' },
];

export function isFailureDimension(d: AnalyticsBreakdownDimension): boolean {
  return d === 'failure_code' || d === 'failure_category';
}

/** Monday first, as the API numbers days (1 Monday – 7 Sunday). */
export const WEEKDAYS = ['Monday', 'Tuesday', 'Wednesday', 'Thursday', 'Friday', 'Saturday', 'Sunday'];

const SOURCES: Record<string, string> = {
  subscription: 'Subscriptions',
  mandate: 'Mandates',
  payment_link: 'Payment links',
  payment_page: 'Payment pages',
  checkout: 'Checkout',
  saved_method: 'Saved payment methods',
  api: 'API',
};

const CARD_NETWORKS: Record<string, string> = {
  visa: 'Visa',
  mastercard: 'Mastercard',
  amex: 'American Express',
  american_express: 'American Express',
  rupay: 'RuPay',
  diners: 'Diners Club',
  diners_club: 'Diners Club',
  discover: 'Discover',
  jcb: 'JCB',
  maestro: 'Maestro',
  unionpay: 'UnionPay',
};

const UPI_APPS: Record<string, string> = {
  gpay: 'Google Pay',
  google_pay: 'Google Pay',
  googlepay: 'Google Pay',
  phonepe: 'PhonePe',
  paytm: 'Paytm',
  bhim: 'BHIM',
  cred: 'CRED',
  amazonpay: 'Amazon Pay',
  amazon_pay: 'Amazon Pay',
  whatsapp: 'WhatsApp',
};

const pad = (n: number) => String(n).padStart(2, '0');

/** "09:00–10:00" for hour 9. */
export function hourLabel(h: number): string {
  return `${pad(h)}:00–${pad(h + 1)}:00`;
}

function countryName(code: string): string {
  try {
    const name = new Intl.DisplayNames(undefined, { type: 'region' }).of(code.toUpperCase());
    return name && name !== code.toUpperCase() ? `${name} (${code.toUpperCase()})` : code.toUpperCase();
  } catch {
    return code.toUpperCase();
  }
}

/** A breakdown row's key in words. */
export function keyLabel(dimension: AnalyticsBreakdownDimension, row: AnalyticsBreakdownRow, isOther = false): string {
  if (isOther) return 'Other';
  const k = row.key;
  if (dimension === 'hour_of_day') return hourLabel(Number(k));
  if (dimension === 'day_of_week') return row.label || WEEKDAYS[Number(k) - 1] || k;
  if (k === '') return 'Not reported';
  switch (dimension) {
    case 'connection':
      return row.label ? `${row.label}${row.provider ? ` (${humanize(row.provider)})` : ''}` : k;
    case 'source':
      return SOURCES[k] ?? humanize(k);
    case 'card_network':
      return CARD_NETWORKS[k.toLowerCase()] ?? humanize(k);
    case 'card_country':
      return countryName(k);
    case 'upi_app':
      return UPI_APPS[k.toLowerCase()] ?? humanize(k);
    case 'bank':
      // Bank codes (HDFC, SBIN) read as they are.
      return k === k.toUpperCase() ? k : humanize(k);
    default:
      return row.label || humanize(k);
  }
}

/** Steps of the funnels, as the API names them. */
export const FUNNEL_STEPS: Record<'checkout' | 'payments' | 'payment_links', Record<string, string>> = {
  checkout: { created: 'Sessions created', payment_started: 'Payment started', completed: 'Completed' },
  payments: { created: 'Payments created', reached_provider: 'Reached a provider', succeeded: 'Succeeded' },
  payment_links: { created: 'Links created', paid: 'Paid', completed: 'Completed' },
};

/** Formats a time in a time zone (the browser's for an unknown zone). */
function inZone(t: string, tz: string, opts: Intl.DateTimeFormatOptions): string {
  try {
    return new Date(t).toLocaleDateString(undefined, { ...opts, timeZone: tz });
  } catch {
    return new Date(t).toLocaleDateString(undefined, opts);
  }
}

/** Full and short labels of a period that starts at t. */
export function periodLabels(interval: AnalyticsInterval, tz: string) {
  if (interval === 'month') {
    return { full: (t: string) => inZone(t, tz, { month: 'long', year: 'numeric' }), short: (t: string) => inZone(t, tz, { month: 'short', year: '2-digit' }) };
  }
  const day = (t: string) => inZone(t, tz, { month: 'short', day: 'numeric' });
  if (interval === 'week') return { full: (t: string) => `Week of ${inZone(t, tz, { month: 'short', day: 'numeric', year: 'numeric' })}`, short: day };
  return { full: (t: string) => inZone(t, tz, { weekday: 'short', month: 'short', day: 'numeric', year: 'numeric' }), short: day };
}
