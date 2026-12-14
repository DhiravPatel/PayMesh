/** Coupon helpers: the discount as the server works it out (internal/subscriptions/coupons.go), and plain labels. */
import type { Coupon, CouponUse } from '../api/types';
import { bpsToPercent } from './invoices';
import { formatMoney } from './money';

/** The discount on a payment of `price`: percent_off rounded half up, never more than the price. */
export function couponOff(c: Coupon, price: number): number {
  if (c.amount_off !== undefined) return Math.min(c.amount_off, price);
  return Number((BigInt(price) * BigInt(c.percent_off ?? 0) * 2n + 10000n) / 20000n);
}

/** "10% off", "₹50.00 off". */
export function couponValue(c: Coupon): string {
  return c.amount_off !== undefined ? `${formatMoney(c.amount_off, c.currency ?? null)} off` : `${bpsToPercent(c.percent_off ?? 0)}% off`;
}

/** How many payments it reduces: "the next payment", "3 payments", "every payment". */
export function couponDuration(c: Coupon): string {
  if (c.duration === 'once') return 'the next payment';
  if (c.duration === 'repeating') return `${c.duration_periods} ${c.duration_periods === 1 ? 'payment' : 'payments'}`;
  return 'every payment';
}

/** Payments a subscription's coupon still reduces. */
export function periodsLeft(n?: number): string {
  return n === undefined ? 'Every payment' : n === 1 ? 'The next payment' : `The next ${n} payments`;
}

/** A coupon code as the API takes it (stored in capitals). */
export const COUPON_CODE = /^[A-Za-z0-9][A-Za-z0-9_-]{2,39}$/;

/** Where a coupon can be used, as the form offers it. */
export const COUPON_USES: { value: CouponUse; label: string }[] = [
  { value: 'subscriptions', label: 'Subscriptions' },
  { value: 'payment_pages', label: 'Payment pages' },
];

/** Where it can be used; a coupon from before payment pages took codes is for subscriptions. */
export function couponUses(c: Coupon): string[] {
  return c.applies_to?.length ? c.applies_to : ['subscriptions'];
}

/** "Subscriptions, payment pages". */
export function couponUsesLabel(c: Coupon): string {
  const labels = couponUses(c).map((u) => COUPON_USES.find((x) => x.value === u)?.label ?? u);
  return labels.map((l, i) => (i === 0 ? l : l.toLowerCase())).join(', ');
}
