import { useDeferredValue, useEffect, useId, useMemo, useState } from 'react';
import type { DragEvent } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { batches } from '../../api/endpoints';
import type { BatchInput } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import type { Batch, BatchType, Tenant } from '../../api/types';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { CheckboxField, TextAreaField, TextField } from '../../components/Field';
import { Callout, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading, Pagination } from '../../components/States';
import { Table } from '../../components/Table';
import type { Column } from '../../components/Table';
import { downloadCsv } from '../../lib/csv';
import { humanize } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useDays, useTenant } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { COLUMNS, MAX_BYTES, MAX_ROWS, bytesOf, countOf, readSheet, serverProblems, takesBack, totals } from './rows';
import type { SheetRow } from './rows';
import { usePaymentLookups } from './usePaymentLookups';

/** A larger file has far more rows than a batch takes. */
const MAX_FILE = 5 * 1024 * 1024;
const PAGE = 50;

/** Payment links or refunds from a CSV file: choose it, check the rows, confirm. */
export default function NewBatch() {
  const [params] = useSearchParams();
  const type: BatchType = params.get('type') === 'refunds' ? 'refunds' : 'payment_links';
  const canLinks = useCan('payment_links:manage');
  const canRefund = useCan('refunds:create');
  const tenant = useTenant();
  const refunds = type === 'refunds';

  return (
    <>
      <PageHeader
        breadcrumb={refunds ? { to: '/refunds', label: 'Refunds' } : { to: '/payment-links', label: 'Payment links' }}
        title={refunds ? 'Bulk refund' : 'Bulk create payment links'}
        subtitle={
          refunds
            ? 'Refund up to 1,000 payments from a CSV file. Nothing is refunded until you confirm.'
            : 'Create up to 1,000 payment links from a CSV file. Nothing is created until you confirm.'
        }
      />
      {!(refunds ? canRefund : canLinks) ? (
        <Callout>Your role cannot {refunds ? 'refund payments' : 'create payment links'} in this mode.</Callout>
      ) : tenant.isPending ? (
        <Loading />
      ) : !tenant.data ? (
        // Without the account's currency and time zone the rows could be misread.
        <ErrorState error={tenant.error} onRetry={() => void tenant.refetch()} />
      ) : (
        <Upload key={type} type={type} tenant={tenant.data} />
      )}
    </>
  );
}

const readFile = (file: File) =>
  new Promise<string>((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(String(r.result));
    r.onerror = () => reject(r.error ?? new Error('The file could not be read.'));
    r.readAsText(file); // UTF-8
  });

function Upload({ type, tenant }: { type: BatchType; tenant: Tenant }) {
  const refunds = type === 'refunds';
  const navigate = useNavigate();
  const { environment } = useSession();
  const live = environment === 'live';
  const days = useDays();
  const [text, setText] = useState('');
  const [name, setName] = useState('');
  const [fileError, setFileError] = useState<string | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [keys, setKeys] = useState<string[]>([]);
  const lookups = usePaymentLookups(keys);

  const create = useApiMutation<BatchInput, Batch>({
    fn: (body, key) => batches.create(body, key),
    invalidate: [['batches']],
    silentError: true,
    onSuccess: (b) => navigate(`/batches/${b.id}`),
  });

  const shown = useDeferredValue(text);
  const sheet = useMemo(
    () => readSheet(type, shown, { currency: tenant.default_currency, now: Date.now(), endOfDay: days.end, payment: lookups.get }),
    // days and lookups.get are new on every render; what they say changes with tz and version.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [type, shown, tenant.default_currency, days.tz, lookups.version],
  );
  const tooMany = sheet.rows.length > MAX_ROWS;
  const needed = useMemo(() => (tooMany ? [] : sheet.rows.flatMap((r) => r.lookup ?? [])), [sheet, tooMany]);
  useEffect(() => setKeys(needed), [needed]);

  const refused = useMemo(() => serverProblems(create.error), [create.error]);
  const rows = useMemo(
    () => (refused.size === 0 ? sheet.rows : sheet.rows.map((r) => (refused.has(r.number) ? { ...r, problems: [...r.problems, ...refused.get(r.number)!] } : r))),
    [sheet, refused],
  );
  const wrong = rows.filter((r) => r.problems.length > 0).length;
  const checking = rows.some((r) => !r.body && r.problems.length === 0);
  const body: BatchInput = { type, ...(name.trim() ? { name: name.trim() } : {}), rows: rows.flatMap((r) => r.body ?? []) };
  const ready = rows.length > 0 && !tooMany && wrong === 0 && !checking && shown === text;
  const tooLarge = ready && bytesOf(body) >= MAX_BYTES;

  const change = (v: string) => {
    setText(v);
    setFileError(null);
    create.reset(); // what the server said of other rows
  };

  const load = async (file: File | undefined) => {
    if (!file) return;
    if (file.size > MAX_FILE) {
      setFileError(`${file.name} is too large: a batch takes at most 1,000 rows. Split it into smaller files.`);
      return;
    }
    try {
      change(await readFile(file));
      setName(file.name.replace(/\.[^.]*$/, '').slice(0, 100));
    } catch (e) {
      setFileError(describeError(e));
    }
  };

  // The answer is shown on the page, where the rows are.
  const send = () => create.mutateAsync(body).catch(() => undefined);

  const label = refunds ? `Refund ${countOf(rows.length, 'payment')}` : `Create ${countOf(rows.length, 'payment link')}`;
  const sums = totals(rows)
    .map((t) => formatMoney(t.amount, t.currency))
    .join(' and ');
  const full = refunds ? rows.filter((r) => r.problems.length === 0 && !r.cells.amount).length : 0;
  const returned = [sums, full > 0 ? (sums ? `everything that is left of ${countOf(full, 'other payment')}` : `everything that is left of ${countOf(full, 'payment')}`) : '']
    .filter(Boolean)
    .join(' and ');
  const withoutReference = refunds ? rows.filter((r) => r.cells.amount && !r.cells.refund_reference).length : 0;
  const takingBack = refunds ? rows.filter(takesBack).length : 0;
  const emails = refunds ? 0 : rows.filter((r) => r.cells.email).length;

  return (
    <>
      <Section
        title="Rows"
        id="batch-rows"
        actions={
          <Button size="sm" onClick={() => downloadCsv(refunds ? 'paymesh-refunds.csv' : 'paymesh-payment-links.csv', [COLUMNS[type].map((c) => c.name)])}>
            Download CSV template
          </Button>
        }
      >
        <FileDrop onFile={(f) => void load(f)} error={fileError} />
        {refunds && (
          <Callout>
            <p>
              Put your own <Mono>refund_reference</Mono> in each row, such as a return number. Then uploading the same file twice refunds nothing twice.
            </p>
          </Callout>
        )}
        <Columns type={type} currency={tenant.default_currency} />
        <div className="mono-input">
          <TextAreaField
            label="Or paste rows"
            hint="With the column names in the first line. You can also correct the rows of your file here."
            value={text}
            onChange={(e) => change(e.target.value)}
            rows={6}
            spellCheck={false}
            autoComplete="off"
            placeholder={COLUMNS[type]
              .map((c) => c.name)
              .join(',')}
          />
        </div>
        <TextField label="Name (optional)" hint="To find this batch again." value={name} onChange={(e) => setName(e.target.value)} maxLength={100} autoComplete="off" />
      </Section>

      {sheet.error && (
        <p className="form-error" role="alert">
          {sheet.error}
        </p>
      )}
      {!sheet.error && text.trim() !== '' && rows.length === 0 && shown === text && (
        <p className="form-error" role="alert">
          There are no rows under the column names.
        </p>
      )}
      {tooMany && (
        <Callout tone="warning">
          <p>
            This file has {countOf(rows.length, 'row')}; a batch takes at most 1,000. Split it into {Math.ceil(rows.length / MAX_ROWS)} files, each with the column names in
            its first line, and upload them one after the other.
          </p>
        </Callout>
      )}

      {rows.length > 0 && !tooMany && (
        <Section title="Preview" id="batch-preview">
          <p role="status">
            <strong>{countOf(rows.length, 'row')}</strong>
            {wrong > 0 ? `, ${wrong} with a problem. Correct ${wrong === 1 ? 'it' : 'them'} to go on.` : checking ? '. Checking the payments…' : '. No problems found.'}
            {!refunds && sums && <> Total: {sums}.</>}
          </p>
          {refunds && wrong === 0 && !checking && (
            <p>
              {full === rows.length
                ? `${full === 1 ? 'It refunds' : 'Each refunds'} everything that is left of the payment.`
                : `${countOf(full, 'row refunds', 'rows refund')} everything that is left of the payment. The others refund ${sums} in all.`}
            </p>
          )}
          {Boolean(lookups.error) && lookups.missing > 0 && <ErrorState title="Could not check the payments" error={lookups.error} onRetry={lookups.retry} />}
          {withoutReference > 0 && wrong === 0 && (
            <Callout>
              <p>{countOf(withoutReference, 'row that refunds a part has', 'rows that refund a part have')} no refund_reference, so uploading this file again would refund that part again.</p>
            </Callout>
          )}
          {emails > 0 && wrong === 0 && (
            <p className="muted small">{live ? `${countOf(emails, 'customer')} with an e-mail address ${emails === 1 ? 'gets' : 'get'} the link by e-mail.` : 'Test links are not e-mailed.'}</p>
          )}
          <PreviewTable type={type} rows={rows} wrong={wrong} />
          {tooLarge && (
            <p className="form-error" role="alert">
              These rows are too large for one batch. Split the file into two and upload them one after the other.
            </p>
          )}
          {refunds && live && (
            <Callout tone="warning">
              <p>
                <strong>This is live mode.</strong> Money will be returned to your customers. This cannot be undone.
              </p>
            </Callout>
          )}
          {Boolean(create.error) && (
            <p className="form-error" role="alert">
              {createErrorText(create.error, refunds)}
            </p>
          )}
          <div className="form-actions">
            <Link to={refunds ? '/refunds' : '/payment-links'} className="btn btn--secondary">
              Cancel
            </Link>
            <Button variant="primary" disabled={!ready || tooLarge} loading={create.isPending} onClick={() => (refunds ? setConfirming(true) : void send())}>
              {label}
            </Button>
          </div>
        </Section>
      )}

      <ConfirmDialog
        open={confirming}
        onClose={() => setConfirming(false)}
        title="Confirm the refunds"
        confirmLabel={label}
        onConfirm={send}
        effect={
          <>
            <p>
              {live ? 'Customers get back ' : 'Test customers get back '}
              <strong>{returned}</strong>.
            </p>
            {takingBack > 0 && (
              <p>
                {takingBack === rows.length
                  ? 'The recipients of the split payments give their share back.'
                  : `In ${countOf(takingBack, 'row')} the recipients of the split payment give their share back.`}
              </p>
            )}
            <p>{live ? 'Money is returned through the providers. A refund that was made cannot be undone.' : 'This is test mode: no real money moves.'}</p>
          </>
        }
      />
    </>
  );
}

/** Problems of rows are shown with the rows. */
function createErrorText(e: unknown, refunds: boolean): string {
  const listed = serverProblems(e).size;
  if (listed === 0) return describeError(e) + (isApiError(e) && e.requestId ? ` (request ${e.requestId})` : '');
  const all = isApiError(e) && typeof e.details?.invalid_rows === 'number' ? e.details.invalid_rows : listed;
  const nothing = refunds ? 'Nothing was refunded.' : 'No links were created.';
  return `${nothing} ${countOf(all, 'row has', 'rows have')} a problem${all > listed ? `; the first ${listed} are marked above` : ', marked above'}.`;
}

function FileDrop({ onFile, error }: { onFile: (f: File | undefined) => void; error: string | null }) {
  const id = useId();
  const [over, setOver] = useState(false);
  const drag = (on: boolean) => (e: DragEvent) => {
    e.preventDefault();
    setOver(on);
  };
  return (
    <div
      className={`dropzone${over ? ' dropzone--over' : ''}`}
      onDragOver={drag(true)}
      onDragLeave={drag(false)}
      onDrop={(e) => {
        drag(false)(e);
        onFile(e.dataTransfer.files[0]);
      }}
    >
      <label htmlFor={id} className="field__label">
        CSV file
      </label>
      <input
        id={id}
        type="file"
        accept=".csv,.tsv,.txt,text/csv"
        aria-describedby={`${id}-hint${error ? ` ${id}-error` : ''}`}
        aria-invalid={error ? true : undefined}
        onChange={(e) => {
          onFile(e.target.files?.[0]);
          e.target.value = ''; // the same file can be chosen again, corrected
        }}
      />
      <p id={`${id}-hint`} className="field__hint">
        Choose a file or drop it here. It is read in your browser.
      </p>
      {error && (
        <p id={`${id}-error`} className="field__error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

function Columns({ type, currency }: { type: BatchType; currency: string }) {
  return (
    <details className="json-details columns-help">
      <summary>What goes in each column</summary>
      <Table
        caption="Columns of the file"
        captionHidden
        rows={COLUMNS[type]}
        rowKey={(c) => c.name}
        columns={[
          { header: 'Column', cell: (c) => <Mono>{c.name}</Mono> },
          { header: 'What to write', cell: (c) => c.help },
          { header: 'Example', cell: (c) => <Mono>{c.name === 'currency' ? currency : c.example}</Mono> },
        ]}
      />
      <p className="muted small">Columns can be in any order, and you can leave out those you do not need. The separator can be a comma, a semicolon or a tab.</p>
    </details>
  );
}

function PreviewTable({ type, rows, wrong }: { type: BatchType; rows: SheetRow[]; wrong: number }) {
  const [only, setOnly] = useState(false);
  const [page, setPage] = useState(1);
  const list = only && wrong > 0 ? rows.filter((r) => r.problems.length > 0) : rows;
  const pages = Math.max(1, Math.ceil(list.length / PAGE));
  const at = Math.min(page, pages);
  const dash = (v: string | undefined) => v || '—';

  const columns: Column<SheetRow>[] =
    type === 'refunds'
      ? [
          { header: 'Payment', cell: (r) => <Mono>{dash(r.cells.payment_id || r.cells.order_id)}</Mono> },
          { header: 'Amount', align: 'right', cell: (r) => (r.amount ? <Money amount={r.amount} currency={r.currency} /> : r.cells.amount || 'Everything left') },
          { header: 'Reason', cell: (r) => (r.cells.reason ? humanize(r.cells.reason.toLowerCase()) : '—'), priority: 'low' },
          { header: 'Refund reference', cell: (r) => dash(r.cells.refund_reference) },
          ...(rows.some(takesBack) ? [{ header: 'Transfers', cell: (r: SheetRow) => (takesBack(r) ? 'Taken back' : '—') }] : []),
        ]
      : [
          { header: 'Amount', align: 'right', cell: (r) => (r.amount ? <Money amount={r.amount} currency={r.currency} /> : dash(r.cells.amount)) },
          { header: 'Description', cell: (r) => dash(r.cells.description) },
          { header: 'Reference', cell: (r) => dash(r.cells.reference) },
          {
            header: 'Customer',
            cell: (r) => (
              <>
                {dash(r.cells.email || r.cells.phone)}
                {r.cells.email && r.cells.phone && <div className="muted small">{r.cells.phone}</div>}
              </>
            ),
          },
          { header: 'Expires on', cell: (r) => dash(r.cells.expires_on), priority: 'low' },
          { header: 'Max. uses', align: 'right', cell: (r) => dash(r.cells.max_uses), priority: 'low' },
        ];

  return (
    <>
      {wrong > 0 && <CheckboxField label="Show only the rows with a problem" checked={only} onChange={(e) => setOnly(e.target.checked)} />}
      <Table
        caption="Rows of the file"
        captionHidden
        rows={list.slice((at - 1) * PAGE, at * PAGE)}
        rowKey={(r) => String(r.number)}
        columns={[
          { header: 'Row', align: 'right', cell: (r) => r.number },
          ...columns,
          {
            header: 'Problem',
            cell: (r) =>
              r.problems.length === 0 ? (
                <span className="muted">None</span>
              ) : (
                r.problems.map((p) => (
                  <div key={p} className="field__error">
                    {p}
                  </div>
                ))
              ),
          },
        ]}
      />
      <Pagination page={at} hasPrev={at > 1} hasNext={at < pages} onPrev={() => setPage(at - 1)} onNext={() => setPage(at + 1)} label="Pages of rows" />
    </>
  );
}
