/**
 * Recovery codes: 16 characters of Crockford base32, shown as XXXX-XXXX-XXXX-XXXX. The server
 * ignores case, spaces and hyphens; the page normalises what was typed so people can paste a code
 * in any form, and maps the letters Crockford's alphabet leaves out to the digits they are
 * mistaken for (O → 0, I and L → 1), since a valid code never contains them.
 */

const CROCKFORD = /^[0-9A-HJKMNP-TV-Z]{16}$/;

/** Upper-case, without separators, with O/I/L mapped to 0/1. */
function compact(input: string): string {
  return input
    .toUpperCase()
    .replace(/[\s-]+/g, '')
    .replace(/O/g, '0')
    .replace(/[IL]/g, '1');
}

/** The canonical form XXXX-XXXX-XXXX-XXXX of a typed code, or null when it is not 16 valid characters. */
export function normalizeRecoveryCode(input: string): string | null {
  const c = compact(input);
  if (!CROCKFORD.test(c)) return null;
  return c.match(/.{4}/g)!.join('-');
}

/** File content for "Download .txt". */
export function recoveryCodesText(codes: string[], email?: string | null, now = new Date()): string {
  return [
    `PayMesh recovery codes${email ? ` for ${email}` : ''}`,
    `Created ${now.toISOString().slice(0, 10)}`,
    '',
    'Each code works once, in place of your authenticator app or security key.',
    'Keep them somewhere safe, such as a password manager. Generating new codes cancels these.',
    '',
    ...codes,
    '',
  ].join('\n');
}

/** Saves text as a file through a temporary object URL (no data: URL, CSP-clean). */
export function downloadText(filename: string, text: string, type = 'text/plain'): void {
  const url = URL.createObjectURL(new Blob([text], { type: `${type};charset=utf-8` }));
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 10_000);
}
