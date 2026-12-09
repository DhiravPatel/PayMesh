import { useCallback, useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useNavigate, useParams } from 'react-router-dom';
import { routing } from '../../api/endpoints';
import type { PolicyDocument, RoutingPolicy, ValidationResult } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { Callout, Mono, PageHeader, Section } from '../../components/Misc';
import { useReauth } from '../../components/Reauth';
import { EmptyState, ErrorState, Loading } from '../../components/States';
import { Table } from '../../components/Table';
import { Tabs } from '../../components/Tabs';
import { formatDateTime } from '../../lib/format';
import { useLeaveWarning } from '../../lib/leave';
import { useCan } from '../../lib/permissions';
import { emptyPolicy, samePolicy } from '../../lib/policy';
import { useConnections } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { PolicyEditor } from './PolicyEditor';
import { SimulatePanel } from './SimulatePanel';

export default function PolicyEditorPage() {
  const { id } = useParams();
  const isNew = !id;
  const q = useQuery({ queryKey: ['routing', 'policy', id], queryFn: () => routing.get(id!), enabled: !isNew });
  if (!isNew && q.isPending) return <Loading label="Loading policy…" />;
  if (!isNew && !q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  return <EditorBody key={id ?? 'new'} policy={isNew ? null : q.data!} />;
}

function EditorBody({ policy }: { policy: RoutingPolicy | null }) {
  const navigate = useNavigate();
  const { environment } = useSession();
  const reauth = useReauth();
  const canManage = useCan('routing:manage');
  const canDangerous = useCan('tenant:dangerous');
  const conns = useConnections();
  // The draft the edits started from. It follows the server only while there are no edits.
  const [saved, setSaved] = useState<PolicyDocument>(() => policy?.draft ?? emptyPolicy());
  const [base, setBase] = useState(policy?.draft_version);
  const [doc, setDoc] = useState<PolicyDocument>(saved);
  const [jsonValid, setJsonValid] = useState(true);
  const [tab, setTab] = useState('editor');
  const [validation, setValidation] = useState<ValidationResult | null>(null);
  const [confirmActivate, setConfirmActivate] = useState(false);
  const [rollbackTo, setRollbackTo] = useState<number | null>(null);
  const dirty = !samePolicy(doc, saved);

  useLeaveWarning(dirty);

  const draft = policy?.draft;
  const draftVersion = policy?.draft_version;
  useEffect(() => {
    if (!draft || (dirty && !samePolicy(draft, saved))) return;
    setBase(draftVersion);
    if (samePolicy(draft, saved)) return;
    setSaved(draft);
    setDoc(draft);
  }, [draft, draftVersion, dirty, saved]);

  const onValidity = useCallback((v: boolean) => setJsonValid(v), []);

  const versions = useQuery({
    queryKey: ['routing', 'versions', policy?.id],
    queryFn: () => routing.versions(policy!.id),
    enabled: Boolean(policy) && tab === 'versions',
  });

  const save = useApiMutation({
    fn: (d: PolicyDocument, key) => (policy ? routing.saveDraft(policy.id, d, base, key) : routing.create(d, key)),
    invalidate: [['routing']],
    successMessage: 'Draft saved.',
    onSuccess: (p, d) => {
      setSaved(d);
      setBase(p.draft_version);
      if (!policy) navigate(`/routing/${p.id}`, { replace: true });
    },
  });
  const validate = useApiMutation({
    fn: (d: PolicyDocument, key) => routing.validate(policy!.id, d, key),
    onSuccess: (r) => setValidation(r),
  });
  const activate = useApiMutation({
    fn: (d: PolicyDocument, key) => routing.activate(policy!.id, d, base, key),
    invalidate: [['routing']],
    silentError: true,
    successMessage: (p: RoutingPolicy) => `Version ${p.active_version ?? ''} is now active.`,
  });
  const rollback = useApiMutation({
    fn: (v: number, key) => routing.rollback(policy!.id, v, key),
    invalidate: [['routing']],
    silentError: true,
    successMessage: (_p, v) => `Rolled back to version ${v}.`,
  });

  const doActivate = async () => {
    // Live routing activation always requires a fresh re-authentication (spec 09 §9.4, 14.4).
    if (environment === 'live') {
      const ok = await reauth();
      if (!ok) throw new Error('Re-authentication was cancelled; the policy was not activated.');
    }
    await activate.mutateAsync(saved);
  };

  const nextVersion = (policy?.versions.reduce((m, v) => Math.max(m, v.version), 0) ?? 0) + 1;

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/routing', label: 'Routing' }}
        title={policy ? policy.name : 'New routing policy'}
        subtitle={
          policy ? (
            <>
              <Mono>{policy.id}</Mono> ·{' '}
              {policy.active_version ? <Badge tone="success">Active version {policy.active_version}</Badge> : <Badge tone="neutral">Not active</Badge>}
              {dirty && (
                <>
                  {' '}
                  · <Badge tone="warning">Unsaved changes</Badge>
                </>
              )}
            </>
          ) : (
            'Draft — save to validate and activate'
          )
        }
        actions={
          canManage && (
            <>
              <Button onClick={() => save.mutate(doc)} loading={save.isPending} disabled={!jsonValid || (!dirty && Boolean(policy))}>
                {policy ? 'Save draft' : 'Create policy'}
              </Button>
              {policy && (
                <Button onClick={() => validate.mutate(doc)} loading={validate.isPending} disabled={!jsonValid}>
                  Validate
                </Button>
              )}
              {policy && (
                <Button
                  variant="primary"
                  onClick={() => setConfirmActivate(true)}
                  disabled={dirty || !jsonValid}
                  title={dirty ? 'Save the draft before activating' : undefined}
                >
                  Activate
                </Button>
              )}
            </>
          )
        }
      />
      {!canManage && <Callout tone="info">Your role can view but not change routing policies in {environment} mode.</Callout>}

      {validation && (
        <Section title="Validation result" id="policy-validation">
          {validation.valid ? (
            <p>
              <Badge tone="success">Valid</Badge> The policy can be activated.
            </p>
          ) : (
            <>
              <p>
                <Badge tone="danger">{validation.issues.length} issue(s)</Badge>
              </p>
              <ul className="issue-list">
                {validation.issues.map((i, n) => (
                  <li key={n}>
                    <code>{i.path}</code> — {i.message} <span className="muted">({i.code})</span>
                  </li>
                ))}
              </ul>
            </>
          )}
        </Section>
      )}

      <Tabs
        label="Policy"
        value={tab}
        onChange={setTab}
        items={[
          {
            id: 'editor',
            label: 'Editor',
            content: <PolicyEditor value={doc} onChange={setDoc} connections={conns.options} onJsonValidityChange={onValidity} />,
          },
          {
            id: 'simulate',
            label: 'Simulate',
            content: (
              <>
                <p className="muted">Simulates the current editor contents{dirty ? ' (including unsaved changes)' : ''} against live health and configuration. Nothing is created.</p>
                {jsonValid ? <SimulatePanel document={doc} policyId={policy?.id} /> : <Callout tone="warning">Fix the JSON errors before simulating.</Callout>}
              </>
            ),
          },
          ...(policy
            ? [
                {
                  id: 'versions',
                  label: 'Version history',
                  content: versions.isPending ? (
                    <Loading />
                  ) : versions.isError ? (
                    <ErrorState error={versions.error} onRetry={() => void versions.refetch()} />
                  ) : (versions.data?.data.length ?? 0) === 0 ? (
                    <EmptyState title="No versions yet">Activating the policy creates version 1.</EmptyState>
                  ) : (
                    <Table
                      caption="Policy versions"
                      captionHidden
                      rows={[...(versions.data?.data ?? [])].sort((a, b) => b.version - a.version)}
                      rowKey={(v) => String(v.version)}
                      columns={[
                        {
                          header: 'Version',
                          cell: (v) => (
                            <>
                              v{v.version} {v.version === policy.active_version && <Badge tone="success">Active</Badge>}
                            </>
                          ),
                        },
                        { header: 'Created by', cell: (v) => v.created_by },
                        { header: 'Created', cell: (v) => formatDateTime(v.created_at) },
                        { header: 'SHA-256', cell: (v) => <Mono>{v.document_sha256.slice(0, 16)}…</Mono>, priority: 'low' },
                        {
                          header: <span className="sr-only">Actions</span>,
                          cell: (v) =>
                            canManage && v.version !== policy.active_version ? (
                              <Button size="sm" onClick={() => setRollbackTo(v.version)}>
                                Roll back to v{v.version}
                              </Button>
                            ) : null,
                        },
                      ]}
                    />
                  ),
                },
              ]
            : []),
        ]}
      />

      <ConfirmDialog
        open={confirmActivate}
        onClose={() => setConfirmActivate(false)}
        title={`Activate routing policy${environment === 'live' ? ' (LIVE)' : ''}`}
        tone={environment === 'live' ? 'danger' : 'primary'}
        confirmLabel={environment === 'live' ? 'Re-authenticate and activate' : 'Activate'}
        onConfirm={doActivate}
        effect={
          <>
            <p>
              The saved draft of <strong>{policy?.name}</strong> becomes immutable <strong>version {nextVersion}</strong> and routes every new{' '}
              <strong>{environment}</strong> payment from now on. Payments already in flight keep the version they were routed with.
            </p>
            {environment === 'live' && <Callout tone="warning">This changes where real customer payments are sent. You will be asked to confirm your password.</Callout>}
            {saved.defaults?.failover?.allow_parallel_on_unknown && (
              <Callout tone="danger">
                This version allows a second attempt while the first one&apos;s outcome is unknown. Customers may be charged twice and refunded. Payments
                use it only with manual capture or when duplicate auto-refund is on for this account.{' '}
                {canDangerous
                  ? 'Turning it on is recorded in the audit log.'
                  : 'Only the account owner can turn it on; activation is refused unless the active version already allows it.'}
              </Callout>
            )}
            {!validation?.valid && <p className="muted">Tip: run Validate first to catch issues; activation re-validates and rejects invalid policies.</p>}
          </>
        }
      />
      <ConfirmDialog
        open={rollbackTo !== null}
        onClose={() => setRollbackTo(null)}
        title={`Roll back to version ${rollbackTo ?? ''}`}
        confirmLabel={`Roll back to v${rollbackTo ?? ''}`}
        onConfirm={async () => {
          if (environment === 'live') {
            const ok = await reauth();
            if (!ok) throw new Error('Re-authentication was cancelled; nothing changed.');
          }
          await rollback.mutateAsync(rollbackTo!);
        }}
        effect={
          <p>
            Version <strong>{rollbackTo}</strong> becomes the active version for all new <strong>{environment}</strong> payments, replacing version{' '}
            {policy?.active_version ?? '—'}. The current draft is not changed.
          </p>
        }
      />
    </>
  );
}
