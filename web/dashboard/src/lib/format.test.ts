import { expect, it } from 'vitest';
import { dayIn, dayStart, formatPeriod, isoToLocalInput, localInputToIso } from './format';

it('starts and ends days in a time zone, also when the clocks change', () => {
  expect(dayStart('2026-12-05', 'Asia/Kolkata')).toBe('2026-12-04T18:30:00.000Z');
  expect(dayStart('2026-12-05', 'Asia/Kolkata', 1)).toBe('2026-12-05T18:30:00.000Z');
  expect(dayStart('2026-12-05', 'UTC')).toBe('2026-12-05T00:00:00.000Z');
  // 8 March 2026 has 23 hours in New York.
  expect(dayStart('2026-03-08', 'America/New_York')).toBe('2026-03-08T05:00:00.000Z');
  expect(dayStart('2026-03-08', 'America/New_York', 1)).toBe('2026-03-09T04:00:00.000Z');
  expect(dayStart('', 'UTC')).toBeUndefined();
  expect(dayIn('Asia/Kolkata', new Date('2026-12-04T18:30:00Z'))).toBe('2026-12-05');
});

it('shows a period without the end that is not included', () => {
  expect(formatPeriod('2026-12-04T18:30:00Z', '2026-12-05T18:30:00Z', 'Asia/Kolkata')).toMatch(/^[^–]*0?5[^–]*$/);
  expect(formatPeriod('2026-12-05T00:00:00Z', '2026-12-07T00:00:00Z', 'UTC')).toMatch(/0?5.*–.*0?6/);
});

it('turns a time into a datetime-local value and back', () => {
  expect(isoToLocalInput(null)).toBe('');
  expect(isoToLocalInput('nonsense')).toBe('');
  const local = isoToLocalInput('2026-12-20T10:30:45.123Z');
  expect(local).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/);
  expect(localInputToIso(local)).toBe('2026-12-20T10:30:00.000Z');
});
