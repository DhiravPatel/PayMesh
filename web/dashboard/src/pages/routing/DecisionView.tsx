import { Link } from 'react-router-dom';
import type { RoutingDecision } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { DescriptionList, Money } from '../../components/Misc';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { useConnections } from '../../lib/queries';

/** Plain-language reasons for hard-filter exclusions (spec 06 §6.4). */
export const EXCLUSION_REASONS: Record<string, string> = {
  environment_mismatch: 'belongs to a different environment',
  connection_disabled: 'connection is disabled',
  method_not_supported: 'does not support this payment method or flow',
  currency_not_supported: 'does not support this currency',
  amount_out_of_range: 'amount is outside the configured limits for this method',
  capability_unverified: 'capability is not verified for live use (experimental not allowed)',
  capability_missing: 'lacks a required capability (manual capture, mandate or save method)',
  token_not_portable: 'saved method token only works on its original connection',
  mandate_bound: 'mandate executions must use the mandate’s connection',
  excluded_by_request: 'excluded by the request (routing.exclude)',
  previously_failed: 'already failed for this payment',
  cap_reached: 'daily/monthly volume cap reached',
  maintenance_window: 'inside a maintenance window',
  breaker_open: 'circuit breaker open (provider unhealthy)',
  forced_open: 'operator forced the breaker open',
};

export function explainExclusion(reason: string): string {
  return EXCLUSION_REASONS[reason] ?? humanize(reason);
}

/** Renders a routing decision record (06 §6.11) — used for payments and simulations. */
export function DecisionView({ decision, currency }: { decision: RoutingDecision; currency?: string }) {
  const conns = useConnections();
  const explanation = Array.isArray(decision.explanation) ? decision.explanation : decision.explanation ? [decision.explanation] : [];
  return (
    <div className="decision">
      <DescriptionList
        items={[
          ['Policy', decision.policy_id ? <Link to={`/routing/${decision.policy_id}`}>{decision.policy_id}</Link> : 'Default'],
          ['Policy version', decision.policy_version ?? '—'],
          ['Matched rule', decision.matched_rule ?? 'No rule matched (fallback)'],
          ['Strategy', humanize(decision.strategy)],
          decision.risk ? ['Risk', <StatusBadge key="r" status={decision.risk.outcome} label={`Risk: ${humanize(decision.risk.outcome)}`} />] : null,
          decision.random_draw !== undefined && decision.random_draw !== null ? ['Random draw (weighted)', decision.random_draw.toFixed(4)] : null,
          decision.evaluated_at ? ['Evaluated at', formatDateTime(decision.evaluated_at)] : null,
          decision.evaluation_ms !== undefined ? ['Evaluation time', `${decision.evaluation_ms} ms`] : null,
        ]}
      />
      {explanation.length > 0 && (
        <ul className="explanation">
          {explanation.map((e, i) => (
            <li key={i}>{e}</li>
          ))}
        </ul>
      )}
      <h3>Candidates (in order)</h3>
      {decision.candidates.length === 0 ? (
        <p>
          <Badge tone="danger">No eligible connection</Badge>
        </p>
      ) : (
        <Table
          caption="Candidate connections"
          captionHidden
          rows={decision.candidates}
          rowKey={(c) => c.connection_id}
          columns={[
            { header: 'Rank', cell: (c) => c.rank, align: 'right' },
            { header: 'Connection', cell: (c) => <Link to={`/providers/${c.connection_id}`}>{conns.name(c.connection_id)}</Link> },
            { header: 'Health', cell: (c) => <StatusBadge status={c.health} /> },
            {
              header: 'Estimated fee',
              align: 'right',
              cell: (c) => (c.estimated_fee === undefined ? '—' : currency ? <Money amount={c.estimated_fee} currency={currency} /> : c.estimated_fee),
            },
          ]}
        />
      )}
      <h3>Excluded</h3>
      {decision.excluded.length === 0 ? (
        <p>No connections were excluded.</p>
      ) : (
        <ul className="exclusions">
          {decision.excluded.map((x) => (
            <li key={`${x.connection_id}-${x.reason}`}>
              <Badge tone="warning">Excluded</Badge> <strong>{conns.name(x.connection_id)}</strong>: {explainExclusion(x.reason)}
              {x.since ? ` (since ${formatDateTime(x.since)})` : ''}
              {x.detail ? ` — ${x.detail}` : ''}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
