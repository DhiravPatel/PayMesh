import { useState } from 'react';
import type { ChangeEvent, FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { ApiError, describeError } from '../../api/errors';
import { disputes, files as filesApi } from '../../api/endpoints';
import type { Dispute, DisputeAnswer, DisputeDefenseReason, DisputeEvidenceRequest } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { SelectField, TextAreaField } from '../../components/Field';
import { Callout, Mono } from '../../components/Misc';
import { QueryState } from '../../components/States';
import { formatCount, humanize } from '../../lib/format';
import { useApiMutation } from '../../lib/useApiMutation';

const TYPE_LABELS: Record<string, string> = {
  receipt: 'Receipt or invoice',
  shipping: 'Proof of shipping or delivery',
  service: 'Proof that the service was provided',
  activity_log: 'Proof that the customer used it',
  customer_communication: 'Messages with the customer',
  refund: 'Proof of refund',
  refund_policy: 'Refund policy',
  cancellation: 'Proof about a cancellation',
  terms: 'Terms and conditions',
  explanation: 'Explanation letter',
  withdrawal: 'Customer’s withdrawal letter',
  duplicate: 'Proof of two separate purchases',
  other: 'Other',
};
const typeLabel = (t: string) => TYPE_LABELS[t] ?? humanize(t);

/** The provider name as merchants know it. */
export const providerName = (code: string) =>
  ({ adyen: 'Adyen', cashfree: 'Cashfree', payu: 'PayU', phonepe: 'PhonePe', razorpay: 'Razorpay', sandbox: 'the sandbox', stripe: 'Stripe' })[code] ?? humanize(code);

/** A provider code such as `GoodsOrServicesProvided` or `supply_defense_material`, in words. */
export const codeLabel = (code: string) => humanize(code.replace(/([a-z0-9])([A-Z])/g, '$1 $2').toLowerCase());

const REQUIREMENTS: Record<string, string> = {
  required: 'Required, one file',
  one_or_more: 'Required, one or more files',
  optional: 'Optional, one file',
  alternative: 'Alternative',
};

/** The file formats PayMesh takes for evidence, and the extensions the file picker offers for each. */
const FORMATS: { type: string; name: string; ext: string }[] = [
  { type: 'application/pdf', name: 'PDF', ext: '.pdf' },
  { type: 'image/png', name: 'PNG', ext: '.png' },
  { type: 'image/jpeg', name: 'JPEG', ext: '.jpg,.jpeg' },
];

const orList = (names: string[]) => (names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} or ${names[names.length - 1]}`);

interface Attached {
  id: string;
  name?: string;
  type: string;
  /** The provider's document type, where the provider has defence reasons. */
  doc: string;
}

const MAX_FILE = 4 * 1024 * 1024;

/** What a defence reason still misses or has too much of, or null. */
function reasonProblem(reason: DisputeDefenseReason, attached: Attached[], provider: string): string | null {
  for (const doc of reason.documents) {
    const n = attached.filter((f) => f.doc === doc.code).length;
    if (n === 0 && !doc.available && !reason.satisfied && (doc.requirement === 'required' || doc.requirement === 'one_or_more'))
      return `${provider} needs a file of type “${codeLabel(doc.code)}” for this defence reason.`;
    if (n > 1 && (doc.requirement === 'required' || doc.requirement === 'optional')) return `${provider} takes one file of type “${codeLabel(doc.code)}”.`;
  }
  return null;
}

/** Evidence text and files: saved as a draft, or sent to the provider for good. */
export function EvidenceForm({ dispute: d, answer }: { dispute: Dispute; answer: DisputeAnswer }) {
  const withReasons = !!answer.defense_reasons;
  const noText = !!answer.no_text;
  const provider = providerName(d.provider);
  const [text, setText] = useState(noText ? '' : (d.evidence?.evidence.explanation ?? ''));
  const [attached, setAttached] = useState<Attached[]>(() =>
    (d.evidence?.file_ids ?? []).map((id) => ({
      id,
      type: d.evidence?.file_types?.[id] ?? (answer.file_types.includes('other') ? 'other' : ''),
      doc: d.evidence?.document_types?.[id] ?? '',
    })),
  );
  const [reasonCode, setReasonCode] = useState(d.evidence?.defense_reason ?? '');
  const reasons = useQuery({ queryKey: ['disputes', 'defense_reasons', d.id], queryFn: () => disputes.defenseReasons(d.id), enabled: withReasons });
  const reasonList = reasons.data?.data ?? [];
  const reason = reasonList.find((r) => r.code === reasonCode);
  const contentTypes = answer.content_types ?? [];
  const taken = FORMATS.filter((f) => contentTypes.includes(f.type));
  const formats = contentTypes.length && taken.length ? taken : FORMATS;
  const [error, setError] = useState<string | null>(null);
  const [confirm, setConfirm] = useState(false);
  const [base, setBase] = useState(d.evidence); // what this form started from
  const upload = useApiMutation({ fn: (f: File, key) => filesApi.upload(f, 'dispute_evidence', key), silentError: true });
  const send = useApiMutation({
    fn: async (body: DisputeEvidenceRequest, key) => {
      const now = (await disputes.get(d.id)).evidence;
      const note = colleague(now, body);
      if (note) throw new ApiError(422, { message: note });
      const saved = await disputes.submitEvidence(d.id, body, key);
      setBase(saved.evidence);
      return saved;
    },
    invalidate: [['disputes']],
    silentError: true,
    successMessage: (_, body) => (body.submit ? 'Evidence sent to the provider.' : 'Draft saved. Nothing was sent yet.'),
  });

  /** Saving replaces the files and the explanation: take over what somebody else saved meanwhile, and let the user look at it first. */
  const colleague = (now: Dispute['evidence'], body: DisputeEvidenceRequest): string | null => {
    const [was, is] = [base?.file_ids ?? [], now?.file_ids ?? []];
    const [oldText, newText] = [base?.evidence.explanation ?? '', now?.evidence.explanation ?? ''];
    const same = (explanation: string, files: string[]) => explanation === newText && files.length === is.length && files.every((id) => is.includes(id));
    // The same as this form: an earlier save whose answer got lost.
    if (same(oldText, was) || same(text.trim(), body.file_ids ?? [])) return null;
    setBase(now);
    setAttached((list) => [
      ...list.filter((f) => is.includes(f.id) || !was.includes(f.id)),
      ...is
        .filter((id) => !was.includes(id) && !list.some((f) => f.id === id))
        .map((id) => ({ id, type: now?.file_types?.[id] ?? '', doc: now?.document_types?.[id] ?? '' })),
    ]);
    const other = newText !== oldText && newText !== text.trim() ? ` Their explanation, which yours replaces: “${newText || 'none'}”.` : '';
    return `Somebody else changed this evidence. Their files are now in the list.${other} Check it, then try again.`;
  };

  const otherFields = Object.entries(d.evidence?.evidence ?? {}).filter(([k]) => k !== 'explanation');
  // A provider that takes documents only refuses any text: the form removes what was saved.
  const savedText = Object.keys(base?.evidence ?? {});
  const body = (submit: boolean): DisputeEvidenceRequest => {
    if (!withReasons && !noText)
      return {
        evidence: { explanation: text.trim() || null },
        file_ids: attached.map((f) => f.id),
        file_types: Object.fromEntries(attached.filter((f) => f.type).map((f) => [f.id, f.type])),
        submit,
      };
    return {
      ...(noText ? (savedText.length ? { evidence: Object.fromEntries(savedText.map((k) => [k, null])) } : {}) : { evidence: { explanation: text.trim() || null } }),
      file_ids: attached.map((f) => f.id),
      ...(withReasons
        ? { defense_reason: reasonCode, document_types: Object.fromEntries(attached.filter((f) => f.doc).map((f) => [f.id, f.doc])) }
        : { file_types: Object.fromEntries(attached.filter((f) => f.type).map((f) => [f.id, f.type])) }),
      submit,
    };
  };

  const chooseReason = (code: string) => {
    setReasonCode(code);
    const docs = reasonList.find((r) => r.code === code)?.documents.map((x) => x.code) ?? [];
    setAttached((list) => list.map((f) => (docs.includes(f.doc) ? f : { ...f, doc: '' })));
  };

  const addFile = async (e: ChangeEvent<HTMLInputElement>) => {
    const input = e.currentTarget;
    const file = input.files?.[0];
    if (!file) return;
    setError(null);
    if (file.size > MAX_FILE) {
      input.value = '';
      return setError('The file is larger than 4 MB.');
    }
    if (contentTypes.length && file.type && !formats.some((f) => f.type === file.type)) {
      input.value = '';
      return setError(`${provider} takes ${orList(formats.map((f) => f.name))} files only.`);
    }
    try {
      const { id } = await upload.mutateAsync(file);
      setAttached((list) => (list.some((f) => f.id === id) ? list : [...list, { id, name: file.name, type: '', doc: '' }]));
    } catch (err) {
      setError(describeError(err));
    } finally {
      input.value = '';
    }
  };

  const problem = () => {
    if (withReasons) {
      if (!reasonCode) return 'Choose a defence reason.';
      if (!reason) return reasons.isPending ? 'The defence reasons are still loading.' : `${provider} no longer offers this defence reason: choose another.`;
      if (attached.some((f) => !f.doc)) return 'Choose the document type of each file.';
      return reasonProblem(reason, attached, provider);
    }
    if (noText) {
      if (!attached.length) return `${provider} takes documents only: add a file.`;
      if (attached.some((f) => !f.type)) return 'Choose what each file shows.';
      const types = attached.map((f) => f.type);
      if (answer.one_file_per_type && new Set(types).size < types.length) return `${provider} takes one file of each type.`;
      return null;
    }
    if (!text.trim() && !attached.length && !otherFields.length) return 'Write an explanation or add a file first.';
    if (answer.file_required && !attached.length) return `${providerName(d.provider)} needs at least one document.`;
    if (attached.some((f) => !f.type)) return 'Choose what each file shows.';
    const types = attached.map((f) => f.type);
    if (answer.one_file_per_type && new Set(types).size < types.length) return `${providerName(d.provider)} takes one file of each type.`;
    return null;
  };

  const review = (e: FormEvent) => {
    e.preventDefault();
    const p = problem();
    setError(p);
    if (!p) setConfirm(true);
  };
  const saveDraft = () => {
    setError(null);
    send.mutate(body(false), { onError: (err) => setError(describeError(err)) });
  };
  const busy = send.isPending || upload.isPending;

  const fileCount = attached.length === 1 ? '1 file' : `${attached.length} files`;
  const docOptions = (reason?.documents ?? []).map((x) => ({ value: x.code, label: codeLabel(x.code) }));

  return (
    <>
      <form onSubmit={review} className="form">
        {noText ? (
          <Callout tone="info">
            {provider} takes documents only, no text. Put your explanation in a PDF and add it as a file.
            {savedText.length > 0 && ` The text saved earlier (${savedText.map(humanize).join(', ')}) is removed when you save.`}
          </Callout>
        ) : (
          <>
            <TextAreaField
              label="Explanation"
              hint={`What was sold, how it was delivered, and why the payment is valid. No card numbers. At most ${formatCount(Math.min(answer.max_text, 20000))} characters.`}
              rows={8}
              maxLength={Math.min(answer.max_text, 20000)}
              value={text}
              onChange={(e) => setText(e.target.value)}
            />
            {otherFields.length > 0 && (
              <p className="field__hint">Also saved through the API and sent with it: {otherFields.map(([k]) => humanize(k)).join(', ')}.</p>
            )}
          </>
        )}
        {withReasons && (
          <QueryState query={reasons} loadingLabel="Loading defence reasons…" isEmpty={reasonList.length === 0} empty={<p>{provider} offers no defence reason for this dispute. Answer in {provider}’s dashboard.</p>}>
            <SelectField
              label="Defence reason"
              hint={`${provider} decides which documents each reason needs.`}
              value={reasonCode}
              placeholder="Choose a reason…"
              options={reasonList.map((r) => ({ value: r.code, label: codeLabel(r.code) }))}
              onChange={(e) => chooseReason(e.target.value)}
            />
            {reasonCode && !reason && <p className="form-error">{provider} no longer offers the saved reason “{codeLabel(reasonCode)}”. Choose another.</p>}
            {reason && (
              <div className="defense-docs">
                {reason.satisfied && <Callout tone="info">{provider} already has what this reason needs. Files are optional.</Callout>}
                {reason.documents.length > 0 && (
                  <ul aria-label="Documents for this reason">
                    {reason.documents.map((x) => (
                      <li key={x.code}>
                        <span className="defense-docs__name">{codeLabel(x.code)}</span>
                        <Badge tone={x.requirement === 'required' || x.requirement === 'one_or_more' ? 'warning' : 'neutral'}>{REQUIREMENTS[x.requirement] ?? humanize(x.requirement)}</Badge>
                        {x.available && <Badge tone="success">{provider} already has one</Badge>}
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            )}
          </QueryState>
        )}
        {attached.length > 0 && (
          <ul className="evidence-files" aria-label="Evidence files">
            {attached.map((f, i) => (
              <li key={f.id}>
                <span className="evidence-files__name">{f.name ?? <Mono>{f.id}</Mono>}</span>
                {withReasons ? (
                  <SelectField
                    label={`Document type of file ${i + 1}`}
                    hideLabel
                    value={docOptions.some((o) => o.value === f.doc) ? f.doc : ''}
                    placeholder={reason ? 'Which document is it?' : 'Choose a defence reason first'}
                    disabled={!reason}
                    options={docOptions}
                    onChange={(e) => setAttached(attached.map((x) => (x.id === f.id ? { ...x, doc: e.target.value } : x)))}
                  />
                ) : (
                  <SelectField
                    label={`What file ${i + 1} shows`}
                    hideLabel
                    value={f.type}
                    placeholder="What does it show?"
                    options={answer.file_types.map((t) => ({ value: t, label: typeLabel(t) }))}
                    onChange={(e) => setAttached(attached.map((x) => (x.id === f.id ? { ...x, type: e.target.value } : x)))}
                  />
                )}
                <Button size="sm" onClick={() => setAttached(attached.filter((x) => x.id !== f.id))} aria-label={`Remove file ${i + 1}`}>
                  Remove
                </Button>
              </li>
            ))}
          </ul>
        )}
        <div className="field">
          <label htmlFor="evidence-file" className="field__label">
            Add a file{answer.file_required && ' (at least one is needed)'}
          </label>
          <input
            id="evidence-file"
            type="file"
            accept={formats.map((f) => f.ext).join(',')}
            disabled={busy || attached.length >= 20}
            onChange={(e) => void addFile(e)}
            aria-describedby="evidence-file-hint"
          />
          <p id="evidence-file-hint" className="field__hint">
            {contentTypes.length ? `${provider} takes ${orList(formats.map((f) => f.name))} files only` : 'PDF, PNG or JPEG'}, at most 4 MB each and{' '}
            {Math.floor(answer.max_file_bytes / 500_000) / 2} MB together.
          </p>
        </div>
        {error && <p className="form-error" role="alert">{error}</p>}
        <div className="form-actions">
          <Button onClick={saveDraft} disabled={busy}>
            Save draft
          </Button>
          <Button type="submit" variant="primary" loading={busy}>
            Send to provider…
          </Button>
        </div>
      </form>
      <ConfirmDialog
        open={confirm}
        onClose={() => setConfirm(false)}
        title="Send evidence"
        tone="primary"
        confirmLabel="Send evidence"
        onConfirm={() => send.mutateAsync(body(true))}
        effect={
          <p>
            {withReasons || noText
              ? `PayMesh sends ${[withReasons ? `the defence reason “${codeLabel(reasonCode)}”` : '', attached.length ? fileCount : ''].filter(Boolean).join(' and ')} to ${provider}.`
              : `Your explanation and ${fileCount} go to ${provider}.`}{' '}
            You can do this once: nothing can be added later unless the provider asks for more. With many files this can take a minute.
          </p>
        }
      />
    </>
  );
}

/** Evidence that was saved or sent, read-only. */
export function EvidenceSummary({ dispute: d }: { dispute: Dispute }) {
  const ev = d.evidence;
  return (
    <div className="evidence-summary">
      {Object.entries(ev?.evidence ?? {}).map(([k, v]) => (
        <div key={k}>
          <h3>{humanize(k)}</h3>
          <p>{v}</p>
        </div>
      ))}
      {ev?.defense_reason && (
        <div>
          <h3>Defence reason</h3>
          <p>{codeLabel(ev.defense_reason)}</p>
        </div>
      )}
      {!!ev?.file_ids.length && (
        <div>
          <h3>Files</h3>
          <ul>
            {ev.file_ids.map((id) => (
              <li key={id}>
                {ev.document_types?.[id] ? codeLabel(ev.document_types[id]) : typeLabel(ev.file_types?.[id] ?? 'other')} <Mono>{id}</Mono>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}
