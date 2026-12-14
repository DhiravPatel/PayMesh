import { describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { EMPTY_LIST, SESSION, mockFetch, renderApp } from '../../test/utils';
import type { Handler, MockRequest } from '../../test/utils';
import type { ReportRun, ReportSchedule } from '../../api/types';
import {
  createBody,
  draftOf,
  emptyDraft,
  exportProblem,
  formatInZone,
  hourLabel,
  lastPeriodWords,
  ordinal,
  periodWords,
  readDraft,
  scheduleWords,
  updateBody,
  whyNot,
} from './schedule';

const TZ = 'Asia/Kolkata';
const at = '2026-12-08T05:00:00.000Z';
const SUMMARY: ReportSchedule = {
  id: 'rps_1', object: 'report_schedule', name: 'Weekly sales', kind: 'summary', frequency: 'weekly', weekday: 1, hour: 9, recipients: ['usr_1', 'usr_3'],
  status: 'active', next_run_at: '2026-12-21T03:30:00.000Z', livemode: false, created_at: at, updated_at: at,
};
const EXPORT: ReportSchedule = {
  ...SUMMARY, id: 'rps_2', name: 'Monthly payments', kind: 'export', frequency: 'monthly', weekday: undefined, month_day: 1, hour: 6, objects: ['refunds', 'payments'], format: 'csv',
};
// Monday 7 to Sunday 13 December 2026 in India.
const RUN: ReportRun = {
  id: 'rpr_1', object: 'report_run', schedule_id: 'rps_2', period_from: '2026-12-06T18:30:00.000Z', period_to: '2026-12-13T18:30:00.000Z', manual: false, status: 'sent',
  export_id: 'exp_1', recipients: 2, created_at: '2026-12-14T00:30:00.000Z', sent_at: '2026-12-14T00:31:00.000Z',
};
// Who may receive each kind: every active member reads a summary; an export needs exports:write.
const OPS = { id: 'usr_1', object: 'report_recipient', email: 'ops@merchant.example', name: 'Ops Lead', role: 'owner' };
const DEV = { id: 'usr_2', object: 'report_recipient', email: 'dev@merchant.example', name: 'Dev', role: 'developer' };
const FIN = { id: 'usr_3', object: 'report_recipient', email: 'fin@merchant.example', role: 'finance' };
const page = (...data: unknown[]) => ({ body: { ...EMPTY_LIST, data } });
const base: Record<string, Handler> = {
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/admin/connections': { body: EMPTY_LIST },
  'GET /v1/admin/tenant': { body: { id: 'ten_A', name: 'Acme India', default_currency: 'INR', timezone: TZ, settings: {}, status: 'active' } },
  'GET /v1/admin/report_recipients': (r) => (r.url.searchParams.get('kind') === 'export' ? page(OPS, FIN) : page(DEV, FIN, OPS)),
  'GET /v1/admin/report_schedules': page(SUMMARY, EXPORT),
  'GET /v1/admin/report_schedules/rps_1': { body: SUMMARY },
  'GET /v1/admin/report_schedules/rps_2': { body: EXPORT },
  'GET /v1/admin/report_schedules/rps_1/runs': { body: EMPTY_LIST },
  'GET /v1/admin/report_schedules/rps_2/runs': page(RUN),
};
const as = (role: string): Handler => ({ body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme', role }] } });
const sent = (calls: MockRequest[], method: string, path: string) => calls.find((c) => c.method === method && c.url.pathname === path)?.body;

describe('the words of a schedule', () => {
  it('says when each frequency is sent', () => {
    expect(scheduleWords({ frequency: 'weekly', weekday: 1, hour: 9 })).toBe('Every Monday at 9:00');
    expect(scheduleWords({ frequency: 'weekly', weekday: 7, hour: 18 })).toBe('Every Sunday at 18:00');
    expect(scheduleWords({ frequency: 'monthly', month_day: 1, hour: 6 })).toBe('On the 1st of each month at 6:00');
    expect(scheduleWords({ frequency: 'monthly', month_day: 22, hour: 23 })).toBe('On the 22nd of each month at 23:00');
    expect(scheduleWords({ frequency: 'daily', hour: 7 })).toBe('Every day at 7:00');
    expect(scheduleWords({ frequency: 'hourly', hour: 0 })).toBe('Hourly at 0:00');
  });

  it('writes hours and days of the month', () => {
    expect([0, 9, 12, 23].map(hourLabel)).toEqual(['0:00', '9:00', '12:00', '23:00']);
    expect([1, 2, 3, 4, 11, 12, 13, 21, 22, 23, 28].map(ordinal)).toEqual(['1st', '2nd', '3rd', '4th', '11th', '12th', '13th', '21st', '22nd', '23rd', '28th']);
  });

  it('says the period of a report and times in the account’s time zone', () => {
    expect(periodWords('2026-12-13T18:30:00.000Z', '2026-12-14T18:30:00.000Z', TZ)).toBe('Monday 14 December 2026');
    expect(periodWords(RUN.period_from, RUN.period_to, TZ)).toBe('7 Dec – 13 Dec 2026');
    expect(periodWords('2025-12-28T18:30:00.000Z', '2026-01-04T18:30:00.000Z', TZ)).toBe('29 Dec 2025 – 4 Jan 2026');
    expect(periodWords('2026-10-31T18:30:00.000Z', '2026-11-30T18:30:00.000Z', TZ)).toBe('November 2026');
    expect(formatInZone('2026-12-14T03:30:00.000Z', TZ)).toBe('Mon 14 Dec 2026, 9:00');
    expect(formatInZone('2026-12-14T03:30:00.000Z', 'UTC')).toBe('Mon 14 Dec 2026, 3:30');
    expect(formatInZone(null, TZ)).toBe('—');
  });

  it('knows the last complete period, which Send now sends', () => {
    const wednesday = new Date('2026-12-16T05:00:00.000Z');
    expect(lastPeriodWords('weekly', TZ, wednesday)).toBe('7 Dec – 13 Dec 2026');
    expect(lastPeriodWords('monthly', TZ, wednesday)).toBe('November 2026');
    expect(lastPeriodWords('monthly', TZ, new Date('2027-01-05T05:00:00.000Z'))).toBe('December 2026');
    // Half past midnight on the 15th in India is still the 14th in UTC.
    expect(lastPeriodWords('daily', TZ, new Date('2026-12-14T19:00:00.000Z'))).toBe('Monday 14 December 2026');
  });
});

describe('the form', () => {
  it('sends a weekly summary and a monthly export as the API takes them', () => {
    // The account's currency is left out, so the summary follows it.
    expect(createBody({ ...emptyDraft(['usr_1']), name: ' Weekly sales ', weekday: 5 })).toEqual({
      name: 'Weekly sales', kind: 'summary', frequency: 'weekly', weekday: 5, hour: 9, recipients: ['usr_1'],
    });
    expect(createBody({ ...emptyDraft(['usr_1']), name: 'Sales', currency: 'USD' }).currency).toBe('USD');
    const d = { ...emptyDraft(['usr_1', 'usr_3']), name: 'Payments', kind: 'export' as const, frequency: 'monthly' as const, monthDay: 15, hour: 6, objects: ['disputes', 'payments'], format: 'jsonl' as const };
    expect(createBody(d)).toEqual({
      name: 'Payments', kind: 'export', frequency: 'monthly', month_day: 15, hour: 6, objects: ['payments', 'disputes'], format: 'jsonl', recipients: ['usr_1', 'usr_3'],
    });
    expect(createBody({ ...d, frequency: 'daily' })).not.toHaveProperty('month_day');
  });

  it('sends only what changed, and the day with a new frequency', () => {
    const d = draftOf(SUMMARY);
    expect(d.currency).toBe(''); // no currency of its own: the account's
    expect(updateBody(d, SUMMARY)).toEqual({});
    expect(updateBody({ ...d, name: ' Sales ' }, SUMMARY)).toEqual({ name: 'Sales' });
    expect(updateBody({ ...d, weekday: 3 }, SUMMARY)).toEqual({ weekday: 3 });
    expect(updateBody({ ...d, monthDay: 9 }, SUMMARY)).toEqual({}); // not monthly
    expect(updateBody({ ...d, frequency: 'monthly', monthDay: 15 }, SUMMARY)).toEqual({ frequency: 'monthly', month_day: 15 });
    expect(updateBody({ ...d, frequency: 'daily' }, SUMMARY)).toEqual({ frequency: 'daily' });
    expect(updateBody({ ...d, hour: 0 }, SUMMARY)).toEqual({ hour: 0 });
    expect(updateBody({ ...d, currency: 'USD' }, SUMMARY)).toEqual({ currency: 'USD' });
    const inUsd = { ...SUMMARY, currency: 'USD' };
    expect(updateBody({ ...draftOf(inUsd), currency: '' }, inUsd)).toEqual({ currency: '' }); // back to the account's
    expect(updateBody(draftOf(inUsd), inUsd)).toEqual({});
    expect(updateBody({ ...d, recipients: ['usr_3', 'usr_1'] }, SUMMARY)).toEqual({});
    expect(updateBody({ ...d, recipients: ['usr_3'] }, SUMMARY)).toEqual({ recipients: ['usr_3'] });

    const e = draftOf(EXPORT);
    expect(updateBody(e, EXPORT)).toEqual({});
    expect(updateBody({ ...e, objects: ['payments', 'refunds'] }, EXPORT)).toEqual({});
    expect(updateBody({ ...e, objects: ['invoices', 'refunds', 'payments'] }, EXPORT)).toEqual({ objects: ['payments', 'refunds', 'invoices'] });
    expect(updateBody({ ...e, monthDay: 2, format: 'jsonl' }, EXPORT)).toEqual({ month_day: 2, format: 'jsonl' });
    expect(updateBody({ ...e, frequency: 'weekly', weekday: 7 }, EXPORT)).toEqual({ frequency: 'weekly', weekday: 7 });
  });

  it('finds problems before sending', () => {
    expect(readDraft(emptyDraft())).toEqual({ name: 'Enter a name.', recipients: 'Choose at least one member.' });
    const d = { ...emptyDraft(['usr_2']), name: 'x', kind: 'export' as const, objects: [] };
    expect(readDraft(d, ['usr_2'])).toEqual({ objects: 'Choose at least one kind of record.', recipients: 'Remove the members who cannot receive this report.' });
    expect(readDraft({ ...d, objects: ['payments'], recipients: Array.from({ length: 21 }, (_, i) => `usr_${i}`) }).recipients).toBe('Choose at most 20 members.');
  });

  it('says in words of the role why a member cannot receive a kind', () => {
    for (const role of ['developer', 'support', 'read_only']) expect(whyNot({ role }, 'export', 'live')).toBe(`Cannot receive exports: the ${role === 'read_only' ? 'Read only' : role.charAt(0).toUpperCase() + role.slice(1)} role cannot make exports.`);
    // The server's list decides; a role that could have it gets no reason made up.
    expect(whyNot({ role: 'finance' }, 'export', 'live')).toBe('Cannot receive this report.');
    expect(whyNot({ role: 'developer' }, 'summary', 'live')).toBe('Cannot receive this report.');
  });

  it('says when an export can no longer be downloaded', () => {
    const now = new Date('2026-12-14T00:00:00.000Z');
    expect(exportProblem({ status: 'completed', expires_at: '2026-12-20T00:00:00.000Z' }, TZ, now)).toBeNull();
    expect(exportProblem({ status: 'completed', expires_at: '2026-12-10T00:00:00.000Z' }, TZ, now)).toBe('This export expired on 10 December 2026. It cannot be downloaded any more.');
    expect(exportProblem({ status: 'expired' }, TZ, now)).toBe('This export has expired. It cannot be downloaded any more.');
    expect(exportProblem({ status: 'running' }, TZ, now)).toMatch(/still being made/);
  });
});

describe('the list', () => {
  it('lists the schedules in words, with the next report in the account’s time zone', async () => {
    mockFetch(base);
    renderApp('/reports');
    const row = (await screen.findByRole('link', { name: 'Weekly sales' })).closest('tr')!;
    expect(within(row).getByText('Summary')).toBeInTheDocument();
    expect(within(row).getByText('Every Monday at 9:00')).toBeInTheDocument();
    expect(within(row).getByText('Mon 21 Dec 2026, 9:00')).toBeInTheDocument();
    expect(within(row).getByText('Active')).toBeInTheDocument();
    const other = screen.getByRole('link', { name: 'Monthly payments' }).closest('tr')!;
    expect(within(other).getByText('On the 1st of each month at 6:00')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Schedule a report' })).toHaveAttribute('href', '/reports/new');
    expect(screen.getByRole('navigation', { name: 'Main' })).toHaveTextContent('Reports');
  });

  it('explains reports when there are none, and offers no controls to a role that cannot make exports', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('developer'), 'GET /v1/admin/report_schedules': { body: EMPTY_LIST } });
    renderApp('/reports');
    expect(await screen.findByText('No reports yet')).toBeInTheDocument();
    expect(screen.getByText(/A summary gives sales, refunds, disputes/)).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Schedule a report' })).not.toBeInTheDocument();
  });

  it('shows a schedule to a role that cannot change it, without its controls', async () => {
    mockFetch({ ...base, 'GET /v1/auth/session': as('developer') });
    renderApp('/reports/rps_1');
    expect(await screen.findByRole('heading', { name: /Weekly sales/ })).toBeInTheDocument();
    for (const name of ['Edit', 'Pause', 'Send now', 'Delete']) expect(screen.queryByRole('button', { name }) ?? screen.queryByRole('link', { name })).not.toBeInTheDocument();
  });
});

describe('creating and changing', () => {
  it('shows who may receive each kind by role, and schedules a monthly export', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'POST /v1/admin/report_schedules': { status: 201, body: EXPORT } });
    renderApp('/reports/new');
    await user.type(await screen.findByLabelText(/^Name/), 'Monthly payments');
    const dev = screen.getByRole('checkbox', { name: 'Dev (dev@merchant.example)' });
    expect(dev).toBeEnabled(); // every role reads a summary
    expect(screen.getByRole('checkbox', { name: 'Ops Lead (ops@merchant.example)' })).toBeChecked(); // whoever schedules it

    await user.click(screen.getByRole('radio', { name: 'Export' }));
    expect(dev).toBeDisabled();
    expect(screen.getByText('Cannot receive exports: the Developer role cannot make exports.')).toBeInTheDocument();
    const fin = screen.getByRole('checkbox', { name: 'fin@merchant.example' });
    expect(fin).toBeEnabled();
    await user.click(fin);

    await user.selectOptions(screen.getByLabelText('Frequency'), 'monthly');
    await user.selectOptions(screen.getByLabelText('Day of the month'), '15');
    await user.selectOptions(screen.getByLabelText('Hour'), '6');
    expect(screen.getByText('In the account’s time zone, Asia/Kolkata.')).toBeInTheDocument();
    expect(screen.getByText('On the 15th of each month at 6:00 (Asia/Kolkata).')).toBeInTheDocument();
    await user.click(screen.getByRole('checkbox', { name: 'Disputes' }));
    await user.selectOptions(screen.getByLabelText('Format'), 'jsonl');
    await user.click(screen.getByRole('button', { name: 'Schedule report' }));
    await waitFor(() =>
      expect(sent(calls, 'POST', '/v1/admin/report_schedules')).toEqual({
        name: 'Monthly payments', kind: 'export', frequency: 'monthly', month_day: 15, hour: 6, objects: ['payments', 'refunds', 'disputes'], format: 'jsonl', recipients: ['usr_1', 'usr_3'],
      }),
    );
    expect(calls.filter((c) => c.url.pathname === '/v1/admin/report_recipients').map((c) => c.url.searchParams.get('kind')).sort()).toEqual(['export', 'summary']);
    expect(await screen.findByRole('heading', { name: /Monthly payments/ })).toBeInTheDocument();
  });

  it('schedules a weekly summary in the account’s currency, and puts a refusal next to its field', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'POST /v1/admin/report_schedules': {
        status: 400,
        body: { error: { type: 'invalid_request_error', code: 'parameter_invalid', param: 'recipients', message: 'usr_1 is not a member of this account who may see this report (analytics:read)' } },
      },
    });
    renderApp('/reports/new');
    await user.type(await screen.findByLabelText(/^Name/), 'Weekly sales');
    expect(screen.getByLabelText('Currency')).toHaveValue('');
    expect(screen.getByRole('option', { name: 'Account’s currency (INR)' })).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText('Day of the week'), '5');
    await user.click(screen.getByRole('button', { name: 'Schedule report' }));
    await waitFor(() =>
      expect(sent(calls, 'POST', '/v1/admin/report_schedules')).toEqual({ name: 'Weekly sales', kind: 'summary', frequency: 'weekly', weekday: 5, hour: 9, recipients: ['usr_1'] }),
    );
    const recipients = screen.getByRole('group', { name: 'Recipients' });
    expect(await within(recipients).findByText('usr_1 is not a member of this account who may see this report (analytics:read)')).toBeInTheDocument();
  });

  it('lets a finance member choose from the members, who may not list the users', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'GET /v1/auth/session': as('finance') });
    renderApp('/reports/rps_1/edit');
    const dev = await screen.findByRole('checkbox', { name: 'Dev (dev@merchant.example)' });
    expect(screen.queryByText(/Only owners and admins/)).not.toBeInTheDocument();
    await user.click(dev);
    await user.click(screen.getByRole('checkbox', { name: 'fin@merchant.example' }));
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/admin/report_schedules/rps_1')).toEqual({ recipients: ['usr_1', 'usr_2'] }));
    expect(calls.some((c) => c.url.pathname === '/v1/admin/users')).toBe(false);
  });

  it('goes back to the account’s currency', async () => {
    const user = userEvent.setup();
    const inUsd = { ...SUMMARY, currency: 'USD' };
    const { calls } = mockFetch({ ...base, 'GET /v1/admin/report_schedules/rps_1': { body: inUsd }, 'PATCH /v1/admin/report_schedules/rps_1': { body: SUMMARY } });
    renderApp('/reports/rps_1/edit');
    const currency = await screen.findByLabelText('Currency');
    expect(currency).toHaveValue('USD');
    await user.selectOptions(currency, '');
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/admin/report_schedules/rps_1')).toEqual({ currency: '' }));
  });

  it('marks a chosen member whose role cannot receive the report, who can be taken off', async () => {
    const user = userEvent.setup();
    const withDev = { ...EXPORT, recipients: ['usr_1', 'usr_2'] };
    const { calls } = mockFetch({ ...base, 'GET /v1/admin/report_schedules/rps_2': { body: withDev }, 'PATCH /v1/admin/report_schedules/rps_2': { body: EXPORT } });
    renderApp('/reports/rps_2/edit');
    const dev = await screen.findByRole('checkbox', { name: 'Dev (dev@merchant.example)' });
    expect(dev).toBeChecked();
    expect(dev).toBeEnabled();
    expect(screen.getByText('Cannot receive exports: the Developer role cannot make exports.')).toBeInTheDocument();
    await user.click(dev);
    expect(dev).toBeDisabled(); // cannot be chosen again
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/admin/report_schedules/rps_2')).toEqual({ recipients: ['usr_1'] }));
  });

  it('keeps a member who left without asking, until the recipients change', async () => {
    const user = userEvent.setup();
    const left = { ...SUMMARY, recipients: ['usr_1', 'usr_9'] };
    const { calls } = mockFetch({ ...base, 'GET /v1/admin/report_schedules/rps_1': { body: left }, 'PATCH /v1/admin/report_schedules/rps_1': { body: left } });
    renderApp('/reports/rps_1/edit');
    const gone = await screen.findByRole('checkbox', { name: 'usr_9' });
    expect(screen.getByText('Can no longer receive this report: not an active member any more.')).toBeInTheDocument();
    await user.selectOptions(screen.getByLabelText('Hour'), '10');
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/admin/report_schedules/rps_1')).toEqual({ hour: 10 }));
    await user.click(await screen.findByRole('link', { name: 'Edit' }));
    await user.click(await screen.findByRole('checkbox', { name: 'fin@merchant.example' }));
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    expect(await screen.findByText('Remove the members who cannot receive this report.')).toBeInTheDocument();
    expect(gone).not.toBeInTheDocument(); // the form was opened again
    await user.click(screen.getByRole('checkbox', { name: 'usr_9' }));
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(calls.filter((c) => c.method === 'PATCH').at(-1)?.body).toEqual({ recipients: ['usr_1', 'usr_3'] }));
  });

  it('sends a new frequency with its day, and nothing else', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'PATCH /v1/admin/report_schedules/rps_1': { body: { ...SUMMARY, frequency: 'monthly', weekday: undefined, month_day: 1 } } });
    renderApp('/reports/rps_1/edit');
    expect(await screen.findByLabelText('Kind')).toHaveValue('Summary');
    await user.selectOptions(screen.getByLabelText('Frequency'), 'monthly');
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/admin/report_schedules/rps_1')).toEqual({ frequency: 'monthly', month_day: 1 }));
  });
});

describe('the page of a schedule', () => {
  it('opens in the mode and account of the e-mail’s link', async () => {
    const { calls } = mockFetch(base);
    renderApp('/reports/rps_2?mode=live&account=ten_A');
    expect(await screen.findByRole('heading', { name: /Monthly payments/ })).toBeInTheDocument();
    const get = calls.find((c) => c.url.pathname === '/v1/admin/report_schedules/rps_2')!;
    expect(get.headers.get('PayMesh-Environment')).toBe('live');
    expect(get.headers.get('PayMesh-Tenant')).toBe('ten_A');
  });

  it('says plainly that Send now was refused for sending too many', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'POST /v1/admin/report_schedules/rps_1/send': {
        status: 429,
        body: { error: { type: 'rate_limit_error', code: 'rate_limited', message: 'at most 10 reports an hour can be sent besides their schedules; try later' } },
      },
    });
    renderApp('/reports/rps_1');
    await user.click(await screen.findByRole('button', { name: 'Send now' }));
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText(/to its 2 recipients now/)).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Send now' }));
    expect(await within(dialog).findByText('At most 10 reports an hour can be sent besides their schedules; try later.', { exact: false })).toBeInTheDocument();
    expect(calls.filter((c) => c.method === 'POST')).toHaveLength(1);
  });

  it('pauses a report', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({ ...base, 'PATCH /v1/admin/report_schedules/rps_1': { body: { ...SUMMARY, status: 'paused', next_run_at: null } } });
    renderApp('/reports/rps_1');
    await user.click(await screen.findByRole('button', { name: 'Pause' }));
    await waitFor(() => expect(sent(calls, 'PATCH', '/v1/admin/report_schedules/rps_1')).toEqual({ status: 'paused' }));
  });

  it('lists the reports sent, and says when an export has expired instead of downloading it', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch({
      ...base,
      'GET /v1/admin/exports/exp_1': { body: { id: 'exp_1', object: 'export', objects: ['payments', 'refunds'], format: 'csv', status: 'expired', from: RUN.period_from, to: RUN.period_to, created_at: RUN.created_at, expires_at: '2026-12-10T10:00:00.000Z' } },
    });
    renderApp('/reports/rps_2');
    const runs = await screen.findByRole('table', { name: 'Reports sent' });
    const row = (await within(runs).findByText('7 Dec – 13 Dec 2026')).closest('tr')!;
    expect(within(row).getByText('Sent')).toBeInTheDocument();
    expect(within(row).getByText('Mon 14 Dec 2026, 6:01')).toBeInTheDocument();
    await user.click(within(row).getByRole('button', { name: 'Download the export for 7 Dec – 13 Dec 2026' }));
    expect(await within(row).findByText('This export expired on 10 December 2026. It cannot be downloaded any more.')).toBeInTheDocument();
    expect(calls.some((c) => c.url.pathname.endsWith('/download'))).toBe(false);
  });
});
