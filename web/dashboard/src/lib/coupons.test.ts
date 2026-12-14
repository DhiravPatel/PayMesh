import { expect, it } from 'vitest';
import type { Coupon } from '../api/types';
import { couponDuration, couponOff, couponUsesLabel, couponValue, periodsLeft } from './coupons';

const base: Coupon = { id: 'cpn_1', object: 'coupon', name: 'Welcome', duration: 'once', times_redeemed: 0, active: true, created_at: '2026-12-01T00:00:00Z' };

it('works out the discount as the server does', () => {
  const ten = { ...base, percent_off: 1000 };
  expect(couponOff(ten, 49900)).toBe(4990);
  expect(couponOff(ten, 5)).toBe(1); // 0.5 rounds up
  expect(couponOff(ten, 4)).toBe(0);
  expect(couponOff({ ...base, percent_off: 10000 }, 49900)).toBe(49900);
  expect(couponOff({ ...base, amount_off: 60000, currency: 'INR' }, 49900)).toBe(49900); // never more than the price
  expect(couponOff({ ...base, amount_off: 5000, currency: 'INR' }, 49900)).toBe(5000);
});

it('describes a coupon in plain words', () => {
  expect(`${couponValue({ ...base, percent_off: 1250 })} ${couponDuration(base)}`).toBe('12.5% off the next payment');
  expect(couponValue({ ...base, amount_off: 5000, currency: 'INR' })).toMatch(/50\.00 off$/);
  expect(couponDuration({ ...base, duration: 'repeating', duration_periods: 3 })).toBe('3 payments');
  expect(couponDuration({ ...base, duration: 'forever' })).toBe('every payment');
  expect([periodsLeft(undefined), periodsLeft(1), periodsLeft(2)]).toEqual(['Every payment', 'The next payment', 'The next 2 payments']);
});

it('says where a coupon can be used; one from before payment pages is for subscriptions', () => {
  expect(couponUsesLabel(base)).toBe('Subscriptions');
  expect(couponUsesLabel({ ...base, applies_to: ['payment_pages'] })).toBe('Payment pages');
  expect(couponUsesLabel({ ...base, applies_to: ['subscriptions', 'payment_pages'] })).toBe('Subscriptions, payment pages');
});
