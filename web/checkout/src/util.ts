/** Small helpers shared by the checkout modules. */

/** `cs_<id>_secret_<x>` → `cs_<id>`. Returns null when the secret is malformed. */
export function sessionIdFromSecret(secret: string): string | null {
  if (typeof secret !== "string" || !secret.startsWith("cs_")) return null;
  const i = secret.indexOf("_secret_");
  if (i <= 3 || i + "_secret_".length >= secret.length) return null;
  return secret.slice(0, i);
}

/** UUID v4 for Idempotency-Key, from crypto.randomUUID or crypto.getRandomValues. */
export function uuidv4(): string {
  const c = globalThis.crypto;
  if (c && typeof c.randomUUID === "function") return c.randomUUID();
  const b = new Uint8Array(16);
  c.getRandomValues(b);
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const hex = Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

export interface Platform {
  android: boolean;
  ios: boolean;
  mobile: boolean;
}

export function detectPlatform(nav: Navigator = navigator): Platform {
  const ua = nav.userAgent || "";
  const android = /Android/i.test(ua);
  const ios = /iPhone|iPad|iPod/i.test(ua) || (/Macintosh/.test(ua) && (nav.maxTouchPoints || 0) > 1);
  return { android, ios, mobile: android || ios || /Mobi/i.test(ua) };
}

/**
 * Decimals of a currency's minor unit (ISO 4217, the server's table in adapters/sdk/money.go). Never from Intl: browsers
 * write RSD, ALL, IQD and others without decimals, so the amount would look 100 or 1000 times too high.
 */
export function currencyDecimals(currency: string): number {
  if (/^(BIF|CLP|DJF|GNF|ISK|JPY|KMF|KRW|PYG|RWF|UGX|UYI|VND|VUV|XAF|XOF|XPF)$/.test(currency)) return 0;
  return /^(BHD|IQD|JOD|KWD|LYD|OMR|TND)$/.test(currency) ? 3 : 2;
}

export function formatAmount(amount: number, currency: string, locale: string): string {
  const digits = currencyDecimals(currency);
  const major = amount / Math.pow(10, digits);
  try {
    return new Intl.NumberFormat(locale, { style: "currency", currency, minimumFractionDigits: digits, maximumFractionDigits: digits }).format(major);
  } catch {
    return `${major.toFixed(digits)} ${currency}`;
  }
}

export function formatDuration(ms: number): string {
  const total = Math.max(0, Math.ceil(ms / 1000));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const mm = String(m).padStart(h ? 2 : 1, "0");
  return (h ? `${h}:` : "") + `${mm}:${String(s).padStart(2, "0")}`;
}

/**
 * Validates a URL from the API before it is used as a link, location or form action.
 * `javascript:`, `data:` and other schemes are always rejected.
 */
export function safeUrl(raw: unknown, allowedSchemes: string[]): string | null {
  if (typeof raw !== "string" || raw.length > 8192) return null;
  const m = /^([a-zA-Z][a-zA-Z0-9+.-]*):/.exec(raw.trim());
  if (!m) return null;
  return allowedSchemes.includes(m[1].toLowerCase()) ? raw.trim() : null;
}

export const HTTP_SCHEMES = ["https", "http"];
/** Schemes accepted for UPI intent links (generic `upi:` plus app deep links and Android intents). */
export const UPI_SCHEMES = ["upi", "intent", "tez", "gpay", "phonepe", "paytmmp", "paytm", "bhim", "credpay", "mobikwik", "amazonpay", "whatsapp"];

/**
 * Starts a once-per-second countdown. `render` receives the remaining milliseconds; `onExpire`
 * runs once at zero. Returns a disposer.
 */
export function countdown(
  expiresAt: string | undefined,
  render: (remainingMs: number) => void,
  onExpire?: () => void,
): () => void {
  const end = expiresAt ? Date.parse(expiresAt) : NaN;
  if (!Number.isFinite(end)) return () => undefined;
  let done = false;
  const tick = () => {
    const left = end - Date.now();
    render(Math.max(0, left));
    if (left <= 0 && !done) {
      done = true;
      clearInterval(timer);
      onExpire?.();
    }
  };
  const timer = setInterval(tick, 1000);
  tick();
  return () => clearInterval(timer);
}

/** Reads the fields of a next_action, accepting nested (`na[na.type]`) and flat shapes. */
export function actionFields(na: { type: string; [k: string]: unknown }): Record<string, unknown> {
  const nested = na[na.type];
  if (nested && typeof nested === "object" && !Array.isArray(nested)) {
    return { ...na, ...(nested as Record<string, unknown>) };
  }
  return na;
}

export function str(v: unknown): string | undefined {
  return typeof v === "string" && v !== "" ? v : typeof v === "number" ? String(v) : undefined;
}
