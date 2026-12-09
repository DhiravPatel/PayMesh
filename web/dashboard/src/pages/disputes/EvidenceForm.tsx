import { useState } from 'react';
import type { ChangeEvent, FormEvent } from 'react';
import { ApiError, describeError } from '../../api/errors';
import { disputes, files as filesApi } from '../../api/endpoints';
import type { Dispute, DisputeAnswer, DisputeEvidenceRequest } from '../../api/types';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { SelectField, TextAreaField } from '../../components/Field';
import { Mono } from '../../components/Misc';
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

interface Attached {
  id: string;
  name?: string;
  type: string;
}

const MAX_FILE = 4 * 1024 * 1024;

/** Evidence text and files: saved as a draft, or sent to the provider for good. */
export function EvidenceForm({ dispute: d, answer }: { dispute: Dispute; answer: DisputeAnswer }) {
  const [text, setText] = useState(d.evidence?.evidence.explanation ?? '');
  const [attached, setAttached] = useState<Attached[]>(() =>
    (d.evidence?.file_ids ?? []).map((id) => ({ id, type: d.evidence?.file_types?.[id] ?? (answer.file_types.includes('other') ? 'other' : '') })),
  );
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
      ...is.filter((id) => !was.includes(id) && !list.some((f) => f.id === id)).map((id) => ({ id, type: now?.file_types?.[id] ?? '' })),
    ]);
    const other = newText !== oldText && newText !== text.trim() ? ` Their explanation, which yours replaces: “${newText || 'none'}”.` : '';
    return `Somebody else changed this evidence. Their files are now in the list.${other} Check it, then try again.`;
  };

  const otherFields = Object.entries(d.evidence?.evidence ?? {}).filter(([k]) => k !== 'explanation');
  const body = (submit: boolean): DisputeEvidenceRequest => ({
    evidence: { explanation: text.trim() || null },
    file_ids: attached.map((f) => f.id),
    file_types: Object.fromEntries(attached.filter((f) => f.type).map((f) => [f.id, f.type])),
    submit,
  });

  const addFile = async (e: ChangeEvent<HTMLInputElement>) => {
    const input = e.currentTarget;
    const file = input.files?.[0];
    if (!file) return;
    setError(null);
    if (file.size > MAX_FILE) {
      input.value = '';
      return setError('The file is larger than 4 MB.');
    }
    try {
      const { id } = await upload.mutateAsync(file);
      setAttached((list) => (list.some((f) => f.id === id) ? list : [...list, { id, name: file.name, type: '' }]));
    } catch (err) {
      setError(describeError(err));
    } finally {
      input.value = '';
    }
  };

  const problem = () => {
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

  return (
    <>
      <form onSubmit={review} className="form">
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
        {attached.length > 0 && (
          <ul className="evidence-files" aria-label="Evidence files">
            {attached.map((f, i) => (
              <li key={f.id}>
                <span className="evidence-files__name">{f.name ?? <Mono>{f.id}</Mono>}</span>
                <SelectField
                  label={`What file ${i + 1} shows`}
                  hideLabel
                  value={f.type}
                  placeholder="What does it show?"
                  options={answer.file_types.map((t) => ({ value: t, label: typeLabel(t) }))}
                  onChange={(e) => setAttached(attached.map((x) => (x.id === f.id ? { ...x, type: e.target.value } : x)))}
                />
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
          <input id="evidence-file" type="file" accept=".pdf,.png,.jpg,.jpeg" disabled={busy || attached.length >= 20} onChange={(e) => void addFile(e)} aria-describedby="evidence-file-hint" />
          <p id="evidence-file-hint" className="field__hint">
            PDF, PNG or JPEG, at most 4 MB each and {Math.floor(answer.max_file_bytes / 500_000) / 2} MB together.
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
            Your explanation and {attached.length === 1 ? '1 file' : `${attached.length} files`} go to {providerName(d.provider)}. You can do this once: nothing can be
            added later unless the provider asks for more. With many files this can take a minute.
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
      {!!ev?.file_ids.length && (
        <div>
          <h3>Files</h3>
          <ul>
            {ev.file_ids.map((id) => (
              <li key={id}>
                {typeLabel(ev.file_types?.[id] ?? 'other')} <Mono>{id}</Mono>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}
