import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { transfers } from '../../api/endpoints';
import type { ListResponse, Transfer, TransferHoldRequest, TransferReversal } from '../../api/types';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { Callout, DescriptionList, JsonViewer, Mono, Money, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize, localInputToIso } from '../../lib/format';
import { amountHelp, formatMoney, minorToDecimalString, parseMajorToMinor } from '../../lib/money';
import { useConnections } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import {
  ReversalStatusBadge,
  TransferStatusBadge,
  canChangeHold,
  canReverse,
  holdText,
  holdUntilError,
  keptOf,
  leftToReverse,
  useCanTransfer,
  useRecipients,
} from './transfer';

export default function TransferDetail() {
  const { id = '' } = useParams();
  const canWrite = useCanTransfer();
  const recipients = useRecipients();
  const conns = useConnections();
  const qc = useQueryClient();
  const [dialog, setDialog] = useState<null | 'reverse' | 'hold' | 'release'>(null);
  const q = useQuery({
    queryKey: ['transfers', 'detail', id],
    queryFn: () => transfers.get(id),
    // PayMesh looks for a transfer (or a reversal) the provider has not confirmed; it settles within minutes (or fails after a day).
    refetchInterval: (query) =>
      query.state.data?.status === 'creating' || qc.getQueryData<ListResponse<TransferReversal>>(['transfers', 'reversals', id])?.data.some((r) => r.status === 'creating')
        ? 10_000
        : false,
  });
  const reversals = useQuery({
    queryKey: ['transfers', 'reversals', id],
    queryFn: () => transfers.reversals(id),
    enabled: q.isSuccess,
    refetchInterval: (query) => (query.state.data?.data.some((r) => r.status === 'creating') ? 10_000 : false),
  });

  const release = useApiMutation({
    fn: (_: void, key) => transfers.release(id, key),
    invalidate: [['transfers']],
    silentError: true,
    successMessage: 'Transfer released. The recipient’s settlement schedule applies from now.',
  });

  if (q.isPending) return <Loading label="Loading transfer…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} title="Could not load transfer" />;
  const t = q.data;
  const reversalList = reversals.data?.data ?? [];
  const left = leftToReverse(t, reversalList);
  const holdable = canWrite && canChangeHold(t);
  const reversible = canWrite && canReverse(t) && reversals.isSuccess && left > 0;
  const recipient = recipients.get(t.recipient_id);

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/transfers', label: 'Transfers' }}
        title={
          <>
            <Money amount={t.amount} currency={t.currency} /> <TransferStatusBadge status={t.status} />
          </>
        }
        subtitle={
          <>
            <Mono>{t.id}</Mono> · to {recipient?.name ?? t.recipient_id}
          </>
        }
        actions={
          (holdable || reversible) && (
            <>
              {holdable && !t.on_hold && <Button onClick={() => setDialog('hold')}>Hold</Button>}
              {holdable && t.on_hold && <Button onClick={() => setDialog('release')}>Release</Button>}
              {reversible && (
                <Button variant="danger" onClick={() => setDialog('reverse')}>
                  Reverse
                </Button>
              )}
            </>
          )
        }
      />
      <StatusCallout transfer={t} />
      <Section title="Details" id="xfr-details">
        <DescriptionList
          items={[
            ['Amount', <Money key="a" amount={t.amount} currency={t.currency} />],
            ['Reversed', <Money key="r" amount={t.amount_reversed} currency={t.currency} />],
            ['Kept by the recipient', <Money key="k" amount={t.status === 'failed' ? 0 : keptOf(t)} currency={t.currency} />],
            ['Status', <TransferStatusBadge key="s" status={t.status} />],
            ['Settlement', t.settlement_status ? humanize(t.settlement_status) : '—'],
            ['On hold', holdText(t)],
            ['Payment', <Link key="p" to={`/payments/${t.payment_id}`} className="mono">{t.payment_id}</Link>],
            [
              'Recipient',
              <span key="rc">
                <Link to={`/transfers/recipients/${t.recipient_id}`}>{recipient?.name ?? t.recipient_id}</Link>
                {recipient && <span className="muted small"> · {recipient.provider_account_id}</span>}
              </span>,
            ],
            recipient ? ['Connection', <Link key="cn" to={`/providers/${recipient.connection_id}`}>{conns.name(recipient.connection_id)}</Link>] : null,
            ['Description', t.description || '—'],
            t.failure_code ? ['Failure code', <Mono key="fc">{t.failure_code}</Mono>] : null,
            t.failure_message ? ['Provider’s answer', t.failure_message] : null,
            ['Created', formatDateTime(t.created_at)],
            t.processed_at ? ['Processed', formatDateTime(t.processed_at)] : null,
          ]}
        />
        {Object.keys(t.metadata ?? {}).length > 0 && <JsonViewer value={t.metadata} label="Metadata" collapsed />}
      </Section>
      <Section title="Reversals" id="xfr-reversals">
        {canReverse(t) && reversals.isSuccess && (
          <p className="muted small">
            {left > 0 ? (
              <>
                <Money amount={left} currency={t.currency} /> is left to reverse.
              </>
            ) : (
              'Nothing is left to reverse.'
            )}
          </p>
        )}
        <QueryState
          query={reversals}
          isEmpty={reversalList.length === 0}
          empty={<EmptyState title="No reversals">Money taken back from the recipient appears here.</EmptyState>}
        >
          <Table
            caption="Reversals of this transfer"
            captionHidden
            rows={reversalList}
            rowKey={(r) => r.id}
            columns={[
              {
                header: 'Reversal',
                cell: (r) => (
                  <>
                    <Mono>{r.id}</Mono>
                    {r.refund_id && (
                      <div className="small">
                        From refund{' '}
                        <Link to={`/refunds/${r.refund_id}`} className="mono">
                          {r.refund_id}
                        </Link>
                      </div>
                    )}
                  </>
                ),
              },
              { header: 'Amount', align: 'right', cell: (r) => <Money amount={r.amount} currency={t.currency} /> },
              { header: 'Status', cell: (r) => <ReversalStatusBadge status={r.status} /> },
              { header: 'Provider’s answer', cell: (r) => r.failure_message || '—' },
              { header: 'Created', cell: (r) => formatDateTime(r.created_at), priority: 'low' },
            ]}
          />
        </QueryState>
      </Section>
      {/* Mounted when opened, so that the amount starts at what is left now. */}
      {reversible && dialog === 'reverse' && <ReverseDialog open onClose={() => setDialog(null)} transfer={t} left={left} />}
      {holdable && dialog === 'hold' && <HoldDialog open onClose={() => setDialog(null)} transfer={t} />}
      <ConfirmDialog
        open={dialog === 'release'}
        onClose={() => setDialog(null)}
        title="Release transfer"
        confirmLabel="Release"
        tone="primary"
        onConfirm={() => release.mutateAsync()}
        effect={
          <p>
            The provider stops holding <strong>{formatMoney(keptOf(t), t.currency)}</strong> for the recipient. Their settlement schedule still applies:
            the money reaches their bank on their next settlement day.
          </p>
        }
      />
    </>
  );
}

function StatusCallout({ transfer: t }: { transfer: Transfer }) {
  if (t.status === 'creating') {
    return (
      <Callout tone="warning">
        The provider did not answer in time, so this transfer is not confirmed yet. PayMesh is looking for it at the provider and{' '}
        <strong>never sends it twice</strong>. Do not transfer this money again; this page refreshes by itself. If the provider never shows it within a
        day, it fails.
      </Callout>
    );
  }
  if (t.status === 'failed' && t.failure_code === 'provider_unconfirmed') {
    return (
      <Callout tone="danger">
        The provider never confirmed this transfer. <strong>Check the provider’s dashboard before transferring again</strong>: if the money did reach
        the recipient there, a new transfer would pay them twice. It does not count against the payment here.
      </Callout>
    );
  }
  if (t.status === 'failed') {
    return (
      <Callout tone="danger">
        The provider refused this transfer{t.failure_message ? <>: {t.failure_message}</> : '.'} No money moved and it does not count against the payment;
        transfer again once the problem is fixed.
      </Callout>
    );
  }
  if (t.status === 'pending') {
    return <Callout>The provider accepted this transfer and is processing it. PayMesh reads it every 15 minutes until it is processed or fails.</Callout>;
  }
  if (t.status === 'reversed') {
    return <Callout>All of this transfer was taken back from the recipient. What was reversed may be transferred again from the payment.</Callout>;
  }
  return null;
}

/** Takes money back from the recipient: all that is left by default. */
function ReverseDialog({ open, onClose, transfer: t, left }: { open: boolean; onClose: () => void; transfer: Transfer; left: number }) {
  const [amount, setAmount] = useState(() => minorToDecimalString(left, t.currency));
  const [tried, setTried] = useState(false);
  const reverse = useApiMutation({
    fn: (body: { amount: number }, key) => transfers.reverse(t.id, body, key),
    invalidate: [['transfers']],
    silentError: true,
    successMessage: (r) =>
      r.status === 'failed'
        ? `The provider refused the reversal${r.failure_message ? `: ${r.failure_message}` : '.'}`
        : r.status === 'creating'
          ? 'Reversal sent. The provider has not confirmed it yet; PayMesh looks for it and never asks twice.'
          : 'Money taken back from the recipient.',
    onSuccess: () => {
      setTried(false);
      onClose();
    },
  });
  const minor = amount.trim() ? parseMajorToMinor(amount, t.currency) : null;
  const error = !tried ? null : !minor ? amountHelp(t.currency) : minor > left ? `At most ${formatMoney(left, t.currency)} is left to reverse` : null;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (reverse.isPending) return;
    setTried(true);
    if (!minor || minor > left) return;
    reverse.mutate({ amount: minor });
  };

  return (
    <Dialog open={open} onClose={onClose} title="Reverse transfer" busy={reverse.isPending} error={reverse.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Reverse transfer">
        <div className="confirm__effect">
          <p>
            <strong>Money is taken back from the recipient’s account</strong> at the provider and returned to your balance. The provider refuses it when
            the recipient’s balance is too low. Reversing does not refund your customer: refund the payment separately if you need to.
          </p>
        </div>
        <TextField
          label="Amount"
          inputMode="decimal"
          value={amount}
          onChange={(e) => {
            setAmount(e.target.value);
            if (reverse.isError) reverse.reset();
          }}
          hint={`${formatMoney(left, t.currency)} is left to reverse.`}
          error={error}
          required
          autoFocus
        />
        <div className="form-actions">
          <Button onClick={onClose} disabled={reverse.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="danger" loading={reverse.isPending}>
            {minor && minor <= left ? `Take back ${formatMoney(minor, t.currency)}` : 'Take back'}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

/** Holds the recipient's money at the provider until released, or until a time. */
function HoldDialog({ open, onClose, transfer: t }: { open: boolean; onClose: () => void; transfer: Transfer }) {
  const [until, setUntil] = useState('');
  const [tried, setTried] = useState(false);
  const hold = useApiMutation({
    fn: (body: TransferHoldRequest, key) => transfers.hold(t.id, body, key),
    invalidate: [['transfers']],
    silentError: true,
    successMessage: 'Transfer on hold.',
    onSuccess: () => {
      setUntil('');
      setTried(false);
      onClose();
    },
  });
  const iso = localInputToIso(until);
  const error = tried ? holdUntilError(iso, until) : undefined;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (hold.isPending) return;
    setTried(true);
    if (holdUntilError(iso, until)) return;
    hold.mutate(iso ? { hold_until: iso } : {});
  };

  return (
    <Dialog open={open} onClose={onClose} title="Hold transfer" busy={hold.isPending} error={hold.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Hold transfer">
        <p>
          The provider keeps <strong>{formatMoney(keptOf(t), t.currency)}</strong> from the recipient’s settlements until you release it, for example until
          the order is delivered.
        </p>
        <TextField
          label="Hold until (optional)"
          type="datetime-local"
          hint="Within a year. Empty: until you release it."
          value={until}
          onChange={(e) => {
            setUntil(e.target.value);
            if (hold.isError) hold.reset();
          }}
          error={error}
        />
        <div className="form-actions">
          <Button onClick={onClose} disabled={hold.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={hold.isPending}>
            Hold
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
