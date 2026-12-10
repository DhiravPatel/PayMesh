/**
 * Money formatting for integer minor units.
 *
 * Rule: never divide floats. Minor units are split into major/fraction parts with BigInt
 * arithmetic, the major part is formatted with Intl.NumberFormat (as a BigInt, so grouping and
 * currency symbol are locale-correct) and the fraction digits are substituted verbatim.
 */

/** ISO 4217 minor-unit exponents that differ from the default of 2. */
const EXPONENTS: Readonly<Record<string, number>> = {
  // zero-decimal currencies
  BIF: 0, CLP: 0, DJF: 0, GNF: 0, ISK: 0, JPY: 0, KMF: 0, KRW: 0, PYG: 0, RWF: 0,
  UGX: 0, UYI: 0, VND: 0, VUV: 0, XAF: 0, XOF: 0, XPF: 0,
  // three-decimal currencies
  BHD: 3, IQD: 3, JOD: 3, KWD: 3, LYD: 3, OMR: 3, TND: 3,
  // four-decimal currencies
  CLF: 4, UYW: 4,
};

export function currencyExponent(currency: string): number {
  return EXPONENTS[currency.toUpperCase()] ?? 2;
}

export type MinorAmount = number | bigint | string;

function toBigInt(amount: MinorAmount): bigint {
  if (typeof amount === 'bigint') return amount;
  if (typeof amount === 'number') {
    if (!Number.isFinite(amount) || !Number.isInteger(amount)) {
      throw new RangeError(`minor-unit amount must be an integer, got ${amount}`);
    }
    return BigInt(amount);
  }
  const s = amount.trim();
  if (!/^-?\d+$/.test(s)) throw new RangeError(`minor-unit amount must be an integer string, got "${amount}"`);
  return BigInt(s);
}

/** Splits minor units into sign, major (bigint) and zero-padded fraction digits. */
export function splitMinor(amount: MinorAmount, currency: string): { negative: boolean; major: bigint; fraction: string } {
  const exp = currencyExponent(currency);
  let v = toBigInt(amount);
  const negative = v < 0n;
  if (negative) v = -v;
  const base = 10n ** BigInt(exp);
  const major = v / base;
  const fraction = exp === 0 ? '' : (v % base).toString().padStart(exp, '0');
  return { negative, major, fraction };
}

/** Plain decimal string, e.g. (250000, "INR") → "2500.00", (5, "KWD") → "0.005". */
export function minorToDecimalString(amount: MinorAmount, currency: string): string {
  const { negative, major, fraction } = splitMinor(amount, currency);
  return `${negative ? '-' : ''}${major.toString()}${fraction ? `.${fraction}` : ''}`;
}

const formatterCache = new Map<string, Intl.NumberFormat>();

function formatter(currency: string, locale: string | undefined, display: 'symbol' | 'code'): Intl.NumberFormat {
  const exp = currencyExponent(currency);
  const key = `${locale ?? ''}|${currency}|${display}`;
  let nf = formatterCache.get(key);
  if (!nf) {
    nf = new Intl.NumberFormat(locale, {
      style: 'currency',
      currency: currency.toUpperCase(),
      currencyDisplay: display,
      minimumFractionDigits: exp,
      maximumFractionDigits: exp,
    });
    formatterCache.set(key, nf);
  }
  return nf;
}

export interface FormatMoneyOptions {
  locale?: string;
  display?: 'symbol' | 'code';
}

/**
 * Formats integer minor units as a localized currency string.
 * formatMoney(250000, 'INR', {locale:'en-IN'}) → "₹2,500.00"; formatMoney(1500, 'JPY') → "¥1,500";
 * formatMoney(1234, 'KWD') → "KWD 1.234".
 */
export function formatMoney(amount: MinorAmount | null | undefined, currency: string | null | undefined, opts: FormatMoneyOptions = {}): string {
  if (amount === null || amount === undefined || amount === '') return '—';
  if (!currency) return String(amount);
  let parts: Intl.NumberFormatPart[];
  const { negative, major, fraction } = splitMinor(amount, currency);
  try {
    // Format a value with the right sign; for -0.xx we format -1 and patch the integer digits.
    const signedMajor = negative ? (major === 0n ? -1n : -major) : major;
    parts = formatter(currency, opts.locale, opts.display ?? 'symbol').formatToParts(signedMajor);
  } catch {
    // Unknown currency code for Intl: fall back to "<CODE> <decimal>".
    return `${currency.toUpperCase()} ${minorToDecimalString(amount, currency)}`;
  }
  let integerPatched = false;
  return parts
    .map((p) => {
      if (p.type === 'fraction') return fraction;
      if (p.type === 'integer' && negative && major === 0n) {
        if (integerPatched) return '';
        integerPatched = true;
        return '0';
      }
      return p.value;
    })
    .join('');
}

/**
 * A short money label for chart axes ("₹1.2K", "-$3M"): minor units in compact notation. Not for
 * figures people read as amounts — those use formatMoney.
 */
export function formatMoneyCompact(amount: number, currency: string, locale?: string): string {
  const major = amount / 10 ** currencyExponent(currency);
  try {
    return new Intl.NumberFormat(locale, { style: 'currency', currency: currency.toUpperCase(), notation: 'compact', minimumFractionDigits: 0, maximumFractionDigits: 1 }).format(major);
  } catch {
    return `${currency.toUpperCase()} ${new Intl.NumberFormat(locale, { notation: 'compact', maximumFractionDigits: 1 }).format(major)}`;
  }
}

/**
 * Parses a user-entered major-unit decimal string into integer minor units using string
 * arithmetic. Returns null when invalid or when it has more decimals than the currency allows.
 * Commas and spaces only count between groups of digits (1,234,567 or 12,34,567): "12,50" is
 * refused, because it means 12.50 to the person who typed it.
 * parseMajorToMinor("2,500.5", "INR") → 250050
 */
export function parseMajorToMinor(input: string, currency: string): number | null {
  const exp = currencyExponent(currency);
  const m = /^(\d+|\d{1,3}(?:[,\s]\d{3})+|\d{1,2}(?:,\d{2})+,\d{3})(?:\.(\d*))?$/.exec(input.trim());
  if (!m) return null;
  const whole = m[1]!.replace(/\D/g, '');
  const frac = m[2] ?? '';
  if (frac.length > exp) return null;
  const digits = `${whole}${frac.padEnd(exp, '0')}`.replace(/^0+(?=\d)/, '');
  const v = BigInt(digits);
  if (v > BigInt(Number.MAX_SAFE_INTEGER)) return null;
  return Number(v);
}

/** What to type instead, with a decimal point where the currency has decimals. */
export function amountHelp(currency: string): string {
  return `Enter an amount in ${currency}, such as ${minorToDecimalString(1250, currency)}`;
}

/** Formats basis points as a percentage string without float division: 250 → "2.50%". */
export function formatBps(bps: number): string {
  const neg = bps < 0;
  const abs = Math.abs(Math.trunc(bps));
  const whole = Math.floor(abs / 100); // integer division on integers is exact
  const frac = String(abs % 100).padStart(2, '0');
  return `${neg ? '-' : ''}${whole}.${frac}%`;
}
