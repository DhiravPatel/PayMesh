/**
 * One-time links (invitations, password reset) carry their token in the URL fragment
 * ("#token=..."), which browsers never send to a server or in a Referer header. This reads it
 * and removes it from the address bar and history, so it cannot leak from there either.
 */
export function takeFragmentToken(): string {
  const hash = window.location.hash.replace(/^#/, '');
  const token = new URLSearchParams(hash).get('token') ?? '';
  if (hash) window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search);
  return token;
}
