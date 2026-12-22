import { expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import { returnUrlProblem } from './CustomerPortalDialog';

const CUSTOMER = { id: 'cus_1', object: 'customer', name: 'Asha', metadata: {}, anonymised: false, created_at: '2026-12-01T05:00:00.000Z', livemode: false };
const URL_ONCE = 'https://pay.example/portal/cps_1?token=secret-token';
const SESSION_OBJ = {
  id: 'cps_1', object: 'customer_portal_session', customer_id: 'cus_1', url: URL_ONCE, return_url: 'https://shop.example/account',
  expires_at: '2026-12-11T05:00:00.000Z', revoked_at: null, livemode: false, created_at: '2026-12-10T05:00:00.000Z',
};
const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/customers/cus_1': { body: CUSTOMER },
  'GET /v1/customers/cus_1/payment_methods': { body: EMPTY_LIST },
  'GET /v1/subscriptions': { body: EMPTY_LIST },
  'GET /v1/mandates': { body: EMPTY_LIST },
  'GET /v1/payments': { body: EMPTY_LIST },
  'GET /v1/customer_portal/sessions': { body: EMPTY_LIST },
};
const OPEN_LINK = {
  ...SESSION_OBJ, id: 'cps_9', url: undefined, status: 'open', allow_details_update: true, last_used_at: '2026-12-10T06:00:00.000Z',
};

it('creates a portal link for 24 hours with a return URL, shows it once with copy and open, and expires it', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'POST /v1/customer_portal/sessions': { status: 201, body: SESSION_OBJ },
    'POST /v1/customer_portal/sessions/cps_1/expire': { body: { ...SESSION_OBJ, url: undefined, revoked_at: '2026-12-10T05:10:00.000Z' } },
  });
  renderApp('/customers/cus_1');
  await user.click(await screen.findByRole('button', { name: 'Open customer portal' }));
  const dialog = await screen.findByRole('dialog');
  expect(within(dialog).getByLabelText('1 hour')).toBeChecked();
  await user.click(within(dialog).getByLabelText('24 hours'));
  await user.type(within(dialog).getByLabelText(/Return URL/), 'https://shop.example/account');
  await user.click(within(dialog).getByRole('button', { name: 'Create link' }));

  expect(await within(dialog).findByTestId('portal-url')).toHaveTextContent(URL_ONCE);
  const post = calls.find((c) => c.method === 'POST' && c.url.pathname === '/v1/customer_portal/sessions')!;
  expect(post.body).toEqual({ customer: 'cus_1', expires_in: 86400, return_url: 'https://shop.example/account' });
  expect(post.headers.get('Idempotency-Key')).toBeTruthy();
  expect(within(dialog).getByText(/only once/)).toBeInTheDocument();
  expect(within(dialog).getByText(/It works until/)).toBeInTheDocument();
  const open = within(dialog).getByRole('link', { name: /Open/ });
  expect(open).toHaveAttribute('href', URL_ONCE);
  expect(open).toHaveAttribute('target', '_blank');
  expect(open).toHaveAttribute('rel', 'noopener noreferrer');

  await user.click(within(dialog).getByRole('button', { name: /Copy link/ }));
  await expect(navigator.clipboard.readText()).resolves.toBe(URL_ONCE);

  await user.click(within(dialog).getByRole('button', { name: 'Expire link' }));
  expect(await within(dialog).findByText(/The link no longer works/)).toBeInTheDocument();
  const expire = calls.find((c) => c.url.pathname === '/v1/customer_portal/sessions/cps_1/expire')!;
  expect(expire.method).toBe('POST');
  expect(expire.body).toEqual({});
  expect(within(dialog).queryByTestId('portal-url')).not.toBeInTheDocument();
});

it('defaults to one hour, and shows the link only once: opening the dialog again starts over', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'POST /v1/customer_portal/sessions': { status: 201, body: SESSION_OBJ } });
  renderApp('/customers/cus_1');
  await user.click(await screen.findByRole('button', { name: 'Open customer portal' }));
  let dialog = await screen.findByRole('dialog');
  await user.click(within(dialog).getByRole('button', { name: 'Create link' }));
  expect(await within(dialog).findByTestId('portal-url')).toHaveTextContent(URL_ONCE);
  expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ customer: 'cus_1', expires_in: 3600 });
  await user.click(within(dialog).getByRole('button', { name: 'Done' }));
  await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());

  await user.click(screen.getByRole('button', { name: 'Open customer portal' }));
  dialog = await screen.findByRole('dialog');
  expect(within(dialog).getByRole('button', { name: 'Create link' })).toBeInTheDocument();
  expect(within(dialog).queryByText(URL_ONCE)).not.toBeInTheDocument();
});

it('refuses a return URL that is not https before calling the API', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch(base);
  renderApp('/customers/cus_1');
  await user.click(await screen.findByRole('button', { name: 'Open customer portal' }));
  const dialog = await screen.findByRole('dialog');
  await user.type(within(dialog).getByLabelText(/Return URL/), 'http://shop.example/account');
  await user.click(within(dialog).getByRole('button', { name: 'Create link' }));
  expect(await within(dialog).findByText('Use an https address.')).toBeInTheDocument();
  expect(calls.some((c) => c.method === 'POST')).toBe(false);

  expect(returnUrlProblem('', 'live')).toBeNull();
  expect(returnUrlProblem('shop.example', 'live')).toMatch(/full address/);
  expect(returnUrlProblem('http://localhost:3000/account', 'test')).toBeNull();
  expect(returnUrlProblem('http://localhost:3000/account', 'live')).not.toBeNull();
});

it('offers no portal link to users who may not edit customers, or for an anonymised customer', async () => {
  mockFetch({ ...base, 'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role: 'support' }] } } });
  const { unmount } = renderApp('/customers/cus_1');
  expect(await screen.findByRole('heading', { name: 'Asha' })).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Open customer portal' })).not.toBeInTheDocument();
  unmount();

  mockFetch({ ...base, 'GET /v1/customers/cus_1': { body: { ...CUSTOMER, anonymised: true } } });
  renderApp('/customers/cus_1');
  expect(await screen.findByRole('heading', { name: 'Anonymised customer' })).toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Open customer portal' })).not.toBeInTheDocument();
});

it('lets the customer update their details only when ticked', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({ ...base, 'POST /v1/customer_portal/sessions': { status: 201, body: { ...SESSION_OBJ, allow_details_update: true } } });
  renderApp('/customers/cus_1');
  await user.click(await screen.findByRole('button', { name: 'Open customer portal' }));
  const dialog = await screen.findByRole('dialog');
  const box = within(dialog).getByLabelText(/update their contact details, tax number and billing address/);
  expect(box).not.toBeChecked();
  await user.click(box);
  await user.click(within(dialog).getByRole('button', { name: 'Create link' }));
  expect(await within(dialog).findByTestId('portal-url')).toHaveTextContent(URL_ONCE);
  expect(calls.find((c) => c.method === 'POST')!.body).toEqual({ customer: 'cus_1', expires_in: 3600, allow_details_update: true });
  // The open links are fetched again so the new one shows up.
  await waitFor(() => expect(calls.filter((c) => c.url.pathname === '/v1/customer_portal/sessions' && c.method === 'GET').length).toBe(2));
});

it('lists the open portal links, newest first, and expires one after confirming', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch({
    ...base,
    'GET /v1/customer_portal/sessions': { body: { object: 'list', data: [OPEN_LINK], has_more: false } },
    'POST /v1/customer_portal/sessions/cps_9/expire': { body: { ...OPEN_LINK, status: 'revoked', revoked_at: '2026-12-10T07:00:00.000Z' } },
  });
  renderApp('/customers/cus_1');
  const section = (await screen.findByRole('heading', { name: 'Open portal links' })).closest('section')!;
  expect(await within(section).findByText('cps_9')).toBeInTheDocument();
  expect(within(section).getByText('Update their details')).toBeInTheDocument();
  const get = calls.find((c) => c.method === 'GET' && c.url.pathname === '/v1/customer_portal/sessions')!;
  expect(Object.fromEntries(get.url.searchParams)).toEqual({ customer: 'cus_1', status: 'open', limit: '20' });

  await user.click(within(section).getByRole('button', { name: 'Expire link cps_9' }));
  const dialog = await screen.findByRole('dialog', { name: 'Expire portal link' });
  expect(within(dialog).getByText(/stops working at once/)).toBeInTheDocument();
  await user.click(within(dialog).getByRole('button', { name: 'Expire link' }));
  await waitFor(() => expect(calls.some((c) => c.method === 'POST' && c.url.pathname === '/v1/customer_portal/sessions/cps_9/expire')).toBe(true));
  await waitFor(() => expect(calls.filter((c) => c.method === 'GET' && c.url.pathname === '/v1/customer_portal/sessions').length).toBe(2));
});

it('shows open portal links to read-only users without the expire button', async () => {
  mockFetch({
    ...base,
    'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role: 'support' }] } },
    'GET /v1/customer_portal/sessions': { body: { object: 'list', data: [OPEN_LINK], has_more: false } },
  });
  renderApp('/customers/cus_1');
  const section = (await screen.findByRole('heading', { name: 'Open portal links' })).closest('section')!;
  expect(await within(section).findByText('cps_9')).toBeInTheDocument();
  expect(within(section).queryByRole('button', { name: /Expire/ })).not.toBeInTheDocument();
});
