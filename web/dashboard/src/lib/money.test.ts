import { describe, expect, it } from 'vitest';
import { amountHelp, currencyExponent, formatBps, formatMoney, formatMoneyCompact, minorToDecimalString, parseMajorToMinor, splitMinor } from './money';

describe('currencyExponent', () => {
  it('uses ISO 4217 exponents', () => {
    expect(currencyExponent('INR')).toBe(2);
    expect(currencyExponent('usd')).toBe(2);
    expect(currencyExponent('JPY')).toBe(0);
    expect(currencyExponent('KRW')).toBe(0);
    expect(currencyExponent('KWD')).toBe(3);
    expect(currencyExponent('BHD')).toBe(3);
    expect(currencyExponent('CLF')).toBe(4);
  });
});

describe('minorToDecimalString (integer arithmetic)', () => {
  it('splits minor units without floats', () => {
    expect(minorToDecimalString(250000, 'INR')).toBe('2500.00');
    expect(minorToDecimalString(5, 'INR')).toBe('0.05');
    expect(minorToDecimalString(1500, 'JPY')).toBe('1500');
    expect(minorToDecimalString(1234, 'KWD')).toBe('1.234');
    expect(minorToDecimalString(5, 'BHD')).toBe('0.005');
    expect(minorToDecimalString(-199, 'USD')).toBe('-1.99');
    // Values that are not exactly representable as binary floats when divided.
    expect(minorToDecimalString(1001, 'INR')).toBe('10.01');
    expect(minorToDecimalString(29, 'USD')).toBe('0.29');
  });

  it('handles amounts beyond Number.MAX_SAFE_INTEGER via string/bigint', () => {
    expect(minorToDecimalString('900719925474099312', 'INR')).toBe('9007199254740993.12');
    expect(minorToDecimalString(900719925474099312n, 'KWD')).toBe('900719925474099.312');
    expect(splitMinor('100', 'JPY')).toEqual({ negative: false, major: 100n, fraction: '' });
  });

  it('rejects non-integers', () => {
    expect(() => minorToDecimalString(10.5, 'INR')).toThrow(RangeError);
    expect(() => minorToDecimalString('1.5', 'INR')).toThrow(RangeError);
  });
});

describe('formatMoney', () => {
  it('formats INR with the Indian grouping in en-IN', () => {
    expect(formatMoney(25000000, 'INR', { locale: 'en-IN' })).toBe('₹2,50,000.00');
    expect(formatMoney(250000, 'INR', { locale: 'en-IN' })).toBe('₹2,500.00');
  });

  it('formats zero-, two- and three-decimal currencies', () => {
    expect(formatMoney(1500, 'JPY', { locale: 'en-US' })).toBe('¥1,500');
    expect(formatMoney(123456, 'USD', { locale: 'en-US' })).toBe('$1,234.56');
    expect(formatMoney(1234, 'KWD', { locale: 'en-US' })).toMatch(/^KWD\s1\.234$/);
    expect(formatMoney(1005, 'BHD', { locale: 'en-US' })).toMatch(/^BHD\s1\.005$/);
  });

  it('keeps exact fraction digits for large and float-unfriendly values', () => {
    expect(formatMoney('900719925474099399', 'USD', { locale: 'en-US' })).toBe('$9,007,199,254,740,993.99');
    expect(formatMoney(1001, 'INR', { locale: 'en-IN' })).toBe('₹10.01');
  });

  it('formats negatives, including sub-unit negatives', () => {
    expect(formatMoney(-12345, 'USD', { locale: 'en-US' })).toBe('-$123.45');
    expect(formatMoney(-5, 'USD', { locale: 'en-US' })).toBe('-$0.05');
  });

  it('uses the currency code display when requested and falls back for unknown codes', () => {
    expect(formatMoney(100, 'EUR', { locale: 'en-US', display: 'code' })).toMatch(/^EUR\s1\.00$/);
    expect(formatMoney(100, 'XYZ1', { locale: 'en-US' })).toBe('XYZ1 1.00');
  });

  it('renders an em dash for missing amounts', () => {
    expect(formatMoney(null, 'INR')).toBe('—');
    expect(formatMoney(undefined, 'INR')).toBe('—');
  });
});

describe('parseMajorToMinor', () => {
  it('parses user input with string arithmetic', () => {
    expect(parseMajorToMinor('2500', 'INR')).toBe(250000);
    expect(parseMajorToMinor('2,500.5', 'INR')).toBe(250050);
    expect(parseMajorToMinor('0.29', 'USD')).toBe(29);
    expect(parseMajorToMinor('1.005', 'KWD')).toBe(1005);
    expect(parseMajorToMinor('1500', 'JPY')).toBe(1500);
    expect(parseMajorToMinor('0.1', 'INR')).toBe(10);
  });

  it('rejects too many decimals and garbage', () => {
    expect(parseMajorToMinor('1.001', 'INR')).toBeNull();
    expect(parseMajorToMinor('10.5', 'JPY')).toBeNull();
    expect(parseMajorToMinor('-5', 'INR')).toBeNull();
    expect(parseMajorToMinor('abc', 'INR')).toBeNull();
    expect(parseMajorToMinor('', 'INR')).toBeNull();
  });

  it('takes commas only between groups of digits, never as a decimal comma', () => {
    for (const s of ['1234567.5', '1,234,567.5', '12,34,567.5', '1 234 567.5']) expect(parseMajorToMinor(s, 'EUR')).toBe(123456750);
    for (const s of ['12,50', '1,5', '1.234,56', '12 50', '1,2345', ',5', '1,,234']) expect(parseMajorToMinor(s, 'EUR')).toBeNull();
    expect(amountHelp('EUR')).toBe('Enter an amount in EUR, such as 12.50');
  });

  it('round-trips with minorToDecimalString', () => {
    for (const [v, c] of [[123456, 'INR'], [7, 'KWD'], [99, 'JPY'], [1, 'USD']] as const) {
      expect(parseMajorToMinor(minorToDecimalString(v, c), c)).toBe(v);
    }
  });
});

describe('formatBps', () => {
  it('formats basis points as a percentage without float division', () => {
    expect(formatBps(200)).toBe('2.00%');
    expect(formatBps(1800)).toBe('18.00%');
    expect(formatBps(5)).toBe('0.05%');
    expect(formatBps(0)).toBe('0.00%');
  });
});

describe('formatMoneyCompact', () => {
  it('shortens axis labels in major units', () => {
    expect(formatMoneyCompact(150000000, 'USD', 'en-US')).toBe('$1.5M');
    expect(formatMoneyCompact(-250000, 'USD', 'en-US')).toBe('-$2.5K');
    expect(formatMoneyCompact(1200, 'JPY', 'en-US')).toBe('¥1.2K');
    expect(formatMoneyCompact(0, 'INR', 'en-US')).toBe('₹0');
  });
});
