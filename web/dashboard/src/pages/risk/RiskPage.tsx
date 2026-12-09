import { useId, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { risk } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { BlocklistEntry, BlocklistName, RiskRules, RiskSimulationResult, SimulationPayment } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Callout, DescriptionList, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { Tabs } from '../../components/Tabs';
import { formatDateTime, humanize } from '../../lib/format';
import { describeCondition, isLeaf } from '../../lib/policy';
import type { StructuralIssue } from '../../lib/policy';
import { useLeaveWarning } from '../../lib/leave';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { DEFAULT_SAMPLE, buildSamplePayment } from '../routing/SimulatePanel';
import type { SampleDraft } from '../routing/SimulatePanel';

const LISTS: { id: BlocklistName; label: string; placeholder: string }[] = [
  { id: 'vpa', label: 'UPI VPAs', placeholder: 'name@bank' },
  { id: 'email_domain', label: 'Email domains', placeholder: 'example.com' },
  { id: 'ip', label: 'IP addresses / CIDR', placeholder: '203.0.113.0/24' },
  { id: 'card_bin', label: 'Card BINs', placeholder: '411111' },
];

/** Structural checks for the risk rules document (06 §6.10). */
export function checkRiskRules(doc: unknown): StructuralIssue[] {
  const issues: StructuralIssue[] = [];
  if (typeof doc !== 'object' || doc === null || Array.isArray(doc)) return [{ path: '$', message: 'must be a JSON object' }];
  const d = doc as Record<string, unknown>;
  if (!Array.isArray(d.rules)) issues.push({ path: '$.rules', message: 'rules must be an array' });
  else
    d.rules.forEach((r, i) => {
      const rule = (r ?? {}) as Record<string, unknown>;
      if (typeof rule.id !== 'string' || !rule.id) issues.push({ path: `$.rules[${i}].id`, message: 'id is required' });
      if (typeof rule.when !== 'object' || rule.when === null) issues.push({ path: `$.rules[${i}].when`, message: 'when condition is required' });
      if (!['allow', 'review', 'block'].includes(rule.action as string)) issues.push({ path: `$.rules[${i}].action`, message: 'action must be allow, review or block' });
    });
  if (d.fail_mode !== undefined && d.fail_mode !== 'open' && d.fail_mode !== 'closed') issues.push({ path: '$.fail_mode', message: 'fail_mode must be "open" or "closed"' });
  return issues;
}

/** Unsaved rules. `doc` is the last version without issues. The page keeps them while another tab is open. */
interface RulesDraft {
  text: string;
  doc: RiskRules;
  issues: StructuralIssue[];
}

function RulesTab({ draft, setDraft }: { draft: RulesDraft | null; setDraft: (d: RulesDraft | null) => void }) {
  const canManage = useCan('routing:manage');
  const q = useQuery({ queryKey: ['risk', 'rules'], queryFn: risk.getRules });
  const jsonId = useId();
  const [confirm, setConfirm] = useState(false);
  const doc = draft?.doc ?? q.data ?? null;
  const text = draft?.text ?? JSON.stringify(q.data, null, 2) ?? '';
  const issues = draft?.issues ?? [];

  const save = useApiMutation({
    fn: (d: RiskRules, key) => risk.putRules(d, key),
    invalidate: [['risk', 'rules']],
    silentError: true,
    successMessage: 'Risk rules saved.',
    onSuccess: () => setDraft(null),
  });

  const onText = (t: string) => {
    if (!doc) return;
    try {
      const parsed: unknown = JSON.parse(t);
      const iss = checkRiskRules(parsed);
      setDraft({ text: t, doc: iss.length ? doc : (parsed as RiskRules), issues: iss });
    } catch (e) {
      setDraft({ text: t, doc, issues: [{ path: '$', message: `Invalid JSON: ${(e as Error).message}` }] });
    }
  };
  const setFromList = (d: RiskRules) => setDraft({ text: JSON.stringify(d, null, 2), doc: d, issues: [] });

  if (q.isPending) return <Loading />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const dirty = doc !== null && JSON.stringify(doc) !== JSON.stringify(q.data);

  return (
    <>
      <div className="policy-editor">
        <section className="policy-editor__pane" aria-label="Rules list">
          <h2>Rules ({doc?.rules.length ?? 0})</h2>
          <SelectField
            label="Fail mode (when the risk engine errors)"
            value={doc?.fail_mode ?? ''}
            hint={doc?.effective_fail_mode ? `Saved rules: ${doc.effective_fail_mode === 'closed' ? 'payments are blocked' : 'payments are allowed'}.` : undefined}
            disabled={issues.length > 0 || !canManage}
            onChange={(e) => doc && setFromList({ ...doc, fail_mode: e.target.value || undefined })}
            options={[
              { value: '', label: 'Use the account setting' },
              { value: 'open', label: 'Open — allow payments' },
              { value: 'closed', label: 'Closed — block payments' },
            ]}
          />
          {(doc?.rules.length ?? 0) === 0 ? (
            <EmptyState title="No risk rules">All payments are allowed unless a provider rejects them.</EmptyState>
          ) : (
            <ol className="rule-list">
              {doc!.rules.map((r, i) => (
                <li key={`${r.id}-${i}`} className="card rule">
                  <div className="rule__header">
                    <strong>{r.id}</strong> <StatusBadge status={r.action} label={humanize(r.action)} />
                    {canManage && (
                      <span className="btn-group">
                        <Button size="sm" disabled={i === 0 || issues.length > 0} aria-label={`Move ${r.id} up`} onClick={() => {
                          const rules = [...doc!.rules];
                          [rules[i - 1], rules[i]] = [rules[i]!, rules[i - 1]!];
                          setFromList({ ...doc!, rules });
                        }}>↑</Button>
                        <Button size="sm" variant="danger" disabled={issues.length > 0} aria-label={`Delete ${r.id}`} onClick={() => setFromList({ ...doc!, rules: doc!.rules.filter((_, j) => j !== i) })}>
                          Delete
                        </Button>
                      </span>
                    )}
                  </div>
                  <p className="small">
                    When {describeCondition(r.when)}
                    {isLeaf(r.when) && r.when.op === 'in_list' ? ' (blocklist)' : ''}
                    {r.reason ? ` · reason: ${r.reason}` : ''}
                  </p>
                </li>
              ))}
            </ol>
          )}
        </section>
        <section className="policy-editor__pane" aria-label="Rules JSON">
          <h2>JSON</h2>
          <label htmlFor={jsonId} className="field__label">
            Risk rules (JSON)
          </label>
          <textarea
            id={jsonId}
            className="input textarea mono-input json-editor"
            rows={24}
            spellCheck={false}
            value={text}
            readOnly={!canManage}
            aria-invalid={issues.length > 0 || undefined}
            onChange={(e) => onText(e.target.value)}
          />
          {issues.length > 0 && (
            <ul className="field__error issue-list" role="alert">
              {issues.map((i, n) => (
                <li key={n}>
                  <code>{i.path}</code>: {i.message}
                </li>
              ))}
            </ul>
          )}
        </section>
      </div>
      {canManage && (
        <div className="form-actions">
          {draft && <Button onClick={() => setDraft(null)}>Discard changes</Button>}
          <Button variant="primary" disabled={!dirty || issues.length > 0} onClick={() => setConfirm(true)}>
            Save rules
          </Button>
        </div>
      )}
      <ConfirmDialog
        open={confirm}
        onClose={() => setConfirm(false)}
        title="Save risk rules"
        tone="primary"
        confirmLabel="Save rules"
        onConfirm={() => save.mutateAsync(doc!)}
        effect={
          <p>
            The {doc?.rules.length ?? 0} rule(s) replace the current rule set and apply to every new payment immediately. Rules with action
            “block” reject matching payments before they reach a provider.
          </p>
        }
      />
    </>
  );
}

function SimulateTab({ rules }: { rules?: RiskRules }) {
  const [s, setS] = useState<SampleDraft>(DEFAULT_SAMPLE);
  const [extra, setExtra] = useState({ email: '', ip: '', vpa: '' });
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<RiskSimulationResult | null>(null);
  const sim = useApiMutation({
    fn: (payment: SimulationPayment, key) => risk.simulate({ payment, ...(rules ? { rules } : {}) }, key),
    onSuccess: (r) => setResult(r),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const p = buildSamplePayment(s);
    if (typeof p === 'string') return setError(p);
    setError(null);
    if (extra.vpa && p.payment_method.type === 'upi') p.payment_method.upi = { ...p.payment_method.upi, vpa: extra.vpa };
    const customer: Record<string, unknown> = {};
    if (extra.email) customer.email = extra.email;
    sim.mutate({ ...p, ...(Object.keys(customer).length ? { customer } : {}), ...(extra.ip ? { ip: extra.ip } : {}) });
  };
  return (
    <form onSubmit={submit} className="form" aria-label="Risk simulation">
      {rules && <p className="muted">Uses your unsaved rules.</p>}
      <div className="grid-3">
        <TextField label={`Amount (${s.currency})`} inputMode="decimal" value={s.amount} onChange={(e) => setS({ ...s, amount: e.target.value })} />
        <SelectField label="Method" value={s.method} onChange={(e) => setS({ ...s, method: e.target.value })} options={['upi', 'card', 'netbanking', 'wallet']} />
        <TextField label="Customer email" type="email" value={extra.email} onChange={(e) => setExtra({ ...extra, email: e.target.value })} />
        <TextField label="IP address" value={extra.ip} onChange={(e) => setExtra({ ...extra, ip: e.target.value })} />
        {s.method === 'upi' && <TextField label="Payer VPA" value={extra.vpa} onChange={(e) => setExtra({ ...extra, vpa: e.target.value })} />}
      </div>
      {error && <p className="form-error" role="alert">{error}</p>}
      <div className="form-actions">
        <Button type="submit" variant="primary" loading={sim.isPending}>
          Simulate
        </Button>
      </div>
      {result && (
        <div aria-live="polite">
          <DescriptionList
            items={[
              ['Outcome', <StatusBadge key="o" status={result.outcome} label={humanize(result.outcome)} />],
              ['Matched rules', result.matched_rules?.join(', ') || 'None'],
              ['Reasons', result.reasons?.join(', ') || '—'],
              result.score !== undefined ? ['Score', String(result.score)] : null,
            ]}
          />
        </div>
      )}
    </form>
  );
}

function BlocklistPanel({ list }: { list: (typeof LISTS)[number] }) {
  const canManage = useCan('routing:manage');
  const q = useCursorList<BlocklistEntry>(['risk', 'blocklist', list.id], (c) => risk.listEntries(list.id, c), { limit: 50 });
  const [value, setValue] = useState('');
  const [note, setNote] = useState('');
  const [removing, setRemoving] = useState<BlocklistEntry | null>(null);
  const add = useApiMutation({
    fn: (body: { value: string; note?: string }, key) => risk.addEntry(list.id, body, key),
    invalidate: [['risk', 'blocklist', list.id]],
    successMessage: 'Entry added.',
    onSuccess: () => {
      setValue('');
      setNote('');
    },
  });
  const remove = useApiMutation({
    fn: (id: string, key) => risk.deleteEntry(list.id, id, key),
    invalidate: [['risk', 'blocklist', list.id]],
    silentError: true,
    successMessage: 'Entry removed.',
  });
  return (
    <>
      {canManage && (
        <form
          className="filters__form filters__form--inline"
          onSubmit={(e) => {
            e.preventDefault();
            if (value.trim()) add.mutate({ value: value.trim(), ...(note.trim() ? { note: note.trim() } : {}) });
          }}
          aria-label={`Add to ${list.label}`}
        >
          <TextField label="Value" placeholder={list.placeholder} value={value} onChange={(e) => setValue(e.target.value)} required />
          <TextField label="Note (optional)" value={note} onChange={(e) => setNote(e.target.value)} />
          <Button type="submit" variant="primary" loading={add.isPending}>
            Add entry
          </Button>
        </form>
      )}
      <QueryState query={q} isEmpty={q.items.length === 0} empty={<EmptyState title={`No ${list.label.toLowerCase()} blocked`} />}>
        <Table
          caption={list.label}
          captionHidden
          rows={q.items}
          rowKey={(e) => e.id}
          columns={[
            { header: 'Value', cell: (e) => <code className="mono">{e.value}</code> },
            { header: 'Note', cell: (e) => e.note ?? '—' },
            { header: 'Added', cell: (e) => formatDateTime(e.created_at) },
            {
              header: <span className="sr-only">Actions</span>,
              cell: (e) =>
                canManage ? (
                  <Button size="sm" variant="danger" onClick={() => setRemoving(e)}>
                    Remove
                  </Button>
                ) : null,
            },
          ]}
        />
        <Pagination page={q.page} hasPrev={q.hasPrev} hasNext={q.hasNext} onPrev={q.prev} onNext={q.next} isFetching={q.isFetching} />
      </QueryState>
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        title="Remove blocklist entry"
        confirmLabel="Remove entry"
        onConfirm={() => remove.mutateAsync(removing!.id)}
        effect={
          <p>
            <code>{removing?.value}</code> is removed from {list.label}. Rules using this list stop matching it for new payments.
          </p>
        }
      />
    </>
  );
}

function BlocklistsTab() {
  const [list, setList] = useState<BlocklistName>('vpa');
  return (
    <Tabs
      label="Blocklists"
      value={list}
      onChange={(v) => setList(v as BlocklistName)}
      items={LISTS.map((l) => ({ id: l.id, label: l.label, content: <BlocklistPanel key={l.id} list={l} /> }))}
    />
  );
}

export default function RiskPage() {
  const [tab, setTab] = useState('rules');
  const [draft, setDraft] = useState<RulesDraft | null>(null);
  useLeaveWarning(draft !== null);
  return (
    <>
      <PageHeader title="Risk" subtitle="Rules evaluated before routing, plus blocklists referenced with the in_list operator." />
      <Callout tone="info">
        Payments sent to review appear in <Link to="/payments?status=requires_review">Payments → Requires review</Link>, where they can be
        approved or rejected.
      </Callout>
      <Tabs
        label="Risk"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'rules', label: 'Rules', content: <RulesTab draft={draft} setDraft={setDraft} /> },
          { id: 'simulate', label: 'Simulate', content: <Section title="Simulate a payment" id="risk-sim"><SimulateTab rules={draft?.doc} /></Section> },
          { id: 'lists', label: 'Blocklists', content: <BlocklistsTab /> },
        ]}
      />
    </>
  );
}
