import { useState } from 'react';
import type { FormEvent } from 'react';
import { paymentPages } from '../../api/endpoints';
import type { PaymentPageOrder } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { formatCount } from '../../lib/format';
import { useApiMutation } from '../../lib/useApiMutation';

/** How many of each line can still go back into stock. */
export const restockable = (o: PaymentPageOrder) =>
  o.status === 'paid' ? o.lines.map((l) => ({ ...l, left: l.quantity - (l.restocked ?? 0) })).filter((l) => l.left > 0) : [];

/**
 * Puts items of a paid order back into stock, for example after a refund, so the page can sell them again. Each line
 * starts at what is left of it; the order and its payment do not change.
 */
export function RestockDialog({ order, onClose }: { order: PaymentPageOrder; onClose: () => void }) {
  const lines = restockable(order);
  const [qty, setQty] = useState<Record<string, string>>(() => Object.fromEntries(lines.map((l) => [l.item_id, String(l.left)])));
  const errors = Object.fromEntries(
    lines.map((l) => {
      const v = qty[l.item_id] ?? '';
      const n = Number(v);
      return [l.item_id, v === '' || (Number.isInteger(n) && n >= 0 && n <= l.left) ? null : `Enter 0 to ${l.left}`];
    }),
  );
  const chosen = lines.map((l) => ({ item_id: l.item_id, quantity: Number(qty[l.item_id] || 0) })).filter((l) => l.quantity > 0);
  const valid = Object.values(errors).every((e) => e === null) && chosen.length > 0;
  const restock = useApiMutation({
    fn: (body: { item_id: string; quantity: number }[], key) => paymentPages.restock(order.id, body, key),
    invalidate: [['payment_pages']],
    silentError: true,
    successMessage: 'Items are back in stock.',
    onSuccess: onClose,
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (valid) restock.mutate(chosen);
  };
  return (
    <Dialog open onClose={onClose} title="Return items to stock" busy={restock.isPending} error={restock.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Return items to stock">
        <p className="muted small">
          The page can sell these again. The order and its payment do not change: refund the payment separately if you have not.
        </p>
        {lines.map((l) => (
          <TextField
            key={l.item_id}
            label={l.name}
            hint={`${formatCount(l.quantity)} ordered${l.restocked ? `, ${formatCount(l.restocked)} back already` : ''}.`}
            inputMode="numeric"
            value={qty[l.item_id] ?? ''}
            onChange={(e) => setQty({ ...qty, [l.item_id]: e.target.value })}
            error={errors[l.item_id]}
          />
        ))}
        <div className="form-actions">
          <Button onClick={onClose} disabled={restock.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={restock.isPending} disabled={!valid}>
            Return to stock
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
