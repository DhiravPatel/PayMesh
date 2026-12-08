import type { ReactNode } from 'react';
import { StatusIcon } from './Icon';
import type { Tone } from './Icon';
import { daysUntil, humanize } from '../lib/format';

export function Badge({ tone = 'neutral', children, title }: { tone?: Tone; children: ReactNode; title?: string }) {
  return (
    <span className={`badge badge--${tone}`} title={title}>
      <StatusIcon tone={tone} />
      <span>{children}</span>
    </span>
  );
}

const STATUS_TONES: Record<string, Tone> = {
  // success
  succeeded: 'success', paid: 'success', active: 'success', completed: 'success', complete: 'success', matched: 'success',
  passed: 'success', closed: 'success', won: 'success', valid: 'success', production_verified: 'success', forced_closed: 'success',
  // danger
  failed: 'danger', dead: 'danger', open: 'danger', forced_open: 'danger', lost: 'danger', revoked: 'danger',
  unpaid: 'danger', disabled: 'danger', invalid: 'danger', block: 'danger', deprecated: 'danger',
  // warning
  requires_review: 'warning', requires_customer_action: 'warning', processing: 'warning', unknown: 'warning',
  past_due: 'warning', retrying: 'warning', incomplete: 'warning', pending: 'warning', half_open: 'warning', degraded: 'warning', needs_response: 'warning', paused: 'warning',
  warning_needs_response: 'warning', running: 'warning', queued: 'warning', review: 'warning',
  disabled_for_new_payments: 'warning', experimental: 'warning', pending_confirmation: 'warning',
  request_sent: 'warning', requires_action: 'warning', expiring: 'warning', expired: 'neutral', cancelled: 'neutral', void: 'neutral',
  // info
  authorized: 'info', created: 'info', under_review: 'info', initialized: 'info', sandbox_verified: 'info',
  test_account_verified: 'info', allow: 'success', accepted: 'neutral', planned: 'neutral', warning_closed: 'neutral',
};

/** Status with icon + text; tone derived from the value (unknown values render neutral). */
export function StatusBadge({ status, label }: { status?: string | null; label?: string }) {
  if (!status) return <span>—</span>;
  return <Badge tone={STATUS_TONES[status] ?? 'neutral'}>{label ?? humanize(status)}</Badge>;
}

/** Maturity of an adapter capability (spec 05): text + icon. */
export function MaturityBadge({ maturity }: { maturity?: string }) {
  return <StatusBadge status={maturity ?? 'unknown'} />;
}

/** Dispute deadline badge with the 7/3/1-day thresholds from spec 14.3.3. */
export function DeadlineBadge({ dueBy, now }: { dueBy?: string; now?: Date }) {
  if (!dueBy) return <span>—</span>;
  const d = daysUntil(dueBy, now);
  if (d < 0) return <Badge tone="danger">Deadline passed</Badge>;
  if (d < 1) return <Badge tone="danger">Due within 1 day</Badge>;
  if (d < 3) return <Badge tone="danger">Due in {d} day{d === 1 ? '' : 's'}</Badge>;
  if (d < 7) return <Badge tone="warning">Due in {d} days</Badge>;
  return <Badge tone="neutral">Due in {d} days</Badge>;
}

export function UncertainBadge() {
  return (
    <Badge tone="warning" title="PayMesh cannot yet determine the provider outcome; it is resolving it by status inquiry.">
      Outcome uncertain
    </Badge>
  );
}
