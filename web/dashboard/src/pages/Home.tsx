import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { alerts as alertsApi, analytics, payments } from '../api/endpoints';
import { Badge } from '../components/Badge';
import { BarChart } from '../components/BarChart';
import { FirstPayment } from '../components/FirstPayment';
import { Glyph } from '../components/Icon';
import type { GlyphName } from '../components/Icon';
import { Callout, PageHeader, Section } from '../components/Misc';
import { EmptyState, Loading, QueryState } from '../components/States';
import { Table } from '../components/Table';
import { formatCount, formatDateTime, formatPercent, humanize } from '../lib/format';
import { formatMoney } from '../lib/money';
import { useConnections, useTenant } from '../lib/queries';
import { useSession } from '../lib/session';

function Metric({
  label,
  value,
  icon,
  tone,
  to,
  note,
}: {
  label: string;
  value: string;
  icon: GlyphName;
  tone?: 'danger' | 'warning' | 'success';
  to?: string;
  note?: string;
}) {
  const body = (
    <>
      <span className="metric__label">{label}</span>
      <span className="metric__value">{value}</span>
      <span className="metric__icon">
        <Glyph name={icon} size={20} />
      </span>
      <span className="metric__foot">
        {tone ? (
          <Badge tone={tone}>{tone === 'success' ? 'OK' : tone === 'warning' ? 'Needs attention' : 'Action required'}</Badge>
        ) : (
          <span>{note}</span>
        )}
        {to && (
          <span className="metric__more">
            View <Glyph name="arrow" size={14} />
          </span>
        )}
      </span>
    </>
  );
  return (
    <div className={`metric${tone ? ` metric--${tone}` : ''}`}>
      {to ? (
        <Link to={to} className="metric__link">
          {body}
        </Link>
      ) : (
        <div className="metric__body">{body}</div>
      )}
    </div>
  );
}

/** Payments created per hour over the last 24 hours (the server's default window for hourly series). */
function PaymentsTrend() {
  const q = useQuery({
    queryKey: ['analytics', 'timeseries', 'home', 'volume', 'hour'],
    queryFn: () => analytics.timeseries({ metric: 'volume', interval: 'hour' }),
    refetchInterval: 60_000,
  });
  if (q.isPending) return <Loading label="Loading trend…" />;
  // The figures above already answer "how is today going"; the trend is an extra, so it fails quietly.
  if (!q.data) return <p className="muted">The hourly trend is not available right now.</p>;
  const points = q.data.points;
  const total = points.reduce((sum, p) => sum + p.value, 0);
  return (
    <>
      <p className="chart__summary">
        <span className="chart__total">{formatCount(total)}</span>
        <span className="muted">payments created · hourly, PayMesh records</span>
      </p>
      <BarChart
        title="Payments created per hour, last 24 hours"
        points={points}
        formatValue={formatCount}
        formatTime={(t) => new Date(t).toLocaleString(undefined, { month: 'short', day: '2-digit', hour: 'numeric' })}
        formatTick={(t) => new Date(t).toLocaleTimeString(undefined, { hour: 'numeric' })}
      />
    </>
  );
}

export default function Home() {
  const { environment } = useSession();
  const q = useQuery({ queryKey: ['analytics', 'overview'], queryFn: analytics.overview, refetchInterval: 60_000 });
  const open = useQuery({ queryKey: ['alerts', 'open'], queryFn: () => alertsApi.list({ status: 'open', limit: 4 }), refetchInterval: 60_000 });
  const conns = useConnections();
  const tenant = useTenant();
  const o = q.data;
  // A new account has nothing to look at yet: say how to make the first payment.
  const any = useQuery({
    queryKey: ['payments', 'any'],
    queryFn: () => payments.list({ limit: 1 }),
    enabled: environment === 'test' && o?.today.payments === 0,
  });
  const currency = o?.today.currency ?? tenant.data?.default_currency;
  const disabledEndpoints = o?.webhook_health.disabled_endpoints ?? 0;

  return (
    <>
      <PageHeader title="Home" subtitle={`Today at a glance (${environment} mode) · PayMesh records, not bank settlement`} />
      <QueryState query={q}>
        {o && (
          <>
            {open.isError && !open.data && <Callout tone="warning">Open alerts could not be loaded. Check the <Link to="/alerts">Alerts page</Link>.</Callout>}
            {open.data && open.data.data.length > 0 && (
              <Callout tone={open.data.data.some((a) => a.severity === 'critical') ? 'danger' : 'warning'}>
                <p>
                  <strong>Open alerts</strong>
                </p>
                <ul>
                  {open.data.data.slice(0, 3).map((a) => (
                    <li key={a.id}>{a.summary}</li>
                  ))}
                </ul>
                <p>
                  <Link to="/alerts">See all alerts</Link>
                </p>
              </Callout>
            )}
            {disabledEndpoints > 0 && (
              // 07 §7.2.3: the owner is told in the dashboard when PayMesh disables an endpoint.
              <Callout tone="danger">
                <p>
                  <strong>
                    {disabledEndpoints === 1
                      ? '1 webhook endpoint was disabled automatically.'
                      : `${formatCount(disabledEndpoints)} webhook endpoints were disabled automatically.`}
                  </strong>{' '}
                  PayMesh stopped sending events after no delivery succeeded for the auto-disable period, and moved undelivered
                  events to the dead-letter queue. Fix the endpoint, re-enable it, then redeliver the dead-lettered events.
                </p>
                <p>
                  <Link to="/webhooks">Review webhook endpoints</Link>
                </p>
              </Callout>
            )}
            {any.data?.data.length === 0 && (
              <Section title="Make your first payment" id="home-first-payment">
                <FirstPayment />
              </Section>
            )}
            <div className="metrics" role="list" aria-label="Key metrics">
              <div role="listitem">
                <Metric label="Payments today" icon="payments" note="Created since midnight" value={formatCount(o.today.payments)} />
              </div>
              <div role="listitem">
                <Metric
                  label="Volume succeeded today"
                  icon="volume"
                  note="Captured on succeeded payments"
                  value={currency ? formatMoney(o.today.amount_succeeded, currency) : formatCount(o.today.amount_succeeded)}
                />
              </div>
              <div role="listitem">
                <Metric label="Payment success rate" icon="rate" note="Of payments that have ended" value={o.today.payments === 0 ? '—' : formatPercent(o.today.success_rate)} />
              </div>
              <div role="listitem">
                <Metric
                  label="Unknown outcomes"
                  icon="question"
                  value={formatCount(o.unknown_outcomes)}
                  tone={o.unknown_outcomes > 0 ? 'warning' : 'success'}
                  to="/payments?outcome_uncertain=true"
                />
              </div>
              <div role="listitem">
                <Metric
                  label="Open breakers"
                  icon="breaker"
                  value={formatCount(o.breakers_open.length)}
                  tone={o.breakers_open.length > 0 ? 'danger' : 'success'}
                  to="/providers"
                />
              </div>
              <div role="listitem">
                <Metric
                  label="Reconciliation discrepancies"
                  icon="reconciliation"
                  value={formatCount(o.reconciliation_discrepancies)}
                  tone={o.reconciliation_discrepancies > 0 ? 'warning' : 'success'}
                  to="/reconciliation"
                />
              </div>
            </div>

            <div className="home-grid">
              <Section title="Payments in the last 24 hours" id="home-trend" actions={<Link to="/analytics">Open analytics</Link>}>
                <PaymentsTrend />
              </Section>

              <Section title="Success rate by method" id="home-by-method">
                {o.by_method.length === 0 ? (
                  <EmptyState title="No payments yet today" />
                ) : (
                  <Table
                    caption="Success rate by payment method, today"
                    captionHidden
                    rows={o.by_method}
                    rowKey={(r) => r.method}
                    columns={[
                      { header: 'Method', cell: (r) => humanize(r.method) },
                      {
                        header: 'Success rate',
                        align: 'right',
                        cell: (r) => (
                          <span className="meter">
                            <span className="meter__track" aria-hidden="true">
                              <span className="meter__fill" style={{ width: `${Math.max(0, Math.min(1, r.success_rate)) * 100}%` }} />
                            </span>
                            <span>{formatPercent(r.success_rate)}</span>
                          </span>
                        ),
                      },
                      { header: 'Payments (n)', align: 'right', cell: (r) => formatCount(r.n) },
                    ]}
                  />
                )}
              </Section>
            </div>

            <div className="grid-2">
              <Section title="Open incidents (breakers open)" id="home-breakers">
                {o.breakers_open.length === 0 ? (
                  <p>
                    <Badge tone="success">No open breakers</Badge>
                  </p>
                ) : (
                  <Table
                    caption="Connections with an open circuit breaker"
                    captionHidden
                    rows={o.breakers_open}
                    rowKey={(r) => `${r.connection_id}-${r.method}`}
                    columns={[
                      {
                        header: 'Connection',
                        cell: (r) => <Link to={`/providers/${r.connection_id}`}>{conns.name(r.connection_id)}</Link>,
                      },
                      { header: 'Method', cell: (r) => humanize(r.method) },
                      { header: 'State', cell: () => <Badge tone="danger">Breaker open</Badge> },
                      { header: 'Since', cell: (r) => formatDateTime(r.since) },
                    ]}
                  />
                )}
              </Section>

              <Section title="Webhook delivery health" id="home-webhooks">
                <dl className="dl">
                  <div className="dl__row">
                    <dt>Pending deliveries</dt>
                    <dd>{formatCount(o.webhook_health.pending)}</dd>
                  </div>
                  <div className="dl__row">
                    <dt>Failed in last 24 h</dt>
                    <dd>
                      {formatCount(o.webhook_health.failed_24h)}{' '}
                      {o.webhook_health.failed_24h > 0 && <Badge tone="warning">Check endpoints</Badge>}
                    </dd>
                  </div>
                  <div className="dl__row">
                    <dt>Dead-letter queue</dt>
                    <dd>
                      {formatCount(o.webhook_health.dlq)}{' '}
                      {o.webhook_health.dlq > 0 ? <Badge tone="danger">Redeliver needed</Badge> : <Badge tone="success">Empty</Badge>}
                    </dd>
                  </div>
                  <div className="dl__row">
                    <dt>Disabled endpoints</dt>
                    <dd>
                      {formatCount(disabledEndpoints)}{' '}
                      {disabledEndpoints > 0 ? <Badge tone="danger">Re-enable needed</Badge> : <Badge tone="success">None</Badge>}
                    </dd>
                  </div>
                </dl>
                <p>
                  <Link to="/webhooks">Manage webhooks</Link>
                </p>
              </Section>
            </div>
          </>
        )}
      </QueryState>
    </>
  );
}
