import { describe, expect, it } from 'vitest';
import { humanize } from './format';
import { emptyPolicy, samePolicy } from './policy';

describe('samePolicy', () => {
  it('ignores key order and an empty description, and sees real changes', () => {
    const local = emptyPolicy('p');
    const stored = { fallback: local.fallback, rules: [], name: 'p', defaults: local.defaults };
    expect(samePolicy(local, stored)).toBe(true);
    expect(samePolicy(local, { ...stored, name: 'q' })).toBe(false);
    expect(samePolicy({ ...local, description: 'x' }, stored)).toBe(false);
  });
});

describe('humanize', () => {
  it('writes acronyms in capitals', () => {
    expect(humanize('upi')).toBe('UPI');
    expect(humanize('requires_customer_action')).toBe('Requires customer action');
  });
});
