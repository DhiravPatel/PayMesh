import { expect, it, vi } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { api } from '../api/client';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../test/utils';

const ended = { status: 401, body: { error: { type: 'authentication_error', code: 'authentication_required', message: 'your session has expired; sign in again' } } };
const refund = { id: 'rfd_1', object: 'refund', payment_id: 'pay_1', amount: 100, currency: 'INR', status: 'succeeded', created_at: '2026-12-01T00:00:00.000Z' };
const base = { 'GET /v1/auth/session': { body: SESSION }, 'GET /v1/admin/connections': { body: EMPTY_LIST }, 'GET /v1/refunds': { body: EMPTY_LIST } };
const context = (c: { headers: Headers }) => [c.headers.get('PayMesh-Tenant'), c.headers.get('PayMesh-Environment')];

it('opens alert links in their mode and account, and stays there after a reload', async () => {
  const { calls } = mockFetch(base);
  const first = renderApp('/refunds?mode=live&account=ten_B');
  expect(await screen.findByText('No refunds found')).toBeInTheDocument();
  const asked = () => calls.filter((c) => c.url.pathname === '/v1/refunds').map(context);
  expect(asked()).toEqual([['ten_B', 'live']]);
  first.unmount();
  api.reset();
  renderApp('/refunds');
  await screen.findByText('No refunds found');
  expect(asked().at(-1)).toEqual(['ten_B', 'live']);
  expect(JSON.parse(window.sessionStorage.getItem('paymesh_place')!)).toEqual({ account: 'ten_B', mode: 'live' });
  expect(window.sessionStorage).toHaveLength(1);
});

it('never uses an account the user is not a member of', async () => {
  window.sessionStorage.setItem('paymesh_place', '{"account":"ten_X","mode":"other"}');
  const { calls } = mockFetch(base);
  renderApp('/refunds?account=ten_Y');
  expect(await screen.findByText(/account you are not a member of/)).toBeInTheDocument();
  await screen.findByText('No refunds found');
  expect(calls.filter((c) => c.url.pathname === '/v1/refunds').map(context)).toEqual([['ten_A', 'test']]);
});

it('starts a list again when the mode changes', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'GET /v1/refunds': { body: { ...EMPTY_LIST, data: [refund], has_more: true, next_cursor: 'rfd_1' } } });
  renderApp('/refunds');
  await user.click(await screen.findByRole('button', { name: /Next/ }));
  await waitFor(() => expect(calls.at(-1)!.url.searchParams.get('starting_after')).toBe('rfd_1'));
  await user.click(screen.getByRole('button', { name: 'Live' }));
  await waitFor(() => expect(context(calls.at(-1)!)).toEqual(['ten_A', 'live']));
  expect(calls.at(-1)!.url.searchParams.get('starting_after')).toBeNull();
});

/** Types a plan name, then submits after the session has ended. */
async function submitAfterExpiry(login: unknown) {
  const user = userEvent.setup();
  let active = true;
  const mock = mockFetch({
    ...base,
    'GET /v1/admin/tenant': { body: { id: 'ten_A', default_currency: 'INR', timezone: 'UTC', settings: {} } },
    'GET /v1/plans': { body: EMPTY_LIST },
    'POST /v1/plans': () => (active ? { status: 201, body: { id: 'plan_1', name: 'Gold' } } : ended),
    'POST /v1/auth/login': () => {
      active = true;
      return { body: login };
    },
  });
  renderApp('/subscriptions/plans');
  await user.click(await screen.findByRole('button', { name: 'Create plan' }));
  const dialog = await screen.findByRole('dialog', { name: 'Create plan' });
  await user.type(within(dialog).getByLabelText(/Name/), 'Gold');
  await user.type(within(dialog).getByLabelText(/Amount/), '499');
  active = false;
  await user.click(within(dialog).getByRole('button', { name: 'Create plan' }));
  const again = await screen.findByRole('dialog', { name: 'Sign in again' });
  expect(within(dialog).getByLabelText(/Name/)).toHaveValue('Gold');
  await user.type(within(again).getByLabelText(/^Password/), 'correct horse battery');
  await user.click(within(again).getByRole('button', { name: 'Sign in' }));
  return mock;
}

it('signs in again over the page and finishes what was clicked, once', async () => {
  const { calls } = await submitAfterExpiry({ ...SESSION, csrf_token: 'csrf-new' });
  expect(await screen.findByText('Plan created.')).toBeInTheDocument();
  const posts = calls.filter((c) => c.url.pathname === '/v1/plans' && c.method === 'POST');
  expect(posts).toHaveLength(2);
  expect(posts[1]!.headers.get('Idempotency-Key')).toBe(posts[0]!.headers.get('Idempotency-Key'));
  expect(posts[1]!.headers.get('X-CSRF-Token')).toBe('csrf-new');
  expect(calls.find((c) => c.url.pathname === '/v1/auth/login')!.body).toEqual({ email: 'ops@merchant.example', password: 'correct horse battery' });
});

it('keeps nothing when somebody else signs in', async () => {
  const { calls } = await submitAfterExpiry({ ...SESSION, user: { id: 'usr_2', email: 'other@merchant.example', mfa_enabled: false } });
  expect((await screen.findAllByText('other@merchant.example')).length).toBeGreaterThan(0);
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  expect(calls.filter((c) => c.url.pathname === '/v1/plans' && c.method === 'POST')).toHaveLength(1);
});

it('asks before a link leaves unsaved changes', async () => {
  const user = userEvent.setup();
  const ask = vi.spyOn(window, 'confirm').mockReturnValue(false);
  const { calls } = mockFetch({ ...base, 'GET /v1/admin/risk_rules': { body: { rules: [], fail_mode: 'open', version: 3 } }, 'POST /v1/admin/risk/simulate': { body: { outcome: 'allow' } } });
  renderApp('/risk');
  await user.selectOptions(await screen.findByLabelText(/Fail mode/), 'closed');
  await user.click(screen.getByRole('link', { name: 'Refunds' }));
  expect(ask).toHaveBeenCalledTimes(1);
  expect(screen.getByRole('heading', { name: 'Risk', level: 1 })).toBeInTheDocument();
  // The draft is what the simulation uses, and it survives the visit to that tab.
  await user.click(screen.getByRole('tab', { name: 'Simulate' }));
  await user.type(screen.getByLabelText('IP address'), '203.0.113.7');
  await user.click(screen.getByRole('button', { name: 'Simulate' }));
  await waitFor(() => expect(calls.at(-1)!.body).toMatchObject({ payment: { ip: '203.0.113.7' }, rules: { fail_mode: 'closed', version: 3 } }));
  await user.click(screen.getByRole('tab', { name: 'Rules' }));
  expect(screen.getByLabelText(/Fail mode/)).toHaveValue('closed');
});
