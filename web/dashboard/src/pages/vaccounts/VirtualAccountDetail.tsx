import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { payments, virtualAccounts } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { BankTransferMode, Payment, VirtualAccount, VirtualAccountTestTransferRequest } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Callout, CopyButton, DescriptionList, JsonViewer, Mono, Money, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime } from '../../lib/format';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useConnections } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { CLOSE_REASONS, VAStatusBadge, modeOf, modesOf, payerOf, paymentDetailsText, receivedText, receiversText, titleOf, useCanWriteVA } from './virtualAccount';

/** How long the page looks for the credit of a simulated transfer (the sandbox's webhook is processed in the background). */
const WATCH_MS = 30_000;

export default function VirtualAccountDetail() {
  const { id = '' } = useParams();
  const { environment } = useSession();
  const canWrite = useCanWriteVA();
  const conns = useConnections();
  const qc = useQueryClient();
  const [dialog, setDialog] = useState<null | 'close' | 'transfer'>(null);
  // After a simulated transfer: the count it started from, and until when to look for the credit.
  const [watch, setWatch] = useState<{ from: number; until: number } | null>(null);
  const q = useQuery({
    queryKey: ['virtual_accounts', 'detail', id],
    queryFn: () => virtualAccounts.get(id),
    // An account being opened at the provider is confirmed (or refused) within a minute or two.
    refetchInterval: (query) => {
      const a = query.state.data;
      if (a?.status === 'creating') return 5000;
      if (watch && Date.now() < watch.until) return 2000;
      return false;
    },
  });
  const credits = useCursorList<Payment>(['payments', 'of_virtual_account', id], (c) => payments.list({ ...c, virtual_account_id: id }), {
    enabled: q.isSuccess,
  });

  const count = q.data?.payments_count;
  useEffect(() => {
    if (!watch || count === undefined || count <= watch.from) return;
    setWatch(null);
    void qc.invalidateQueries({ queryKey: ['payments', 'of_virtual_account', id] });
  }, [watch, count, qc, id]);

  const close = useApiMutation({
    fn: (_: void, key) => virtualAccounts.close(id, key),
    invalidate: [['virtual_accounts']],
    silentError: true,
    successMessage: 'Virtual account closed.',
  });

  if (q.isPending) return <Loading label="Loading virtual account…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const a = q.data;
  const active = a.status === 'active';
  const canSimulate = canWrite && active && environment === 'test' && a.provider === 'sandbox' && modesOf(a).length > 0;

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/virtual-accounts', label: 'Virtual accounts' }}
        title={
          <>
            {titleOf(a)} <VAStatusBadge status={a.status} />
          </>
        }
        subtitle={<Mono>{a.id}</Mono>}
        actions={
          canWrite &&
          active && (
            <>
              {canSimulate && (
                <Button variant="primary" onClick={() => setDialog('transfer')}>
                  Simulate a transfer
                </Button>
              )}
              <Button variant="danger" onClick={() => setDialog('close')}>
                Close account
              </Button>
            </>
          )
        }
      />
      {a.status === 'creating' && (
        <Callout tone="warning">
          The provider has not confirmed this account yet. PayMesh asks again for a minute or two; this page refreshes by itself. Do not give its details to
          customers until it is active.
        </Callout>
      )}
      {a.status === 'failed' && (
        <Callout tone="danger">
          The provider refused this account{a.failure_message ? <>: {a.failure_message}</> : '.'} Customers cannot pay into it. Open a new account once the
          provider’s problem is fixed.
        </Callout>
      )}
      {a.status === 'closed' && (
        <Callout>
          This account is closed and takes no more money: the provider returns transfers sent to it to the payer.
          {a.close_reason === 'idle' && ' The provider closed it after long without credits (Razorpay: 90 days unused).'}
          {a.close_reason === 'expired' && ' It closed at its expiry.'} Open a new account to take payments again.
        </Callout>
      )}
      {(active || a.status === 'closed') && (a.bank_account || a.vpa) && <PayTo account={a} />}
      <Section title="Details" id="va-details">
        <DescriptionList
          items={[
            ['Status', <VAStatusBadge key="s" status={a.status} />],
            ['Receivers', receiversText(a.receivers)],
            ['Received', receivedText(a)],
            ['Name', a.name || '—'],
            ['Description', a.description || '—'],
            ['Reference', a.reference ? <Mono key="r">{a.reference}</Mono> : '—'],
            ['Customer', a.customer_id ? <Link key="cu" to={`/customers/${a.customer_id}`}>{a.customer_id}</Link> : '—'],
            ['Connection', <Link key="cn" to={`/providers/${a.connection_id}`}>{conns.name(a.connection_id)}</Link>],
            ['Provider', a.provider || '—'],
            ['Currency', a.currency],
            ['Expires', a.expires_at ? formatDateTime(a.expires_at) : 'Never'],
            a.closed_at ? ['Closed', formatDateTime(a.closed_at)] : null,
            a.close_reason ? ['Why it closed', CLOSE_REASONS[a.close_reason] ?? a.close_reason] : null,
            a.failure_message ? ['Provider’s answer', a.failure_message] : null,
            ['Created', formatDateTime(a.created_at)],
          ]}
        />
        {Object.keys(a.metadata ?? {}).length > 0 && <JsonViewer value={a.metadata} label="Metadata" collapsed />}
      </Section>
      <Section title="Credits" id="va-credits">
        {watch && (
          <p className="muted small" role="status">
            Waiting for the simulated transfer…
          </p>
        )}
        <QueryState
          query={credits}
          isEmpty={credits.items.length === 0}
          empty={<EmptyState title="No credits yet">Transfers into this account appear here, each as a payment.</EmptyState>}
        >
          <Table
            caption="Credits to this account"
            captionHidden
            rows={credits.items}
            rowKey={(p) => p.id}
            columns={[
              { header: 'Payment', cell: (p) => <Link to={`/payments/${p.id}`} className="mono">{p.id}</Link> },
              { header: 'Amount', align: 'right', cell: (p) => <Money amount={p.amount} currency={p.currency} /> },
              { header: 'Mode', cell: (p) => modeOf(p) },
              { header: 'From', cell: (p) => <span className="mono">{payerOf(p)}</span> },
              { header: 'Status', cell: (p) => <StatusBadge status={p.status} /> },
              { header: 'Received', cell: (p) => formatDateTime(p.created_at), priority: 'low' },
            ]}
          />
          <Pagination
            page={credits.page}
            hasPrev={credits.hasPrev}
            hasNext={credits.hasNext}
            onPrev={credits.prev}
            onNext={credits.next}
            isFetching={credits.isFetching}
          />
        </QueryState>
      </Section>
      <ConfirmDialog
        open={dialog === 'close'}
        onClose={() => setDialog(null)}
        title="Close virtual account"
        confirmLabel="Close account"
        onConfirm={() => close.mutateAsync()}
        effect={
          <p>
            The account takes no more money. <strong>Transfers sent to it later go back to the payer</strong>: the provider returns them. Tell customers who
            pay into it before you close it. A closed account cannot be opened again; open a new one instead.
          </p>
        }
      />
      {canSimulate && (
        <SimulateTransfer
          open={dialog === 'transfer'}
          onClose={() => setDialog(null)}
          account={a}
          onSent={() => setWatch({ from: a.payments_count, until: Date.now() + WATCH_MS })}
        />
      )}
    </>
  );
}

/** What the merchant gives the customer: each value with a copy button, and all of them as text for an invoice. */
function PayTo({ account: a }: { account: VirtualAccount }) {
  const b = a.bank_account;
  const rows: [string, string][] = [
    ...(b
      ? ([
          ['Account number', b.account_number],
          ['IFSC', b.ifsc],
          ...(b.bank_name ? [['Bank name', b.bank_name]] : []),
          ...(b.beneficiary_name ? [['Beneficiary name', b.beneficiary_name]] : []),
        ] as [string, string][])
      : []),
    ...(a.vpa ? ([['UPI ID', a.vpa]] as [string, string][]) : []),
  ];
  return (
    <Section title="Payment details for your customer" id="va-pay-to" actions={<CopyButton value={paymentDetailsText(a)} label="Copy all" />}>
      <p className="muted small">
        {a.status === 'closed'
          ? 'This account is closed: do not give these details to customers.'
          : 'Put these on your invoice or send them to your customer; they are not secret. Each transfer into them is recorded as this customer’s payment.'}
      </p>
      <dl className="pay-to">
        {rows.map(([label, value]) => (
          <div key={label} className="pay-to__row">
            <dt>{label}</dt>
            <dd>
              <span className="pay-to__value mono">{value}</span>
              <CopyButton value={value} />
            </dd>
          </div>
        ))}
      </dl>
    </Section>
  );
}

/** Sends money to a sandbox account as a customer's bank would (test mode). */
function SimulateTransfer({ open, onClose, account: a, onSent }: { open: boolean; onClose: () => void; account: VirtualAccount; onSent: () => void }) {
  const modes = modesOf(a);
  const [amount, setAmount] = useState('');
  const [mode, setMode] = useState<BankTransferMode>(modes[0]!);
  const [tried, setTried] = useState(false);
  const send = useApiMutation({
    fn: (body: VirtualAccountTestTransferRequest, key) => virtualAccounts.testTransfer(a.id, body, key),
    invalidate: [['virtual_accounts'], ['payments']],
    silentError: true,
    successMessage: 'Test transfer sent. It appears under Credits in a moment.',
    onSuccess: () => {
      onSent();
      setAmount('');
      setTried(false);
      onClose();
    },
  });
  const minor = amount.trim() ? parseMajorToMinor(amount, a.currency) : null;
  const error = tried && !minor ? amountHelp(a.currency) : null;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (!minor) return;
    send.mutate({ amount: minor, mode });
  };

  return (
    <Dialog open={open} onClose={onClose} title="Simulate a transfer" busy={send.isPending} error={send.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Simulate a transfer">
        <p>The sandbox sends money to this account as a customer’s bank would, and sends its webhook. No money moves.</p>
        <TextField
          label="Amount"
          inputMode="decimal"
          value={amount}
          onChange={(e) => setAmount(e.target.value)}
          hint={minor ? formatMoney(minor, a.currency) : undefined}
          error={error}
          required
          autoFocus
        />
        <SelectField
          label="Mode"
          value={mode}
          onChange={(e) => setMode(e.target.value as BankTransferMode)}
          options={modes.map((m) => ({ value: m, label: m === 'UPI' ? 'UPI (to the UPI ID)' : m }))}
        />
        <div className="form-actions">
          <Button onClick={onClose} disabled={send.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={send.isPending}>
            {minor ? `Send ${formatMoney(minor, a.currency)}` : 'Send'}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
