import { expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
  'GET /v1/customers': { body: EMPTY_LIST },
};

it('searches customers by e-mail for roles that may see personal data', async () => {
  const user = userEvent.setup();
  const { calls } = mockFetch(base);
  renderApp('/customers');
  await user.type(await screen.findByLabelText('Email'), 'asha@example.com');
  await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/customers' && c.url.searchParams.get('email') === 'asha@example.com')).toBe(true));
});

it('offers no e-mail search without customers:read_pii (the server refuses it)', async () => {
  const { calls } = mockFetch({
    ...base,
    'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role: 'read_only' }] } },
  });
  renderApp('/customers');
  expect(await screen.findByLabelText('Reference')).toBeInTheDocument();
  expect(screen.queryByLabelText('Email')).not.toBeInTheDocument();
  await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/customers')).toBe(true));
  expect(calls.every((c) => !c.url.searchParams.has('email'))).toBe(true);
});
