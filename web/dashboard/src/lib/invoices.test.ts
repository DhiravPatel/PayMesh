import { describe, expect, it } from 'vitest';
import type { InvoicingSettings } from '../api/types';
import { PLACES, STATES, bpsToPercent, checkInvoicing, cleanAddress, formatDay, percentToBps, stateCode, sumAmounts, validGstin } from './invoices';
import { fromForm, toForm } from '../pages/settings/InvoicingSetting';
import { lineInput } from '../pages/invoices/InvoiceForm';

describe('percent and basis points', () => {
  it('converts typed percentages without floats', () => {
    expect(percentToBps('18')).toBe(1800);
    expect(percentToBps('2.5')).toBe(250);
    expect(percentToBps('0.25')).toBe(25);
    expect(percentToBps(' 12 %')).toBe(1200);
    expect(percentToBps('100')).toBe(10000);
    expect(percentToBps('0')).toBe(0);
    for (const bad of ['', '100.01', '101', '-5', '1.234', 'abc', '1,5']) expect(percentToBps(bad)).toBeNull();
  });
  it('writes basis points as short percentages', () => {
    expect([1800, 250, 25, 5, 1, 10, 1805, 0, 10000].map(bpsToPercent)).toEqual(['18', '2.5', '0.25', '0.05', '0.01', '0.1', '18.05', '0', '100']);
    for (const bps of [0, 1, 99, 250, 1234, 9999]) expect(percentToBps(bpsToPercent(bps))).toBe(bps);
  });
});

describe('GST', () => {
  it('checks GSTIN check digits and states', () => {
    expect(validGstin('27AAPFU0939F1ZV')).toBe(true);
    expect(validGstin('29AAGCB7383J1Z4')).toBe(true);
    expect(validGstin('27AAPFU0939F1ZW')).toBe(false); // check digit
    expect(validGstin('99AAPFU0939F1ZV')).toBe(false); // no such state
    expect(validGstin('27aapfu0939f1zv')).toBe(false);
    expect(validGstin('27AAPFU0939F1Z')).toBe(false);
  });
  it('finds states like the server', () => {
    expect(stateCode('Maharashtra')).toBe('27');
    expect(stateCode('MH')).toBe('27');
    expect(stateCode('IN-KA')).toBe('29');
    expect(stateCode('27')).toBe('27');
    expect(stateCode('  tamil   nadu ')).toBe('33');
    expect(stateCode('Andaman & Nicobar Islands')).toBe('35');
    expect(stateCode('96')).toBe('');
    expect(stateCode('Bavaria')).toBe('');
    expect(STATES).toHaveLength(36);
    expect(STATES[0]).toEqual({ code: '01', name: 'Jammu and Kashmir' });
    expect(PLACES.at(-1)).toEqual({ code: '96', name: 'Other countries' });
  });
  it('formats issue dates the same in every time zone', () => {
    expect(formatDay('2026-12-09')).toMatch(/09/);
    expect(formatDay(undefined)).toBe('—');
  });
  it('drops empty address parts', () => {
    expect(cleanAddress({ line1: ' 1 MG Road ', city: '', country: 'in' })).toEqual({ line1: '1 MG Road', country: 'IN' });
    expect(cleanAddress({ line1: ' ' })).toBeUndefined();
  });
  it('adds up money and refuses a missing amount', () => {
    expect(sumAmounts([100, 250])).toBe(350);
    expect(sumAmounts([100, null])).toBeNull();
  });
});

const IN: InvoicingSettings = { legal_name: 'Acme Pvt Ltd', address: { line1: '1 MG Road', city: 'Pune', state: 'Maharashtra', country: 'IN' }, tax_id: '27AAPFU0939F1ZV', tax_rate: 1800, code: '9983' };

describe('invoicing settings (tenant Invoicing.check)', () => {
  it('accepts a complete Indian setting', () => expect(checkInvoicing(IN)).toBeNull());
  it.each([
    [{ legal_name: ' ' }, 'legal_name'],
    [{ address: { country: 'IN' } }, 'line1'],
    [{ address: { line1: 'x', country: 'India' } }, 'address'],
    [{ tax_rate: 10001 }, 'tax_rate'],
    [{ tax_id: '27AAPFU0939F1ZW' }, 'tax_id'],
    [{ tax_id: undefined, tax_rate: 0, address: { line1: 'x', country: 'IN', state: 'Nowhere' } }, 'state'],
    [{ tax_id: undefined }, 'tax_rate'],
    [{ code: undefined }, 'code'],
    [{ code: '99' }, 'code'],
    [{ prefix: 'INVOICE' }, 'prefix'],
    [{ prefix: 'CN' }, 'prefix'],
    [{ note: 'x'.repeat(501) }, 'text'],
  ] as [Partial<InvoicingSettings>, string][])('refuses %j', (change, field) => {
    expect(checkInvoicing({ ...IN, ...change })?.field).toBe(field);
  });
  it('needs neither state nor code abroad', () => {
    expect(checkInvoicing({ legal_name: 'Acme GmbH', address: { line1: 'Hauptstr. 1', country: 'DE' }, tax_id: 'DE123456789', tax_name: 'VAT', tax_rate: 1900 })).toBeNull();
  });
  it('turns the form into basis points and back', () => {
    const f = toForm(IN);
    expect(f.rate).toBe('18');
    expect(fromForm({ ...f, rate: '12.5', foreign_rate: '0', prefix: 'inv' })).toEqual({
      value: { ...IN, tax_rate: 1250, foreign_tax_rate: 0, prefix: 'INV' },
    });
    expect(fromForm({ ...f, rate: '18%%' })).toMatchObject({ field: 'tax_rate' });
    expect(fromForm({ ...f, foreign_rate: 'zero' })).toMatchObject({ field: 'foreign_rate' });
    expect(fromForm({ ...f, prefix: 'CN' })).toMatchObject({ field: 'prefix' });
  });
});

describe('invoice lines', () => {
  it('reads amounts in major units and rates as percentages', () => {
    expect(lineInput({ description: ' Shoes ', code: '6403', quantity: '2', unit: 'PRS', amount: '1,180.50', rate: '18' }, 'INR')).toEqual({
      line: { description: 'Shoes', code: '6403', quantity: 2, unit: 'PRS', amount: 118050, tax_rate: 1800 },
    });
    expect(lineInput({ description: 'Fee', code: '', quantity: '', unit: '', amount: '5', rate: '' }, 'JPY')).toEqual({ line: { description: 'Fee', amount: 5 } });
    expect(lineInput({ description: 'Fee', code: '', quantity: '', unit: '', amount: '5.5', rate: '' }, 'JPY').error?.field).toBe('amount');
    expect(lineInput({ description: 'Fee', code: '', quantity: '0', unit: '', amount: '5', rate: '' }, 'INR').error?.field).toBe('quantity');
    expect(lineInput({ description: 'Fee', code: '', quantity: '', unit: '', amount: '5', rate: '120' }, 'INR').error?.field).toBe('rate');
    expect(lineInput({ description: '', code: '', quantity: '', unit: '', amount: '5', rate: '' }, 'INR').error?.field).toBe('description');
  });
});
