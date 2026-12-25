import { describe, expect, it } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';

const base = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: 'Asia/Kolkata', settings: {}, status: 'active' } },
};

const ALL_KINDS = [
  'payment_link', 'payment_link_reminder', 'subscription_approval', 'subscription_started', 'subscription_payment_failed',
  'subscription_cancelled', 'subscription_continues', 'subscription_price_change', 'receipt',
];

const SMS = {
  id: 'mep_1', object: 'message_endpoint', channel: 'sms', target: 'sms.merchant.example', kinds: ['payment_link', 'receipt'], status: 'active',
  last_sent_at: null, last_error: null, last_error_at: null, livemode: false, created_at: '2026-12-10T00:00:00.000Z',
};

const MESSAGE = {
  id: 'msg_1', object: 'customer_message', endpoint_id: 'mep_1', channel: 'sms', kind: 'payment_link', object_type: 'payment_link', object_id: 'plink_1',
  to: '+91******0000', status: 'failed', attempts: 12, last_error: 'HTTP 502', livemode: false, created_at: '2026-12-10T08:00:00.000Z', sent_at: null,
};

describe('Customer messages', () => {
  it('adds a WhatsApp endpoint with the chosen kinds and shows its secret once', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/message_endpoints': { body: { ...EMPTY_LIST, data: [SMS] } },
      'GET /v1/admin/customer_messages': { body: EMPTY_LIST },
      'POST /v1/admin/message_endpoints': {
        status: 201,
        body: { ...SMS, id: 'mep_2', channel: 'whatsapp', target: 'wa.merchant.example', kinds: ['payment_link', 'receipt'], secret: 'whsec_messages' },
      },
    });
    renderApp('/customer-messages');
    expect(await screen.findByText(/sends it with your own provider and templates/)).toBeInTheDocument();
    expect(await screen.findByText('sms.merchant.example')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Add endpoint' }));
    // SMS has an endpoint already: only WhatsApp is offered.
    const channel = screen.getByLabelText(/^Channel/);
    expect(within(channel).getAllByRole('option').map((o) => o.textContent)).toEqual(['WhatsApp']);
    await user.type(screen.getByLabelText(/^Endpoint URL/), 'https://wa.merchant.example/send');

    // Every kind starts ticked; untick all but two.
    const save = screen.getByRole('button', { name: 'Save endpoint' });
    for (const label of ['Payment link reminders', 'Subscription approval', 'Subscription started', 'Subscription payment failed', 'Subscription cancelled', 'Subscription continues', 'Subscription price change']) {
      await user.click(screen.getByLabelText(label));
    }
    expect(screen.getByLabelText('Payment links')).toBeChecked();
    expect(screen.getByLabelText('Subscription started')).not.toBeChecked();
    await user.click(screen.getByLabelText('Payment links'));
    await user.click(screen.getByLabelText('Receipts'));
    expect(save).toBeDisabled();
    await user.click(screen.getByLabelText('Receipts'));
    await user.click(screen.getByLabelText('Payment links'));
    expect(save).toBeEnabled();
    await user.click(save);

    expect(await screen.findByTestId('secret-value')).toHaveTextContent('whsec_messages');
    expect(calls.find((c) => c.method === 'POST' && c.url.pathname === '/v1/admin/message_endpoints')!.body).toEqual({
      url: 'https://wa.merchant.example/send', channel: 'whatsapp', kinds: ['payment_link', 'receipt'],
    });
    const done = screen.getByRole('button', { name: 'Done' });
    expect(done).toBeDisabled();
    fireEvent.click(screen.getByLabelText('I have stored this secret somewhere safe'));
    await user.click(done);
    await waitFor(() => expect(screen.queryByTestId('secret-value')).not.toBeInTheDocument());
  });

  it('sends every kind by default and refuses a URL that is not https', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/message_endpoints': { body: EMPTY_LIST },
      'GET /v1/admin/customer_messages': { body: EMPTY_LIST },
      'POST /v1/admin/message_endpoints': { status: 201, body: { ...SMS, kinds: ALL_KINDS, secret: 'whsec_sms' } },
    });
    renderApp('/customer-messages');
    await user.click(await screen.findByRole('button', { name: 'Add endpoint' }));
    await user.type(screen.getByLabelText(/^Endpoint URL/), 'ftp://sms.merchant.example');
    expect(screen.getByRole('button', { name: 'Save endpoint' })).toBeDisabled();
    await user.clear(screen.getByLabelText(/^Endpoint URL/));
    await user.type(screen.getByLabelText(/^Endpoint URL/), 'https://sms.merchant.example/send');
    await user.click(screen.getByRole('button', { name: 'Save endpoint' }));
    expect(await screen.findByTestId('secret-value')).toHaveTextContent('whsec_sms');
    expect(calls.find((c) => c.method === 'POST' && c.url.pathname === '/v1/admin/message_endpoints')!.body).toEqual({
      url: 'https://sms.merchant.example/send', channel: 'sms', kinds: ALL_KINDS,
    });
  });

  it('sends a test to a phone number, pauses and deletes an endpoint', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/message_endpoints': { body: { ...EMPTY_LIST, data: [SMS] } },
      'GET /v1/admin/customer_messages': { body: EMPTY_LIST },
      'POST /v1/admin/message_endpoints/mep_1/test': { body: { object: 'message_endpoint_test', message_id: 'msg_9', delivered: false, error: 'HTTP 404' } },
      'PATCH /v1/admin/message_endpoints/mep_1': { body: { ...SMS, status: 'paused' } },
      'DELETE /v1/admin/message_endpoints/mep_1': { body: { ...SMS, deleted: true } },
    });
    renderApp('/customer-messages');
    await user.click(await screen.findByRole('button', { name: 'Send a test SMS message' }));
    const send = screen.getByRole('button', { name: 'Send test' });
    await user.type(screen.getByLabelText(/^Phone number/), '98000');
    expect(screen.getByText(/international format/)).toBeInTheDocument();
    expect(send).toBeDisabled();
    await user.clear(screen.getByLabelText(/^Phone number/));
    await user.type(screen.getByLabelText(/^Phone number/), '+91 98000 00000');
    await user.click(send);
    expect(await screen.findByText('Your endpoint did not accept the test message.')).toBeInTheDocument();
    expect(calls.find((c) => c.method === 'POST' && c.url.pathname === '/v1/admin/message_endpoints/mep_1/test')!.body).toEqual({ to: '+919800000000' });

    await user.click(screen.getByRole('button', { name: 'Pause the SMS endpoint' }));
    await waitFor(() => expect(calls.find((c) => c.method === 'PATCH')?.body).toEqual({ status: 'paused' }));

    await user.click(screen.getByRole('button', { name: 'Delete the SMS endpoint' }));
    await user.click(await screen.findByRole('button', { name: 'Delete endpoint' }));
    await waitFor(() => expect(calls.some((c) => c.method === 'DELETE' && c.url.pathname === '/v1/admin/message_endpoints/mep_1')).toBe(true));
  });

  it('lists recent messages, filters them by status and loads more', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/message_endpoints': { body: EMPTY_LIST },
      'GET /v1/admin/customer_messages': (req) => {
        if (req.url.searchParams.get('starting_after') === 'msg_1') {
          return { body: { ...EMPTY_LIST, data: [{ ...MESSAGE, id: 'msg_0', kind: 'receipt', status: 'sent', last_error: null, to: '+91******1111' }] } };
        }
        if (req.url.searchParams.get('status') === 'sent') return { body: EMPTY_LIST };
        return { body: { object: 'list', data: [MESSAGE], has_more: true, next_cursor: 'msg_1' } };
      },
    });
    renderApp('/customer-messages');
    const table = await screen.findByRole('table', { name: /Customer messages/ });
    const row = within(table).getByText('Payment link').closest('tr')!;
    expect(row).toHaveTextContent('SMS');
    expect(row).toHaveTextContent('+91******0000');
    expect(row).toHaveTextContent('Failed');
    expect(row).toHaveTextContent('HTTP 502');

    await user.click(screen.getByRole('button', { name: 'Load more' }));
    expect(await within(table).findByText('+91******1111')).toBeInTheDocument();
    expect(within(table).getByText('Receipt')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText('Status'), 'sent');
    await waitFor(() => expect(calls.some((c) => c.url.pathname === '/v1/admin/customer_messages' && c.url.searchParams.get('status') === 'sent')).toBe(true));
    expect(await screen.findByText('No sent messages')).toBeInTheDocument();
  });

  it('hides the controls from a role that cannot manage webhooks', async () => {
    mockFetch({
      ...base,
      'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role: 'finance' }] } },
      'GET /v1/admin/message_endpoints': { body: { ...EMPTY_LIST, data: [SMS] } },
      'GET /v1/admin/customer_messages': { body: EMPTY_LIST },
    });
    renderApp('/customer-messages');
    expect(await screen.findByText('sms.merchant.example')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Add endpoint' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Send a test SMS message' })).not.toBeInTheDocument();
  });

  it('lets a developer test an endpoint but not add, change or delete one (it receives phone numbers and manage links)', async () => {
    mockFetch({
      ...base,
      'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role: 'developer' }] } },
      'GET /v1/admin/message_endpoints': { body: { ...EMPTY_LIST, data: [SMS] } },
      'GET /v1/admin/customer_messages': { body: EMPTY_LIST },
    });
    renderApp('/customer-messages');
    expect(await screen.findByRole('button', { name: 'Send a test SMS message' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Add endpoint' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Edit the SMS endpoint' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Pause the SMS endpoint' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Delete the SMS endpoint' })).not.toBeInTheDocument();
  });
});
