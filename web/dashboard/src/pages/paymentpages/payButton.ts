import type { CSSProperties } from 'react';

export const DEFAULT_BUTTON_TEXT = 'Pay now';

/** The button on the merchant's own website: black, and nothing but inline styles. */
export const PAY_BUTTON_STYLE = {
  display: 'inline-block',
  padding: '12px 24px',
  background: '#000',
  color: '#fff',
  borderRadius: '8px',
  fontFamily: 'sans-serif',
  fontWeight: 600,
  textDecoration: 'none',
} satisfies CSSProperties;

const ENTITIES: Record<string, string> = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };

/** Text for an HTML element or a quoted attribute. */
export const escapeHtml = (s: string) => s.replace(/[&<>"']/g, (c) => ENTITIES[c]!);

/** A link that looks like a button, for any website, without JavaScript. */
export function payButtonHtml(url: string, text: string): string {
  const style = Object.entries(PAY_BUTTON_STYLE)
    .map(([k, v]) => `${k.replace(/[A-Z]/g, (c) => `-${c.toLowerCase()}`)}:${v}`)
    .join(';');
  return `<a href="${escapeHtml(url)}" style="${style}">${escapeHtml(text.trim() || DEFAULT_BUTTON_TEXT)}</a>`;
}
