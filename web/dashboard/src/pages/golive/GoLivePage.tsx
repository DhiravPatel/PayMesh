import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { goLive } from '../../api/endpoints';
import type { GoLiveItem, GoLiveReport, GoLiveStatus } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import type { Tone } from '../../components/Icon';
import { Callout, PageHeader, Section } from '../../components/Misc';
import { QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime } from '../../lib/format';

const GROUPS: { key: GoLiveItem['group']; title: string; note: string }[] = [
  { key: 'providers', title: 'Providers', note: 'Your live provider connections and how payments are routed between them.' },
  { key: 'operations', title: 'Operations', note: 'How your systems and your team hear about what happens.' },
  { key: 'security', title: 'Security', note: 'Who can sign in and which keys can take payments.' },
  { key: 'instance', title: 'This server', note: 'Settings of the PayMesh server itself. They are environment variables: change them where the server runs, then restart it.' },
];

const RESULT: Record<GoLiveStatus, { tone: Tone; label: string }> = {
  pass: { tone: 'success', label: 'Ready' },
  warn: { tone: 'warning', label: 'Worth fixing' },
  fail: { tone: 'danger', label: 'Must fix' },
};

function Result({ status }: { status: GoLiveStatus }) {
  const r = RESULT[status];
  return <Badge tone={r.tone}>{r.label}</Badge>;
}

function Found({ item }: { item: GoLiveItem }) {
  const objects = item.objects?.filter((o) => o.status !== 'pass') ?? [];
  return (
    <>
      <span>{item.message}</span>
      {objects.length > 0 && (
        <ul className="golive__objects">
          {objects.map((o) => (
            <li key={o.id}>
              <strong>{item.fix === '/providers' ? <Link to={`/providers/${o.id}`}>{o.name}</Link> : o.name}</strong>
              {o.detail && <> · {o.detail}</>}
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

function Summary({ report: r }: { report: GoLiveReport }) {
  if (r.status === 'ready')
    return <Callout tone="info">Everything PayMesh can check is ready for real payments. Go through the manual items on the checklist before you launch.</Callout>;
  if (r.status === 'ready_with_warnings')
    return (
      <Callout tone="warning">
        Real payments can work: nothing is blocking them. {r.warnings === 1 ? '1 item is' : `${r.warnings} items are`} still worth fixing before you launch.
      </Callout>
    );
  return (
    <Callout tone="danger">
      Not ready for real payments yet: {r.failed === 1 ? '1 item must' : `${r.failed} items must`} be fixed first
      {r.warnings > 0 && <>, and {r.warnings === 1 ? '1 more is' : `${r.warnings} more are`} worth fixing</>}.
    </Callout>
  );
}

export default function GoLivePage() {
  const q = useQuery({ queryKey: ['go-live'], queryFn: goLive.get });
  const r = q.data;
  return (
    <>
      <PageHeader
        title="Ready to go live?"
        subtitle="PayMesh checks your live setup and this server, and shows what still needs doing before customers pay for real. It always looks at live mode."
        actions={
          <Button variant="secondary" onClick={() => void q.refetch()} disabled={q.isFetching}>
            {q.isFetching ? 'Checking…' : 'Check again'}
          </Button>
        }
      />
      <QueryState query={q} loadingLabel="Checking your live setup…">
        {r && (
          <>
            <Summary report={r} />
            <p className="muted small">
              {r.passed} ready · {r.warnings} worth fixing · {r.failed} must fix · checked {formatDateTime(r.checked_at)}
            </p>
            {GROUPS.map((g) => {
              const items = r.items.filter((i) => i.group === g.key);
              if (items.length === 0) return null;
              return (
                <Section key={g.key} title={g.title}>
                  <p className="muted">{g.note}</p>
                  <Table<GoLiveItem>
                    caption={g.title}
                    captionHidden
                    rows={items}
                    rowKey={(i) => i.id}
                    columns={[
                      { header: 'Check', cell: (i) => i.title },
                      { header: 'Result', cell: (i) => <Result status={i.status} /> },
                      { header: 'What PayMesh found', cell: (i) => <Found item={i} /> },
                      {
                        header: 'Fix',
                        cell: (i) => (i.fix && i.status !== 'pass' ? <Link to={i.fix}>Open</Link> : '—'),
                      },
                    ]}
                  />
                </Section>
              );
            })}
            <Section title="What PayMesh cannot check">
              <p>
                Some things only you can confirm: your provider accounts are approved for live payments, settlement bank accounts are set, your terms,
                privacy and refund pages are published, and the database is backed up.{' '}
                <a href={r.checklist_url} target="_blank" rel="noreferrer">
                  Open the full going-live checklist
                </a>
                .
              </p>
            </Section>
          </>
        )}
      </QueryState>
    </>
  );
}
