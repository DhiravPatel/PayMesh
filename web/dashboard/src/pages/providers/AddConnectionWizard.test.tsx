import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';
import { SESSION, mockFetch, renderApp } from '../../test/utils';

const adapter = (over: Record<string, unknown> = {}) => ({
  object: 'adapter', code: 'razorpay', display_name: 'Razorpay', version: '1.0.0', maturity: 'sandbox_verified', docs_url: '',
  credentials: [], settings_schema: { type: 'object', properties: {} }, methods: [], currencies: ['INR'], live_allowed: true, ...over,
});

describe('Add connection: provider step', () => {
  it('marks plugins and says when one is down', async () => {
    mockFetch({
      'GET /v1/auth/session': { body: SESSION },
      'GET /v1/admin/adapters': {
        body: {
          object: 'list',
          data: [
            adapter(),
            adapter({ code: 'demopay', display_name: 'DemoPay', plugin: { kind: 'launched', state: 'up', since: '2026-12-09T10:00:00Z', restarts: 0 } }),
            adapter({ code: 'zetapay', display_name: 'ZetaPay', plugin: { kind: 'socket', state: 'down', since: '2026-12-09T10:00:00Z', restarts: 3 } }),
          ],
        },
      },
    });
    renderApp('/providers/new');
    const builtin = (await screen.findByText('Razorpay')).closest('label')!;
    expect(within(builtin).queryByText(/Plugin/)).not.toBeInTheDocument();
    const up = screen.getByText('DemoPay').closest('label')!;
    expect(within(up).getByText('Plugin up')).toBeInTheDocument();
    expect(within(up).queryByText(/cannot take payments/)).not.toBeInTheDocument();
    const down = screen.getByText('ZetaPay').closest('label')!;
    expect(within(down).getByText('Plugin down')).toBeInTheDocument();
    expect(within(down).getByText(/cannot take payments until it is back/)).toBeInTheDocument();
  });
});
