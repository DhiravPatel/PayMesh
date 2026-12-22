import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useParams } from 'react-router-dom';
import { adapters, connections } from '../../api/endpoints';
import type { Connection, MethodHealth, ValidationResult } from '../../api/types';
import { Badge, MaturityBadge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { CheckboxField, TextAreaField, TextField } from '../../components/Field';
import { Callout, DescriptionList, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { Tabs } from '../../components/Tabs';
import { formatDateTime, formatMs, formatPercent, humanize } from '../../lib/format';
import { formatBps, formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { describeError } from '../../api/errors';
import { ConnectionCheck } from './ConnectionCheck';
import { CredentialFields, credentialProblem } from './connectionForms';
import { ProviderSetup } from './ProviderSetup';
import { SettingsFields, draftToSettings, missingSettings, settingsToDraft } from './SettingsFields';
import type { SettingsDraft } from './SettingsFields';

type OverrideState = 'forced_open' | 'forced_closed' | 'auto';

const OVERRIDE_EFFECT: Record<OverrideState, string> = {
  forced_open: 'PayMesh stops routing new payments for this method to this connection (breaker forced open) until you return it to automatic.',
  forced_closed: 'PayMesh keeps routing to this connection for this method even if it is failing (breaker forced closed). Use with care.',
  auto: 'The circuit breaker returns to automatic health tracking.',
};

/** The shortest reason PayMesh accepts for enabling a live connection before its check has passed. */
const SKIP_REASON_MIN = 10;

export default function ConnectionDetail() {
  const { id = '' } = useParams();
  const [tab, setTab] = useState('health');
  const [toggle, setToggle] = useState(false);
  const [skip, setSkip] = useState(false);
  const [skipReason, setSkipReason] = useState('');
  const [rotateOpen, setRotateOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [override, setOverride] = useState<{ method: string; state: OverrideState } | null>(null);
  const [validation, setValidation] = useState<ValidationResult | null>(null);
  const canManage = useCan('connections:manage');

  const q = useQuery({ queryKey: ['connections', 'detail', id], queryFn: () => connections.get(id), refetchInterval: (x) => (x.state.data?.verified_at ? false : 15_000) });
  const health = useQuery({ queryKey: ['connections', 'health', id], queryFn: () => connections.health(id), enabled: q.isSuccess, refetchInterval: 15_000 });
  const caps = useQuery({ queryKey: ['connections', 'caps', id], queryFn: () => connections.capabilities(id), enabled: q.isSuccess && tab === 'capabilities' });

  const manifests = useQuery({ queryKey: ['adapters'], queryFn: adapters.list, staleTime: 300_000 });
  const manifest = manifests.data?.data.find((a) => a.code === q.data?.adapter.code);

  const validate = useApiMutation({
    fn: (_: void, key) => connections.validate(id, key),
    invalidate: [['connections', 'check', id]],
    onSuccess: (r) => setValidation(r),
  });
  const setEnabled = useApiMutation({
    fn: (enabled: boolean, key) => connections.setEnabled(id, enabled, key, enabled && skip ? skipReason.trim() : undefined),
    invalidate: [['connections']],
    silentError: true,
    successMessage: (c: Connection) => `Connection is now ${humanize(c.status).toLowerCase()}.`,
  });
  const overrideHealth = useApiMutation({
    fn: (v: { method: string; state: OverrideState }, key) => connections.overrideHealth(id, v.method, v.state, key),
    invalidate: [['connections', 'health', id]],
    silentError: true,
    successMessage: 'Breaker override applied (audited).',
  });

  if (q.isPending) return <Loading label="Loading connection…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const c = q.data;
  const unproved = c.environment === 'live' && !c.verified_at;
  const currency = c.currencies[0] ?? 'INR';
  const enabled = c.status === 'active';

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/providers', label: 'Providers' }}
        title={
          <>
            {c.display_name} <StatusBadge status={c.status} />
          </>
        }
        subtitle={
          <>
            {c.provider} · <Mono>{c.id}</Mono> · {c.environment}
          </>
        }
        actions={
          <>
            {canManage && (
              <>
                <Button onClick={() => validate.mutate()} loading={validate.isPending}>
                  Validate credentials
                </Button>
                <Button onClick={() => setRotateOpen(true)}>Rotate credentials</Button>
                {manifest && Object.keys(manifest.settings_schema.properties ?? {}).length > 0 && <Button onClick={() => setSettingsOpen(true)}>Settings</Button>}
                <Button variant={enabled ? 'danger' : 'primary'} onClick={() => setToggle(true)}>
                  {enabled ? 'Disable' : 'Enable'}
                </Button>
              </>
            )}
          </>
        }
      />

      {validation && (
        <Callout tone={validation.valid ? 'info' : 'danger'}>
          {validation.valid ? (
            <Badge tone="success">Credentials valid at provider</Badge>
          ) : (
            <>
              <Badge tone="danger">Validation failed</Badge>
              <ul>
                {validation.issues.map((i) => (
                  <li key={`${i.path}-${i.code}`}>
                    {i.message} <span className="muted">({i.code})</span>
                  </li>
                ))}
              </ul>
            </>
          )}
        </Callout>
      )}

      <Section title="Set up at the provider" id="conn-webhook">
        <ProviderSetup connection={c} adapter={manifest} />
      </Section>

      <ConnectionCheck connection={c} />

      <Section title="Connection" id="conn-summary">
        <DescriptionList
          items={[
            ['Adapter', `${c.adapter.code} v${c.adapter.version}`],
            ['Adapter maturity', <MaturityBadge key="m" maturity={c.adapter.maturity} />],
            ['Credential fingerprint', <Mono key="f">{c.credential_fingerprint}</Mono>],
            ['Allow experimental (live)', c.allow_experimental ? 'Yes' : 'No'],
            ['Methods', c.enabled_methods.map(humanize).join(', ') || '—'],
            ['Currencies', c.currencies.join(', ') || '—'],
            ['Created', formatDateTime(c.created_at)],
            ['Updated', formatDateTime(c.updated_at)],
          ]}
        />
      </Section>

      <Tabs
        label="Connection details"
        value={tab}
        onChange={setTab}
        items={[
          {
            id: 'health',
            label: 'Health',
            content: (
              <QueryState query={health} isEmpty={(health.data?.methods.length ?? 0) === 0} empty={<EmptyState title="No health data yet">Health appears once traffic flows.</EmptyState>}>
                <Table<MethodHealth>
                  caption="Health per method"
                  captionHidden
                  rows={health.data?.methods ?? []}
                  rowKey={(m) => m.method}
                  columns={[
                    { header: 'Method', cell: (m) => humanize(m.method) },
                    { header: 'Breaker', cell: (m) => <StatusBadge status={m.state} label={m.state === 'closed' ? 'Closed (healthy)' : undefined} /> },
                    { header: 'Requests (60 s)', align: 'right', cell: (m) => m.window.requests },
                    { header: 'Provider failures', align: 'right', cell: (m) => `${m.window.provider_failures} (${formatPercent(m.window.failure_ratio)})` },
                    { header: 'p95 latency', align: 'right', cell: (m) => formatMs(m.window.p95_ms) },
                    { header: 'Opened at', cell: (m) => formatDateTime(m.opened_at), priority: 'low' },
                    {
                      header: 'Operator override',
                      cell: (m) =>
                        canManage ? (
                          <span className="btn-group">
                            {m.state !== 'forced_open' && (
                              <Button size="sm" variant="danger" onClick={() => setOverride({ method: m.method, state: 'forced_open' })}>
                                Force open
                              </Button>
                            )}
                            {m.state !== 'forced_closed' && (
                              <Button size="sm" onClick={() => setOverride({ method: m.method, state: 'forced_closed' })}>
                                Force closed
                              </Button>
                            )}
                            {(m.state === 'forced_open' || m.state === 'forced_closed') && (
                              <Button size="sm" onClick={() => setOverride({ method: m.method, state: 'auto' })}>
                                Automatic
                              </Button>
                            )}
                          </span>
                        ) : (
                          '—'
                        ),
                    },
                  ]}
                />
              </QueryState>
            ),
          },
          {
            id: 'capabilities',
            label: 'Capabilities',
            content: (
              <QueryState query={caps} isEmpty={(caps.data?.capabilities.length ?? 0) === 0} empty={<EmptyState title="No capabilities reported" />}>
                <Table
                  caption="Capabilities"
                  captionHidden
                  rows={caps.data?.capabilities ?? []}
                  rowKey={(x) => x.name}
                  columns={[
                    { header: 'Capability', cell: (x) => <Mono>{x.name}</Mono> },
                    { header: 'Supported', cell: (x) => (x.supported ? <Badge tone="success">Supported</Badge> : <Badge tone="neutral">Not supported</Badge>) },
                    { header: 'Maturity', cell: (x) => <MaturityBadge maturity={x.maturity} /> },
                    { header: 'Notes', cell: (x) => x.notes ?? '—', priority: 'low' },
                  ]}
                />
              </QueryState>
            ),
          },
          {
            id: 'config',
            label: 'Limits & fees',
            content: (
              <>
                <h3>Amount limits</h3>
                {Object.keys(c.limits ?? {}).length === 0 ? (
                  <p>No limits configured.</p>
                ) : (
                  <Table
                    caption="Limits"
                    captionHidden
                    rows={Object.entries(c.limits)}
                    rowKey={([m]) => m}
                    columns={[
                      { header: 'Method', cell: ([m]) => humanize(m) },
                      { header: 'Minimum', align: 'right', cell: ([, l]) => (l.min_amount !== undefined ? formatMoney(l.min_amount, currency) : '—') },
                      { header: 'Maximum', align: 'right', cell: ([, l]) => (l.max_amount !== undefined ? formatMoney(l.max_amount, currency) : '—') },
                    ]}
                  />
                )}
                <h3>Fee schedule</h3>
                <p className="muted small">Used for estimated fees and lowest-cost routing. Reconciliation compares these with actual fees.</p>
                {c.fees.length === 0 ? (
                  <p>No fee rows configured.</p>
                ) : (
                  <Table
                    caption="Fee schedule"
                    captionHidden
                    rows={c.fees}
                    rowKey={(f, i) => `${f.method}-${f.network ?? ''}-${i}`}
                    columns={[
                      { header: 'Method', cell: (f) => humanize(f.method) },
                      { header: 'Network', cell: (f) => f.network ?? 'Any' },
                      { header: 'Percent', align: 'right', cell: (f) => formatBps(f.percent_bps) },
                      { header: 'Fixed', align: 'right', cell: (f) => formatMoney(f.fixed, f.currency ?? currency) },
                      { header: 'Tax', align: 'right', cell: (f) => (f.tax_bps !== undefined ? formatBps(f.tax_bps) : '—') },
                    ]}
                  />
                )}
              </>
            ),
          },
        ]}
      />

      <ConfirmDialog
        open={toggle}
        onClose={() => {
          setToggle(false);
          setSkip(false);
          setSkipReason('');
        }}
        title={enabled ? 'Disable connection' : 'Enable connection'}
        confirmDisabled={!enabled && unproved && (!skip || [...skipReason.trim()].length < SKIP_REASON_MIN)}
        tone={enabled ? 'danger' : 'primary'}
        confirmLabel={enabled ? 'Disable connection' : 'Enable connection'}
        onConfirm={() => setEnabled.mutateAsync(!enabled)}
        effect={
          enabled ? (
            <p>
              Routing stops sending <strong>new</strong> payments to <strong>{c.display_name}</strong>. In-flight payments, refunds and
              webhooks on this connection continue to be processed. Policies that list only this connection will have no eligible provider.
            </p>
          ) : (
            <>
              <p>
                Your active routing policy can send customer payments to <strong>{c.display_name}</strong>.
              </p>
              {unproved && (
                <>
                  <Callout tone="warning">
                    It has not passed its connection check, so customers cannot use it yet. Make a test payment, refund it, and wait for
                    the provider’s webhook. Then enable it.
                  </Callout>
                  <CheckboxField
                    label="Enable it anyway"
                    hint="Only if you know it works, for example because it took payments in your old system."
                    checked={skip}
                    onChange={(e) => setSkip(e.target.checked)}
                  />
                  {skip && (
                    <TextAreaField
                      label="Why customers may use it now"
                      hint={`At least ${SKIP_REASON_MIN} characters. Kept in the audit log with your name.`}
                      required
                      rows={2}
                      maxLength={500}
                      value={skipReason}
                      onChange={(e) => setSkipReason(e.target.value)}
                    />
                  )}
                </>
              )}
            </>
          )
        }
      />

      <ConfirmDialog
        open={override !== null}
        onClose={() => setOverride(null)}
        title={override ? `Override breaker: ${humanize(override.method)}` : ''}
        tone={override?.state === 'forced_open' ? 'danger' : 'primary'}
        confirmLabel="Apply override"
        onConfirm={() => overrideHealth.mutateAsync(override!)}
        effect={
          <>
            <p>{override ? OVERRIDE_EFFECT[override.state] : ''}</p>
            <p className="muted small">This operator action is recorded in the audit log with your user ID.</p>
          </>
        }
      />

      <RotateCredentialsDialog open={rotateOpen} onClose={() => setRotateOpen(false)} connection={c} />
      {settingsOpen && manifest && <SettingsDialog onClose={() => setSettingsOpen(false)} connection={c} schema={manifest.settings_schema} />}
    </>
  );
}

function SettingsDialog({ onClose, connection: c, schema }: { onClose: () => void; connection: Connection; schema: Record<string, unknown> }) {
  const before = settingsToDraft(schema, c.settings ?? {});
  const [values, setValues] = useState<SettingsDraft>(before);
  const missing = missingSettings(schema, values);
  const save = useApiMutation({
    fn: (settings: Record<string, unknown>, key) => connections.update(c.id, { settings }, key),
    invalidate: [['connections']],
    silentError: true,
    successMessage: 'Settings saved.',
    onSuccess: onClose,
  });
  const submit = () => {
    const after = draftToSettings(values);
    // Only what changed; null removes a setting, so the adapter's default applies again.
    const patch: Record<string, unknown> = {};
    for (const k of new Set([...Object.keys(before), ...Object.keys(after)])) {
      if (before[k] !== after[k]) patch[k] = after[k] ?? null;
    }
    if (Object.keys(patch).length === 0) onClose();
    else save.mutate(patch);
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title="Settings"
      busy={save.isPending}
      error={save.error}
      footer={
        <>
          <Button onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button variant="primary" onClick={submit} loading={save.isPending} disabled={missing.length > 0}>
            Save settings
          </Button>
        </>
      }
    >
      <div className="form">
        <p className="muted">New payments use the new settings at once, and the connection check starts again.</p>
        <SettingsFields schema={schema} values={values} onChange={setValues} />
      </div>
    </Dialog>
  );
}

function RotateCredentialsDialog({ open, onClose, connection }: { open: boolean; onClose: () => void; connection: Connection }) {
  const manifests = useQuery({ queryKey: ['adapters'], queryFn: adapters.list, staleTime: 300_000, enabled: open });
  const manifest = manifests.data?.data.find((a) => a.code === connection.adapter.code || a.code === connection.provider);
  const [values, setValues] = useState<Record<string, string>>({});
  const [overlap, setOverlap] = useState('24');
  const [confirming, setConfirming] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const rotate = useApiMutation({
    fn: (v: { creds: Record<string, string>; overlap: number }, key) => connections.rotateCredentials(connection.id, v.creds, v.overlap, key),
    invalidate: [['connections']],
    silentError: true,
    successMessage: 'Credentials rotated.',
  });
  const overlapHours = Number(overlap);
  const overlapValid = /^\d+$/.test(overlap) && overlapHours >= 0 && overlapHours <= 168;
  // A field left blank keeps its value, so one credential can be replaced on its own.
  const ready = Object.values(values).some((v) => v !== '') && !manifest?.credentials.some((f) => credentialProblem(f, values[f.name] ?? ''));

  const close = () => {
    setValues({});
    setConfirming(false);
    setError(null);
    onClose();
  };

  const submit = async () => {
    setError(null);
    try {
      await rotate.mutateAsync({ creds: Object.fromEntries(Object.entries(values).filter(([, v]) => v !== '')), overlap: overlapHours });
      close();
    } catch (e) {
      setError(describeError(e));
    }
  };

  return (
    <Dialog
      open={open}
      onClose={close}
      title={confirming ? 'Confirm credential rotation' : 'Rotate credentials'}
      busy={rotate.isPending}
      footer={
        confirming ? (
          <>
            <Button onClick={() => setConfirming(false)} disabled={rotate.isPending}>
              Back
            </Button>
            <Button variant="danger" onClick={submit} loading={rotate.isPending}>
              Rotate credentials
            </Button>
          </>
        ) : (
          <>
            <Button onClick={close}>Cancel</Button>
            <Button variant="primary" disabled={!manifest || !ready || !overlapValid} onClick={() => setConfirming(true)}>
              Review
            </Button>
          </>
        )
      }
    >
      {!confirming ? (
        <div className="form">
          {manifests.isPending && <Loading label="Loading credential fields…" />}
          {manifests.isError && <ErrorState error={manifests.error} />}
          {manifest && (
            <>
              <p className="muted">Fill in what changes. A blank field keeps its current value.</p>
              <CredentialFields fields={manifest.credentials} values={values} onChange={setValues} keepBlank />
            </>
          )}
          <TextField
            label="Overlap (hours)"
            hint="Old credentials keep verifying inbound provider webhooks for this long (0–168)."
            inputMode="numeric"
            value={overlap}
            onChange={(e) => setOverlap(e.target.value)}
            error={overlapValid ? null : 'Enter a whole number of hours between 0 and 168'}
          />
        </div>
      ) : (
        <div className="confirm__effect">
          <p>
            New API calls from PayMesh to <strong>{connection.provider}</strong> for <strong>{connection.display_name}</strong> will use the new
            credentials immediately. The old credentials remain valid for webhook verification for <strong>{overlapHours} hours</strong>,
            then are deleted.
          </p>
          <p>If the new credentials are wrong, payments on this connection will fail until fixed. Validate afterwards.</p>
          {error && (
            <p className="form-error" role="alert">
              {error}
            </p>
          )}
        </div>
      )}
    </Dialog>
  );
}
