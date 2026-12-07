import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Navigate, useNavigate, useParams } from 'react-router-dom';
import { audit, auth, exportsApi, license, users } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { AuditEvent, AuditVerifyResult, DashboardSession, DataExport, MfaSetupResponse, Tenant, User } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { CheckboxGroup, SelectField, TextAreaField, TextField } from '../../components/Field';
import { PasswordField } from '../../components/PasswordField';
import { Callout, CopyButton, DescriptionList, JsonViewer, Mono, PageHeader, SecretOnceDialog, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { Tabs } from '../../components/Tabs';
import { useToast } from '../../components/Toasts';
import { dateInputToIso, formatCount, formatDate, formatDateTime, humanize } from '../../lib/format';
import { ROLES, useCan } from '../../lib/permissions';
import { CURRENCIES, useTenant } from '../../lib/queries';
import { formatMoney, minorToDecimalString, parseMajorToMinor } from '../../lib/money';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { describeError } from '../../api/errors';
import { tenant as tenantApi } from '../../api/endpoints';

const TABS = ['tenant', 'users', 'audit', 'exports', 'license', 'security'] as const;

function TenantTab() {
  const q = useTenant();
  const canEdit = useCan('users:manage');
  const [form, setForm] = useState<{ name: string; country: string; default_currency: string; timezone: string; settings: string } | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    if (q.data) setForm({ name: q.data.name, country: q.data.country, default_currency: q.data.default_currency, timezone: q.data.timezone, settings: JSON.stringify(q.data.settings ?? {}, null, 2) });
  }, [q.data]);
  const save = useApiMutation({
    fn: (body: Partial<Tenant>, key) => tenantApi.update(body, key),
    invalidate: [['tenant']],
    successMessage: 'Settings saved.',
  });
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  if (!q.data || !form) return <Loading />;
  const t = q.data;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    let settings: Record<string, unknown>;
    try {
      settings = JSON.parse(form.settings || '{}') as Record<string, unknown>;
      if (typeof settings !== 'object' || settings === null || Array.isArray(settings)) throw new Error('not an object');
    } catch {
      setError('Settings must be a JSON object.');
      return;
    }
    setError(null);
    save.mutate({ name: form.name.trim(), country: form.country.trim().toUpperCase(), default_currency: form.default_currency, timezone: form.timezone.trim(), settings });
  };
  return (
    <form className="form card" onSubmit={submit} aria-label="Account settings">
      <DescriptionList items={[['Account ID', <Mono key="i">{t.id}</Mono>], ['API version', t.api_version], ['Status', <StatusBadge key="s" status={t.status} />], ['Created', formatDateTime(t.created_at)]]} />
      <fieldset disabled={!canEdit} className="fieldset fieldset--plain">
        <legend className="sr-only">Editable settings</legend>
        <div className="grid-2">
          <TextField label="Account name" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} required />
          <TextField label="Country (ISO 3166)" maxLength={2} value={form.country} onChange={(e) => setForm({ ...form, country: e.target.value })} required />
          <SelectField label="Default currency" value={form.default_currency} onChange={(e) => setForm({ ...form, default_currency: e.target.value })} options={Array.from(new Set([form.default_currency, ...CURRENCIES]))} />
          <TextField label="Time zone (IANA)" placeholder="Asia/Kolkata" value={form.timezone} onChange={(e) => setForm({ ...form, timezone: e.target.value })} required />
        </div>
        <TextAreaField
          label="Advanced settings (JSON)"
          hint="e.g. decline_as_error, expose_provider_codes, reconciliation schedule. Unknown keys are rejected by the server."
          rows={10}
          className="mono-input"
          value={form.settings}
          onChange={(e) => setForm({ ...form, settings: e.target.value })}
          error={error}
        />
        <div className="form-actions">
          <Button type="submit" variant="primary" loading={save.isPending}>
            Save settings
          </Button>
        </div>
      </fieldset>
      {!canEdit && <Callout tone="info">Only owners and admins can change account settings.</Callout>}
    </form>
  );
}

function UsersTab() {
  const { user: me } = useSession();
  const canManage = useCan('users:manage');
  const list = useCursorList<User>(['users', 'list'], (c) => users.list(c));
  const [inviting, setInviting] = useState(false);
  const [invite, setInvite] = useState({ email: '', role: 'developer' });
  const [invited, setInvited] = useState<User | null>(null);
  const [roleChange, setRoleChange] = useState<{ user: User; role: string } | null>(null);
  const [removing, setRemoving] = useState<User | null>(null);
  const [limitFor, setLimitFor] = useState<User | null>(null);
  const [limitInput, setLimitInput] = useState('');
  const [limitError, setLimitError] = useState<string | null>(null);
  const tenantQ = useTenant();
  const currency = tenantQ.data?.default_currency ?? '';
  const create = useApiMutation({
    fn: (b: { email: string; role: string }, key) => users.invite(b, key),
    invalidate: [['users']],
    successMessage: (u: User) => `Invitation created for ${u.email}.`,
    onSuccess: (u: User) => {
      setInviting(false);
      setInvite({ email: '', role: 'developer' });
      // PayMesh does not send email: the one-time link must be shared by the inviter.
      if (u.invite_url) setInvited(u);
    },
  });
  const change = useApiMutation({
    fn: (v: { id: string; role: string }, key) => users.changeRole(v.id, v.role, key),
    invalidate: [['users']],
    silentError: true,
    successMessage: 'Role changed.',
  });
  const setLimit = useApiMutation({
    fn: (v: { id: string; limit: number }, key) => users.setRefundLimit(v.id, v.limit, key),
    invalidate: [['users']],
    successMessage: 'Refund limit saved.',
    onSuccess: () => setLimitFor(null),
  });
  const openLimit = (u: User) => {
    setLimitFor(u);
    setLimitError(null);
    setLimitInput(u.refund_limit != null && currency ? minorToDecimalString(u.refund_limit, currency) : '');
  };
  const submitLimit = (e: FormEvent) => {
    e.preventDefault();
    if (!limitFor || !currency) return;
    const minor = parseMajorToMinor(limitInput, currency);
    if (minor === null) {
      setLimitError(`Enter an amount in ${currency}, such as 500 or 500.00.`);
      return;
    }
    setLimitError(null);
    setLimit.mutate({ id: limitFor.id, limit: minor });
  };
  const remove = useApiMutation({
    fn: (id: string, key) => users.remove(id, key),
    invalidate: [['users']],
    silentError: true,
    successMessage: 'User removed.',
  });
  return (
    <>
      <div className="toolbar">
        <p className="muted">Roles follow the permission matrix: owner, admin, developer, finance, support, read-only, auditor.</p>
        {canManage && (
          <Button variant="primary" onClick={() => setInviting(true)}>
            Invite user
          </Button>
        )}
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No users" />}>
        <Table
          caption="Users"
          captionHidden
          rows={list.items}
          rowKey={(u) => u.id}
          columns={[
            { header: 'Email', cell: (u) => <>{u.email}{u.id === me?.id && <> <Badge tone="info">You</Badge></>}</> },
            {
              header: 'Role',
              cell: (u) =>
                canManage && u.id !== me?.id ? (
                  <SelectField label={`Role for ${u.email}`} hideLabel value={u.role} onChange={(e) => setRoleChange({ user: u, role: e.target.value })} options={ROLES.map((r) => ({ value: r, label: humanize(r) }))} />
                ) : (
                  humanize(u.role)
                ),
            },
            { header: 'Status', cell: (u) => <StatusBadge status={u.status} /> },
            { header: '2FA', cell: (u) => (u.mfa_enabled ? <Badge tone="success">Enabled</Badge> : <Badge tone="warning">Off</Badge>) },
            {
              header: 'Refund limit per 24 hours',
              cell: (u) => {
                if (u.role !== 'support') return <span className="muted">—</span>;
                const shown = u.refund_limit != null ? formatMoney(u.refund_limit, currency) : <Badge tone="warning">Not set (cannot refund)</Badge>;
                return canManage && u.id !== me?.id ? (
                  <>
                    {shown}{' '}
                    {/* The accessible name starts with the visible text (WCAG 2.5.3 label in name). */}
                    <Button size="sm" onClick={() => openLimit(u)} aria-label={`${u.refund_limit != null ? 'Change limit' : 'Set limit'} for ${u.email}`}>
                      {u.refund_limit != null ? 'Change limit' : 'Set limit'}
                    </Button>
                  </>
                ) : (
                  shown
                );
              },
            },
            { header: 'Added', cell: (u) => formatDate(u.created_at), priority: 'low' },
            {
              header: <span className="sr-only">Actions</span>,
              cell: (u) =>
                canManage && u.id !== me?.id ? (
                  <Button size="sm" variant="danger" onClick={() => setRemoving(u)}>
                    Remove
                  </Button>
                ) : null,
            },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
      <Dialog open={inviting} onClose={() => setInviting(false)} title="Invite user" size="sm" busy={create.isPending}>
        <form className="form" onSubmit={(e) => { e.preventDefault(); create.mutate({ email: invite.email.trim(), role: invite.role }); }}>
          <TextField label="Email" type="email" value={invite.email} onChange={(e) => setInvite({ ...invite, email: e.target.value })} required autoFocus />
          <SelectField label="Role" value={invite.role} onChange={(e) => setInvite({ ...invite, role: e.target.value })} options={ROLES.map((r) => ({ value: r, label: humanize(r) }))} />
          <div className="form-actions">
            <Button onClick={() => setInviting(false)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={create.isPending}>
              Send invitation
            </Button>
          </div>
        </form>
      </Dialog>
      <SecretOnceDialog
        open={invited !== null}
        onClose={() => setInvited(null)}
        title="Invitation link"
        secret={invited?.invite_url}
        description={
          <>
            Send this link to <strong>{invited?.email}</strong> over a channel you trust. The link lets them join as{' '}
            <strong>{humanize(invited?.role)}</strong>, with a new password, or with their existing PayMesh password if they already have an
            account. It expires in 72 hours.
          </>
        }
      />
      <ConfirmDialog
        open={roleChange !== null}
        onClose={() => setRoleChange(null)}
        title="Change role"
        tone="primary"
        confirmLabel="Change role"
        onConfirm={() => change.mutateAsync({ id: roleChange!.user.id, role: roleChange!.role })}
        effect={
          <p>
            <strong>{roleChange?.user.email}</strong> changes from <strong>{humanize(roleChange?.user.role)}</strong> to{' '}
            <strong>{humanize(roleChange?.role)}</strong> in this account, effective on their next request. Role changes require recent re-authentication
            and are audited.
          </p>
        }
      />
      <Dialog open={limitFor !== null} onClose={() => setLimitFor(null)} title="Refund limit per 24 hours" size="sm" busy={setLimit.isPending}>
        <form className="form" onSubmit={submitLimit} noValidate>
          <p>
            The most <strong>{limitFor?.email}</strong> may refund in any 24 hours, all their refunds added up (failed and cancelled refunds do
            not count). A support user without a limit cannot refund at all.
          </p>
          <TextField
            label={`Limit${currency ? ` (${currency})` : ''}`}
            inputMode="decimal"
            value={limitInput}
            onChange={(e) => setLimitInput(e.target.value)}
            error={limitError}
            hint="A new refund is refused when it would take their refunds of the last 24 hours in its currency above this amount (in minor units: for a payment in another currency the same number of minor units applies). Changing it requires recent re-authentication and is audited."
            required
            autoFocus
          />
          <div className="form-actions">
            <Button onClick={() => setLimitFor(null)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={setLimit.isPending} disabled={!currency}>
              Save limit
            </Button>
          </div>
        </form>
      </Dialog>
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        title="Remove user"
        confirmLabel="Remove user"
        onConfirm={() => remove.mutateAsync(removing!.id)}
        effect={<p><strong>{removing?.email}</strong> loses access to this account immediately and their sessions for it end. Their audit history is kept.</p>}
      />
    </>
  );
}

function AuditTab() {
  const canView = useCan('audit:view');
  const [draft, setDraft] = useState({ actor: '', action: '', from: '', to: '' });
  const [applied, setApplied] = useState(draft);
  const [verify, setVerify] = useState<AuditVerifyResult | null>(null);
  const filters = { actor: applied.actor || undefined, action: applied.action || undefined, from: dateInputToIso(applied.from), to: dateInputToIso(applied.to, true) };
  const list = useCursorList<AuditEvent>(['audit', filters], (c) => audit.list({ ...filters, ...c }), { enabled: canView });
  const verifyM = useApiMutation({ fn: (_: void, key) => audit.verify(key), onSuccess: (r) => setVerify(r) });
  if (!canView) return <Callout tone="info">Only owners, admins and auditors can view the audit log.</Callout>;
  return (
    <>
      <form className="filters__form filters__form--inline" onSubmit={(e) => { e.preventDefault(); setApplied(draft); }} aria-label="Audit filters">
        <TextField label="Actor" placeholder="user or key ID" value={draft.actor} onChange={(e) => setDraft({ ...draft, actor: e.target.value })} />
        <TextField label="Action" placeholder="e.g. routing_policy.activate" value={draft.action} onChange={(e) => setDraft({ ...draft, action: e.target.value })} />
        <TextField label="From" type="date" value={draft.from} onChange={(e) => setDraft({ ...draft, from: e.target.value })} />
        <TextField label="To" type="date" value={draft.to} onChange={(e) => setDraft({ ...draft, to: e.target.value })} />
        <Button type="submit" variant="primary">
          Apply
        </Button>
        <Button onClick={() => verifyM.mutate()} loading={verifyM.isPending}>
          Verify hash chain
        </Button>
      </form>
      {verify && (
        <Callout tone={verify.valid ? 'info' : 'danger'}>
          {verify.valid ? (
            <><Badge tone="success">Hash chain intact</Badge> {formatCount(verify.checked)} entries verified.</>
          ) : (
            <><Badge tone="danger">Hash chain broken</Badge> First invalid entry: #{verify.first_invalid_seq ?? '?'}. {verify.message}</>
          )}
        </Callout>
      )}
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No audit events match" />}>
        <Table
          caption="Audit log (append-only)"
          captionHidden
          rows={list.items}
          rowKey={(a) => String(a.seq)}
          columns={[
            { header: '#', align: 'right', cell: (a) => a.seq },
            { header: 'Time', cell: (a) => formatDateTime(a.created_at) },
            { header: 'Actor', cell: (a) => <>{humanize(a.actor_type)} <Mono>{a.actor_id}</Mono></> },
            { header: 'Action', cell: (a) => <code>{a.action}</code> },
            { header: 'Object', cell: (a) => (a.object_id ? <>{a.object_type} <Mono>{a.object_id}</Mono></> : '—'), priority: 'low' },
            { header: 'IP', cell: (a) => a.ip ?? '—', priority: 'low' },
            { header: 'Details', cell: (a) => <JsonViewer value={a.details} label="Details" collapsed /> },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

async function downloadExport(exp: DataExport): Promise<void> {
  const res = await exportsApi.download(exp.id);
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = `paymesh-export-${exp.id}.${exp.format === 'jsonl' ? 'jsonl' : 'csv'}`;
  document.body.appendChild(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

function ExportsTab() {
  const canExport = useCan('exports');
  const toast = useToast();
  const list = useCursorList<DataExport>(['exports'], (c) => exportsApi.list(c), { enabled: canExport });
  const [form, setForm] = useState({ objects: ['payments', 'refunds'], from: '', to: '', format: 'csv' as 'csv' | 'jsonl' });
  const create = useApiMutation({
    fn: (b: { objects: string[]; from: string; to: string; format: 'csv' | 'jsonl' }, key) => exportsApi.create(b, key),
    invalidate: [['exports']],
    successMessage: 'Export queued. It appears below when ready.',
  });
  if (!canExport) return <Callout tone="info">Your role cannot create data exports.</Callout>;
  const valid = form.objects.length > 0 && form.from && form.to && form.from <= form.to;
  return (
    <>
      <Section title="New export" id="exp-new">
        <form className="form" onSubmit={(e) => { e.preventDefault(); if (valid) create.mutate({ objects: form.objects, from: dateInputToIso(form.from)!, to: dateInputToIso(form.to, true)!, format: form.format }); }}>
          <CheckboxGroup legend="Objects" options={['payments', 'refunds', 'attempts', 'events']} value={form.objects} onChange={(objects) => setForm({ ...form, objects })} />
          <div className="grid-3">
            <TextField label="From" type="date" value={form.from} onChange={(e) => setForm({ ...form, from: e.target.value })} required />
            <TextField label="To" type="date" value={form.to} onChange={(e) => setForm({ ...form, to: e.target.value })} required />
            <SelectField label="Format" value={form.format} onChange={(e) => setForm({ ...form, format: e.target.value as 'csv' | 'jsonl' })} options={[{ value: 'csv', label: 'CSV' }, { value: 'jsonl', label: 'JSON Lines' }]} />
          </div>
          <p className="muted small">Exports are audited.</p>
          <div className="form-actions">
            <Button type="submit" variant="primary" disabled={!valid} loading={create.isPending}>
              Create export
            </Button>
          </div>
        </form>
      </Section>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No exports yet" />}>
        <Table
          caption="Exports"
          captionHidden
          rows={list.items}
          rowKey={(x) => x.id}
          columns={[
            { header: 'Export', cell: (x) => <Mono>{x.id}</Mono> },
            { header: 'Objects', cell: (x) => x.objects.join(', ') },
            { header: 'Period', cell: (x) => `${formatDate(x.from)} – ${formatDate(x.to)}` },
            { header: 'Format', cell: (x) => x.format.toUpperCase() },
            { header: 'Status', cell: (x) => <StatusBadge status={x.status} /> },
            { header: 'Rows', align: 'right', cell: (x) => formatCount(x.row_count) },
            {
              header: <span className="sr-only">Download</span>,
              cell: (x) =>
                x.status === 'completed' ? (
                  <Button size="sm" onClick={() => downloadExport(x).catch((e: unknown) => toast.error(describeError(e)))}>
                    Download
                  </Button>
                ) : null,
            },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

function LicenseTab() {
  const q = useQuery({ queryKey: ['license'], queryFn: license.get });
  return (
    <QueryState query={q}>
      {q.data && (
        <Section title="Licence" id="lic">
          <DescriptionList
            items={[
              ['Edition', humanize(q.data.edition)],
              ['Status', <StatusBadge key="s" status={q.data.status === 'valid' ? 'active' : q.data.status} label={humanize(q.data.status)} />],
              ['Licensee', q.data.licensee ?? '—'],
              ['Expires', formatDateTime(q.data.expires_at)],
              ['Features', q.data.features?.join(', ') || '—'],
            ]}
          />
        </Section>
      )}
    </QueryState>
  );
}

function SecurityTab() {
  const { user, establish } = useSession();
  const [pw, setPw] = useState({ current: '', next: '', confirm: '' });
  const [setup, setSetup] = useState<MfaSetupResponse | null>(null);
  const [code, setCode] = useState('');
  const change = useApiMutation({
    fn: (b: { current_password: string; new_password: string }) => auth.changePassword(b),
    successMessage: 'Password changed.',
    onSuccess: () => setPw({ current: '', next: '', confirm: '' }),
  });
  const mfaSetup = useApiMutation({ fn: () => auth.mfaSetup(), onSuccess: (r) => setSetup(r) });
  const mfaEnable = useApiMutation({
    fn: (c: string) => auth.mfaEnable(c),
    successMessage: 'Two-factor authentication enabled. You will need a code at your next sign-in.',
    onSuccess: () => {
      setSetup(null);
      setCode('');
      // Refresh the session so the UI reflects mfa_enabled.
      auth.session().then(establish, () => undefined);
    },
  });
  const pwChars = [...pw.next].length;
  const pwError = pw.next && pwChars < 12 ? 'Use at least 12 characters' : pwChars > 128 ? 'Use at most 128 characters' : pw.confirm && pw.confirm !== pw.next ? 'Passwords do not match' : null;
  return (
    <div className="grid-2">
      <Section title="Change password" id="sec-pw">
        <form className="form" onSubmit={(e) => { e.preventDefault(); if (!pwError) change.mutate({ current_password: pw.current, new_password: pw.next }); }}>
          <PasswordField label="Current password" autoComplete="current-password" value={pw.current} onChange={(e) => setPw({ ...pw, current: e.target.value })} required />
          <PasswordField label="New password" autoComplete="new-password" meter value={pw.next} onChange={(e) => setPw({ ...pw, next: e.target.value })} required minLength={12} />
          <PasswordField label="Confirm new password" autoComplete="new-password" value={pw.confirm} onChange={(e) => setPw({ ...pw, confirm: e.target.value })} required error={pwError} />
          <div className="form-actions">
            <Button type="submit" variant="primary" loading={change.isPending} disabled={Boolean(pwError) || !pw.current || !pw.next}>
              Change password
            </Button>
          </div>
        </form>
      </Section>
      <Section title="Two-factor authentication" id="sec-mfa">
        {user?.mfa_enabled ? (
          <p><Badge tone="success">Enabled</Badge> Your account requires an authenticator code at sign-in.</p>
        ) : setup ? (
          <form className="form" onSubmit={(e) => { e.preventDefault(); mfaEnable.mutate(code); }}>
            <p>Add this account to your authenticator app using the setup key, then enter the 6-digit code.</p>
            <div className="secret-box">
              <Mono>{setup.secret}</Mono>
              <CopyButton value={setup.secret} label="Copy setup key" />
            </div>
            <details>
              <summary>Show otpauth URL</summary>
              <p className="mono break small">{setup.otpauth_url}</p>
            </details>
            <TextField label="Authenticator code" inputMode="numeric" autoComplete="one-time-code" maxLength={6} pattern="[0-9]{6}" value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, ''))} required />
            <div className="form-actions">
              <Button onClick={() => setSetup(null)}>Cancel</Button>
              <Button type="submit" variant="primary" loading={mfaEnable.isPending} disabled={code.length !== 6}>
                Enable 2FA
              </Button>
            </div>
          </form>
        ) : (
          <>
            <p><Badge tone="warning">Off</Badge> Protect your account with a time-based one-time code.</p>
            <Button variant="primary" onClick={() => mfaSetup.mutate()} loading={mfaSetup.isPending}>
              Set up 2FA
            </Button>
          </>
        )}
      </Section>
    </div>
  );
}

/** The signed-in user's own dashboard sessions; any other than this one can be signed out. */
function ActiveSessions() {
  const q = useQuery({ queryKey: ['auth-sessions'], queryFn: () => auth.sessions() });
  const [revoking, setRevoking] = useState<DashboardSession | null>(null);
  const revoke = useApiMutation({
    fn: (id: string) => auth.revokeSession(id),
    invalidate: [['auth-sessions']],
    silentError: true,
    successMessage: 'Session signed out.',
  });
  const rows = q.data?.data ?? [];
  return (
    <Section title="Active sessions" id="sec-sessions">
      <p className="muted">Where you are signed in to the dashboard. Sign out any session you do not recognise, then change your password.</p>
      <QueryState query={q} isEmpty={rows.length === 0} empty={<EmptyState title="No active sessions" />}>
        <Table
          caption="Active sessions"
          captionHidden
          rows={rows}
          rowKey={(s) => s.id}
          columns={[
            { header: 'Signed in', cell: (s) => <>{formatDateTime(s.created_at)}{s.current && <> <Badge tone="info">This session</Badge></>}</> },
            { header: 'Last active', cell: (s) => formatDateTime(s.last_seen_at) },
            { header: 'IP address', cell: (s) => (s.ip ? <Mono>{s.ip}</Mono> : <span className="muted">—</span>) },
            { header: 'Browser', cell: (s) => <span className="small break">{s.user_agent || '—'}</span>, priority: 'low' },
            {
              header: <span className="sr-only">Actions</span>,
              cell: (s) =>
                s.current ? null : (
                  <Button size="sm" variant="danger" onClick={() => setRevoking(s)} aria-label={`Sign out the session signed in ${formatDateTime(s.created_at)}`}>
                    Sign out
                  </Button>
                ),
            },
          ]}
        />
      </QueryState>
      <ConfirmDialog
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        title="Sign out session"
        confirmLabel="Sign out session"
        onConfirm={() => revoke.mutateAsync(revoking!.id)}
        effect={
          <p>
            The session signed in {revoking ? formatDateTime(revoking.created_at) : ''}
            {revoking?.ip ? <> from <Mono>{revoking.ip}</Mono></> : null} ends immediately. Whoever uses it must sign in again.
          </p>
        }
      />
    </Section>
  );
}

export default function SettingsPage() {
  const { tab = 'tenant' } = useParams();
  const navigate = useNavigate();
  if (!(TABS as readonly string[]).includes(tab)) return <Navigate to="/settings/tenant" replace />;
  return (
    <>
      <PageHeader title="Settings" />
      <Tabs
        label="Settings"
        value={tab}
        onChange={(t) => navigate(`/settings/${t}`)}
        items={[
          { id: 'tenant', label: 'Account', content: <TenantTab /> },
          { id: 'users', label: 'Users & roles', content: <UsersTab /> },
          { id: 'audit', label: 'Audit log', content: <AuditTab /> },
          { id: 'exports', label: 'Data export', content: <ExportsTab /> },
          { id: 'license', label: 'Licence', content: <LicenseTab /> },
          { id: 'security', label: 'Security', content: <><SecurityTab /><ActiveSessions /></> },
        ]}
      />
    </>
  );
}
