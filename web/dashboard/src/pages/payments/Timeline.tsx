import type { PaymentAttempt, TimelineEntry } from '../../api/types';
import { JsonViewer } from '../../components/Misc';
import { formatTimeMs, humanize } from '../../lib/format';
import { explainExclusion } from '../routing/DecisionView';

/** Plain-language failover decisions (spec 06 §6.9.3). Keys are decision codes in entry.details. */
const FAILOVER_DECISIONS: Record<string, string> = {
  NO_FAILOVER: 'Failover not performed',
  WAIT_AND_RESOLVE:
    'Failover not allowed: an earlier attempt’s outcome is unknown, so PayMesh is asking the provider what happened before trying anywhere else (rule 06 §6.9.3 step 2)',
  WAIT: 'Waiting: the customer or provider is still working on this attempt',
  RETRY_SAME_OPERATION: 'Retrying the same request on the same provider with the same provider idempotency key',
  FAILOVER: 'Failing over to the next eligible connection',
};

/** Plain-language explanations of attempt.failover_reason / failover details. */
const FAILOVER_REASONS: Record<string, string> = {
  previous_attempt_definitive_failure_before_processing:
    'the previous attempt failed definitively before the provider processed it, so a new attempt on another connection was safe',
  previous_attempt_not_reached:
    'the previous attempt never reached the provider, so no money could have moved',
  provider_unavailable: 'the provider was unavailable before processing',
  provider_rate_limited: 'the provider rate-limited the request (nothing was processed)',
  outcome_unknown: 'an earlier attempt’s outcome is unknown — PayMesh never fails over while money might have moved',
  code_not_eligible: 'the failure code is not in the policy’s failover.on_codes list',
  customer_reached: 'the customer had already been shown a payment step and no interactive session was open',
  max_attempts_reached: 'the policy’s max_attempts limit was reached',
  no_eligible_connection: 'no other eligible connection was available',
  declined: 'the customer’s bank declined the payment; declines are not retried elsewhere by default',
};

export function explainFailover(entry: TimelineEntry): string | null {
  const d = entry.details ?? {};
  const decision = typeof d.decision === 'string' ? d.decision : null;
  const reason = typeof d.reason === 'string' ? d.reason : typeof d.failover_reason === 'string' ? d.failover_reason : null;
  if (!decision && !reason) return null;
  const head = decision ? (FAILOVER_DECISIONS[decision] ?? humanize(decision)) : 'Failover';
  const why = reason ? (FAILOVER_REASONS[reason] ?? explainExclusion(reason)) : null;
  return why ? `${head}: ${why}.` : `${head}.`;
}

export function explainFailoverReason(reason?: string): string | null {
  if (!reason) return null;
  return FAILOVER_REASONS[reason] ?? humanize(reason);
}

const KIND_LABEL: Record<string, string> = {
  routing: 'Routing',
  attempt: 'Attempt',
  observation: 'Observation',
  failover: 'Failover',
  inquiry: 'Inquiry',
  event: 'Event',
  webhook_delivery: 'Webhook',
  inbound_webhook: 'Inbound',
  refund: 'Refund',
};

function kindLabel(entry: TimelineEntry, attempts: PaymentAttempt[]): string {
  const base = KIND_LABEL[entry.kind] ?? humanize(entry.kind);
  if (entry.attempt_id && (entry.kind === 'attempt' || entry.kind === 'observation' || entry.kind === 'inquiry')) {
    const a = attempts.find((x) => x.id === entry.attempt_id);
    if (a) return `${entry.kind === 'attempt' ? 'Attempt' : base} ${a.sequence} · ${a.provider}`;
  }
  return base;
}

/**
 * Attempt timeline (spec 14.2): one line per entry with millisecond timestamps, a kind label,
 * the plain-language message, and the raw (redacted) details on demand.
 */
export function AttemptTimeline({ entries, attempts }: { entries: TimelineEntry[]; attempts: PaymentAttempt[] }) {
  const sorted = [...entries].sort((a, b) => a.at.localeCompare(b.at));
  return (
    <ol className="timeline" aria-label="Attempt timeline">
      {sorted.map((e, i) => {
        const failover = e.kind === 'failover' ? explainFailover(e) : null;
        const hasDetails = e.details && Object.keys(e.details).length > 0;
        return (
          <li key={`${e.at}-${i}`} className={`timeline__item timeline__item--${e.kind}`}>
            <time dateTime={e.at} className="timeline__time mono" title={e.at}>
              {formatTimeMs(e.at)}
            </time>
            <span className="timeline__kind">{kindLabel(e, attempts)}</span>
            <div className="timeline__msg">
              <span>{e.message}</span>
              {failover && failover !== e.message && <p className="timeline__explain">{failover}</p>}
              {hasDetails && <JsonViewer value={e.details} label="Raw details (redacted)" collapsed />}
            </div>
          </li>
        );
      })}
    </ol>
  );
}
