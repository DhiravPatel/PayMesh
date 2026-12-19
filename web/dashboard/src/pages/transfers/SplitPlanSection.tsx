import { useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import type { TransferPlanItem } from '../../api/types';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { Section } from '../../components/Misc';
import { useApiMutation } from '../../lib/useApiMutation';
import { PlanTable } from './PlanViews';
import { SplitPlanEditor, useSplitPlan } from './SplitPlanEditor';
import { emptyPlanRow, planRowOf } from './plan';
import type { PlanRowDraft } from './plan';
import { useRecipients } from './transfer';

interface SplitPlanProps {
  plan: readonly TransferPlanItem[];
  currency: string;
  /** Saves another plan; null ends it. */
  save: (plan: TransferPlanItem[] | null, key: string) => Promise<unknown>;
  invalidate: string[][];
  /** The connection the payments are captured at, when it is fixed: only its recipients can be chosen. */
  connectionId?: string;
  /** The amount of each payment, when it is always the same. */
  amount?: number | null;
  /** Fixed amounts can be split off too, as every payment is of the same amount. */
  fixedAmounts?: boolean;
}

function EditDialog({ plan, currency, save, invalidate, connectionId, amount, fixedAmounts = false, onClose }: SplitPlanProps & { onClose: () => void }) {
  const [rows, setRows] = useState<PlanRowDraft[]>(() => (plan.length ? plan.map((it) => planRowOf(it, currency)) : [emptyPlanRow()]));
  const [tried, setTried] = useState(false);
  const check = useSplitPlan(rows, { currency, percentOnly: !fixedAmounts, amount: fixedAmounts ? amount : null });
  const m = useApiMutation({
    fn: (body: TransferPlanItem[], key) => save(body, key),
    invalidate,
    silentError: true,
    successMessage: 'Split plan saved.',
    onSuccess: onClose,
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (check.invalid) setTried(true);
    else m.mutate(check.body);
  };
  return (
    <Dialog open onClose={onClose} title={plan.length ? 'Edit split plan' : 'Split payments'} size="lg" busy={m.isPending} error={m.error}>
      <form onSubmit={submit} className="form">
        <SplitPlanEditor
          rows={rows}
          onChange={(r) => {
            setRows(r);
            if (m.isError) m.reset();
          }}
          check={check}
          currency={currency}
          percentOnly={!fixedAmounts}
          showMissing={tried}
          error={m.error}
          connectionId={connectionId}
        />
        <div className="form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={m.isPending}>
            Save split plan
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

/** The split plan of something that makes many payments (a subscription, a payment page or link): shown, changed and ended. */
export function SplitPlanSection({
  id,
  canEdit,
  about,
  none,
  effect,
  ...p
}: SplitPlanProps & {
  id: string;
  canEdit: boolean;
  /** Says when the plan applies; shown with a plan. */
  about: ReactNode;
  /** Shown without a plan. */
  none: ReactNode;
  /** What ending the plan does. */
  effect: ReactNode;
}) {
  const [dialog, setDialog] = useState<null | 'edit' | 'end'>(null);
  const split = p.plan.length > 0;
  const recipients = useRecipients(split);
  const end = useApiMutation({ fn: (_: 'end', key) => p.save(null, key), invalidate: p.invalidate, silentError: true, successMessage: 'Split plan ended.' });
  return (
    <Section
      title="Split plan"
      id={id}
      actions={
        canEdit && (
          <>
            <Button onClick={() => setDialog('edit')}>{split ? 'Edit split plan' : 'Split payments'}</Button>
            {split && <Button onClick={() => setDialog('end')}>Stop splitting</Button>}
          </>
        )
      }
    >
      <p className="muted small">{split ? about : none}</p>
      {split && <PlanTable items={p.plan} currency={p.currency} amount={p.amount} recipientName={recipients.name} caption="Transfers made from each payment" />}
      {dialog === 'edit' && <EditDialog {...p} onClose={() => setDialog(null)} />}
      <ConfirmDialog
        open={dialog === 'end'}
        onClose={() => setDialog(null)}
        title="Stop splitting"
        confirmLabel="Stop splitting"
        onConfirm={() => end.mutateAsync('end')}
        effect={<p>{effect}</p>}
      />
    </Section>
  );
}
