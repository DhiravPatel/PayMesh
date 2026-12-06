import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useSearchParams } from 'react-router-dom';
import { routing } from '../../api/endpoints';
import type { RoutingDecision } from '../../api/types';
import { Button } from '../../components/Button';
import { TextField } from '../../components/Field';
import { PageHeader, Section } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { useApiMutation } from '../../lib/useApiMutation';
import { DecisionView } from './DecisionView';

export default function DecisionLog() {
  const [params, setParams] = useSearchParams();
  const paymentId = params.get('payment_id') ?? '';
  const [input, setInput] = useState(paymentId);
  const [replays, setReplays] = useState<Record<string, RoutingDecision>>({});
  const q = useQuery({
    queryKey: ['routing', 'decisions', paymentId],
    queryFn: () => routing.decisions(paymentId),
    enabled: Boolean(paymentId),
  });
  const replay = useApiMutation({
    fn: (id: string, key) => routing.replay(id, key),
    onSuccess: (d, id) => setReplays((r) => ({ ...r, [id]: d })),
  });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const v = input.trim();
    setParams(v ? { payment_id: v } : {});
  };

  return (
    <>
      <PageHeader breadcrumb={{ to: '/routing', label: 'Routing' }} title="Routing decision log" subtitle="Why a payment was sent where it was." />
      <form className="searchbar" role="search" onSubmit={submit} aria-label="Look up routing decisions">
        <TextField label="Payment ID" placeholder="pay_…" value={input} onChange={(e) => setInput(e.target.value)} required />
        <Button type="submit" variant="primary">
          Look up
        </Button>
      </form>
      {!paymentId ? (
        <EmptyState title="Enter a payment ID">Decisions are recorded for every routing evaluation, including failover attempts.</EmptyState>
      ) : (
        <QueryState query={q} isEmpty={(q.data?.data.length ?? 0) === 0} empty={<EmptyState title="No routing decisions for this payment" />}>
          <p>
            Payment <Link to={`/payments/${paymentId}`} className="mono">{paymentId}</Link>
          </p>
          {(q.data?.data ?? []).map((d, i) => (
            <Section
              key={d.id ?? i}
              title={`Decision ${i + 1}${d.id ? ` · ${d.id}` : ''}`}
              id={`decision-${i}`}
              actions={
                d.id && (
                  <Button size="sm" onClick={() => replay.mutate(d.id!)} loading={replay.isPending && replay.variables === d.id}>
                    Replay with current config
                  </Button>
                )
              }
            >
              <DecisionView decision={d} />
              {d.id && replays[d.id] && (
                <>
                  <h3>Replay result (current configuration, not persisted)</h3>
                  <DecisionView decision={replays[d.id]!} />
                </>
              )}
            </Section>
          ))}
        </QueryState>
      )}
    </>
  );
}
