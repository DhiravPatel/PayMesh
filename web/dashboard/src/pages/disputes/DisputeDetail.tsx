import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { disputes } from '../../api/endpoints';
import { DeadlineBadge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { TextAreaField } from '../../components/Field';
import { Callout, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading } from '../../components/States';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useApiMutation } from '../../lib/useApiMutation';
import { useConnections } from '../../lib/queries';
import { OPEN_DISPUTE } from './DisputesList';

export default function DisputeDetail() {
  const { id = '' } = useParams();
  const conns = useConnections();
  const [text, setText] = useState('');
  const [confirmAccept, setConfirmAccept] = useState(false);
  const q = useQuery({ queryKey: ['disputes', 'detail', id], queryFn: () => disputes.get(id) });
  const evidence = useApiMutation({
    fn: (body: { text: string }, key) => disputes.submitEvidence(id, { text: body.text, submit: true }, key),
    invalidate: [['disputes']],
    successMessage: 'Evidence submitted to the provider.',
    onSuccess: () => setText(''),
  });
  const accept = useApiMutation({
    fn: (_: void, key) => disputes.accept(id, key),
    invalidate: [['disputes']],
    silentError: true,
    successMessage: 'Dispute accepted.',
  });

  if (q.isPending) return <Loading label="Loading dispute…" />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const d = q.data;
  const open = OPEN_DISPUTE.has(d.status);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (text.trim()) evidence.mutate({ text: text.trim() });
  };

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/disputes', label: 'Disputes' }}
        title={
          <>
            <Money amount={d.amount} currency={d.currency} /> <StatusBadge status={d.status} />
          </>
        }
        subtitle={<Mono>{d.id}</Mono>}
        actions={
          open && (
            <Button variant="danger" onClick={() => setConfirmAccept(true)}>
              Accept dispute
            </Button>
          )
        }
      />
      {open && d.evidence_due_by && (
        <Callout tone="warning">
          <DeadlineBadge dueBy={d.evidence_due_by} /> Evidence must reach the provider by {formatDateTime(d.evidence_due_by)}.
        </Callout>
      )}
      <Section title="Dispute" id="dispute-summary">
        <DescriptionList
          items={[
            ['Payment', <Link key="p" to={`/payments/${d.payment_id}`} className="mono">{d.payment_id}</Link>],
            ['Attempt', <Mono key="a">{d.attempt_id}</Mono>],
            ['Connection', <Link key="c" to={`/providers/${d.connection_id}`}>{conns.name(d.connection_id)}</Link>],
            ['Provider dispute ID', d.provider_dispute_id],
            ['Reason', humanize(d.reason)],
            ['Network reason code', d.network_reason_code ?? '—'],
            ['Evidence due by', formatDateTime(d.evidence_due_by)],
            ['Created', formatDateTime(d.created_at)],
            ['Updated', formatDateTime(d.updated_at)],
          ]}
        />
      </Section>
      {open && (
        <Section title="Submit evidence" id="dispute-evidence">
          <form onSubmit={submit} className="form">
            <TextAreaField
              label="Evidence (text)"
              hint="Describe delivery, customer communication, refund policy, etc. It is forwarded to the provider where an evidence API exists."
              rows={8}
              maxLength={20000}
              value={text}
              onChange={(e) => setText(e.target.value)}
              required
            />
            <div className="form-actions">
              <Button type="submit" variant="primary" loading={evidence.isPending} disabled={!text.trim()}>
                Submit evidence
              </Button>
            </div>
          </form>
        </Section>
      )}
      <ConfirmDialog
        open={confirmAccept}
        onClose={() => setConfirmAccept(false)}
        title="Accept dispute"
        confirmLabel="Accept and lose dispute"
        onConfirm={() => accept.mutateAsync()}
        effect={
          <p>
            You concede the dispute. The provider keeps the debited <strong>{formatMoney(d.amount, d.currency)}</strong> (plus any
            dispute fee) and you can no longer submit evidence. This cannot be undone.
          </p>
        }
      />
    </>
  );
}
