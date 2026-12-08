import type { MandateInput } from '../api/endpoints';

/** The methods providers offer recurring payments for, and the one currency some of them take. */
export const MANDATE_METHODS: Record<string, { label: string; method: MandateInput['method']; currency?: string }> = {
  upi: { label: 'UPI AutoPay', method: { type: 'upi' }, currency: 'INR' },
  card: { label: 'Card', method: { type: 'card' } },
  sepa_debit: { label: 'SEPA direct debit', method: { type: 'international_apm', apm: { type: 'sepa_debit' } }, currency: 'EUR' },
};
