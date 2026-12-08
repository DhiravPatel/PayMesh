import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { disputes } from '../../api/endpoints';
import { DeadlineBadge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { Callout, DescriptionList, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading } from '../../components/States';
import { formatDateTime, humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useConnections } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { OPEN_DISPUTE } from './DisputesList';
import { EvidenceForm, EvidenceSummary, providerName } from './EvidenceForm';

export default function DisputeDetail() {
  const { id = '' } = useParams();
  const conns = useConnections();
  const canAnswer = useCan('disputes:answer');
  const [dialog, setDialog] = useState<'accept' | 'answered' | null>(null);
  const q = useQuery({ queryKey: ['disputes', 'detail', id], queryFn: () => disputes.get(id) });
  const accept = useApiMutation({
    fn: (external: boolean, key) => disputes.accept(id, external, key),
    invalidate: [['disputes']],
    silentError: true,
    successMessage: 'Dispute accepted.',
  });
  const answered = useApiMutation({
    fn: (_: void, key) => disputes.submitEvidence(id, { handled_externally: true }, key),
    invalidate: [['disputes']],
    silentError: true,
    successMessage: 'Recorded. Reminders for this dispute stop.',
  });

  if (q.isPending) return <Loading label="Loading dispute…" />;
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const d = q.data;
  const open = OPEN_DISPUTE.has(d.status);
  const provider = providerName(d.provider);
  const sent = !!d.evidence_submitted_at;
  const pending = !!(d.evidence?.submission_pending_since || d.evidence?.accept_pending_since);
  const byHand = !d.answer?.accept; // accepted in the provider's dashboard
  const hasEvidence = !!d.evidence && (d.evidence.file_ids.length > 0 || Object.keys(d.evidence.evidence).length > 0);
  const form = open && !sent && !pending && canAnswer && d.answer?.evidence;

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
          open && !pending && canAnswer && (
            <Button variant="danger" onClick={() => setDialog('accept')}>
              Accept dispute
            </Button>
          )
        }
      />
      {pending && (
        <Callout tone="warning">
          {provider} has not confirmed your answer yet. PayMesh is asking for the dispute’s status; reload this page in a few minutes. If the
          deadline is close, check the provider’s dashboard.
        </Callout>
      )}
      {open && !sent && d.evidence_due_by && (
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
            sent && !pending && [d.evidence?.handled_externally ? 'Answered in the provider’s dashboard' : 'Evidence sent', formatDateTime(d.evidence_submitted_at)],
            ['Created', formatDateTime(d.created_at)],
            ['Updated', formatDateTime(d.updated_at)],
          ]}
        />
      </Section>
      {form && d.answer && (
        <Section title="Contest the dispute" id="dispute-evidence">
          <EvidenceForm key={`${d.id}:${d.status}`} dispute={d} answer={d.answer} />
        </Section>
      )}
      {open && !sent && !pending && d.answer && !d.answer.evidence && (
        <Section title="Contest the dispute" id="dispute-evidence">
          <p>
            PayMesh cannot send evidence to {provider}. Answer in {provider}’s own dashboard before the deadline, with the provider dispute ID
            above. PayMesh shows the result when {provider} reports it.
          </p>
          {canAnswer && (
            <div className="form-actions">
              <Button onClick={() => setDialog('answered')}>I answered it there</Button>
            </div>
          )}
        </Section>
      )}
      {!form && hasEvidence && (
        <Section title={sent ? 'Your evidence' : 'Saved draft (not sent)'} id="dispute-saved">
          <EvidenceSummary dispute={d} />
        </Section>
      )}
      <ConfirmDialog
        open={dialog === 'answered'}
        onClose={() => setDialog(null)}
        title="Answered in the provider’s dashboard"
        tone="primary"
        confirmLabel="Yes, I answered it there"
        onConfirm={() => answered.mutateAsync()}
        effect={<p>PayMesh sends nothing to {provider}. It only records that you answered, and stops the deadline reminders.</p>}
      />
      <ConfirmDialog
        open={dialog === 'accept'}
        onClose={() => setDialog(null)}
        title="Accept dispute"
        confirmLabel={byHand ? 'I accepted it there' : 'Accept and lose dispute'}
        onConfirm={() => accept.mutateAsync(byHand)}
        effect={
          <>
            {byHand && (
              <p>
                PayMesh cannot accept disputes at {provider}. Accept it in {provider}’s dashboard first, then record it here.
              </p>
            )}
            <p>
              You concede the dispute. The customer keeps the disputed <strong>{formatMoney(d.amount, d.currency)}</strong>, any dispute fee stays with you, and
              you can no longer submit evidence. This cannot be undone.
            </p>
          </>
        }
      />
    </>
  );
}
