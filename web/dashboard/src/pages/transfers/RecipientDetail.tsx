import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { transferRecipients, transfers } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Transfer, TransferRecipient } from '../../api/types';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { Callout, DescriptionList, JsonViewer, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { formatDateTime } from '../../lib/format';
import { useConnections } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { MAX_NAME, RecipientStatusBadge, nameError, useCanManageRecipients } from './transfer';
import { RecipientStatement } from './RecipientStatement';
import { TransfersTable } from './TransfersTable';

export default function RecipientDetail() {
  const { id = '' } = useParams();
  const { environment } = useSession();
  const canManage = useCanManageRecipients();
  const conns = useConnections();
  const [dialog, setDialog] = useState<null | 'disable' | 'enable' | 'rename'>(null);
  const q = useQuery({ queryKey: ['transfer_recipients', 'detail', id], queryFn: () => transferRecipients.get(id) });
  const list = useCursorList<Transfer>(['transfers', 'of_recipient', id], (c) => transfers.list({ ...c, recipient_id: id }), { enabled: q.isSuccess });

  const setStatus = useApiMutation({
    fn: (status: 'active' | 'disabled', key) => transferRecipients.update(id, { status }, key),
    invalidate: [['transfer_recipients']],
    silentError: true,
    successMessage: (r) => (r.status === 'active' ? 'Recipient enabled.' : 'Recipient disabled.'),
  });

  if (q.isPending) return <Loading label="Loading recipient…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} title="Could not load recipient" />;
  const r = q.data;
  const active = r.status === 'active';

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/transfers/recipients', label: 'Recipients' }}
        title={
          <>
            {r.name} <RecipientStatusBadge status={r.status} />
          </>
        }
        subtitle={<Mono>{r.id}</Mono>}
        actions={
          canManage && (
            <>
              <Button onClick={() => setDialog('rename')}>Rename</Button>
              {active ? (
                <Button variant="danger" onClick={() => setDialog('disable')}>
                  Disable
                </Button>
              ) : (
                <Button variant="primary" onClick={() => setDialog('enable')}>
                  Enable
                </Button>
              )}
            </>
          )
        }
      />
      {!active && <Callout>This recipient is disabled: no new transfers can be sent to it. Transfers already made are not affected.</Callout>}
      <Section title="Details" id="rcp-details">
        <DescriptionList
          items={[
            ['Status', <RecipientStatusBadge key="s" status={r.status} />],
            ['Provider account', <Mono key="pa">{r.provider_account_id}</Mono>],
            ['Name', r.name],
            ['Reference', r.reference ? <Mono key="r">{r.reference}</Mono> : '—'],
            ['Connection', <Link key="cn" to={`/providers/${r.connection_id}`}>{conns.name(r.connection_id)}</Link>],
            ['Added', formatDateTime(r.created_at)],
            ['Updated', formatDateTime(r.updated_at)],
          ]}
        />
        {Object.keys(r.metadata ?? {}).length > 0 && <JsonViewer value={r.metadata} label="Metadata" collapsed />}
      </Section>
      <RecipientStatement recipient={r} />
      <Section title="Transfers" id="rcp-transfers">
        <QueryState
          query={list}
          isEmpty={list.items.length === 0}
          empty={<EmptyState title="No transfers yet">Transfers to this recipient appear here. Make them from a succeeded payment.</EmptyState>}
        >
          <TransfersTable rows={list.items} recipientName={() => r.name} hide="recipient" caption="Transfers to this recipient" />
          <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
        </QueryState>
      </Section>
      <ConfirmDialog
        open={dialog === 'disable'}
        onClose={() => setDialog(null)}
        title="Disable recipient"
        confirmLabel="Disable"
        onConfirm={() => setStatus.mutateAsync('disabled')}
        effect={
          <p>
            <strong>No new transfers can be sent to {r.name}</strong> until you enable it again. Transfers already made, and their holds and reversals,
            are not affected.
          </p>
        }
      />
      <ConfirmDialog
        open={dialog === 'enable'}
        onClose={() => setDialog(null)}
        title="Enable recipient"
        confirmLabel="Enable"
        tone="primary"
        onConfirm={() => setStatus.mutateAsync('active')}
        effect={
          <p>
            Payments can be transferred to {r.name} (<span className="mono">{r.provider_account_id}</span>) again.
            {environment === 'live' && ' In live mode you confirm your password first.'}
          </p>
        }
      />
      {canManage && dialog === 'rename' && <RenameDialog recipient={r} onClose={() => setDialog(null)} />}
    </>
  );
}

function RenameDialog({ recipient: r, onClose }: { recipient: TransferRecipient; onClose: () => void }) {
  const [name, setName] = useState(r.name);
  const [tried, setTried] = useState(false);
  const rename = useApiMutation({
    fn: (n: string, key) => transferRecipients.update(r.id, { name: n }, key),
    invalidate: [['transfer_recipients']],
    silentError: true,
    successMessage: 'Recipient renamed.',
    onSuccess: onClose,
  });
  const error = tried ? nameError(name) : undefined;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (rename.isPending) return;
    setTried(true);
    if (nameError(name)) return;
    if (name.trim() === r.name) return onClose();
    rename.mutate(name.trim());
  };

  return (
    <Dialog open onClose={onClose} title="Rename recipient" busy={rename.isPending} error={rename.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Rename recipient">
        <TextField
          label="Name"
          hint="Your label; the provider’s account does not change."
          value={name}
          onChange={(e) => setName(e.target.value)}
          error={error}
          maxLength={MAX_NAME}
          required
          autoFocus
        />
        <div className="form-actions">
          <Button onClick={onClose} disabled={rename.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={rename.isPending}>
            Save
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
