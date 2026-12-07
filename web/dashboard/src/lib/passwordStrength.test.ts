import { describe, expect, it } from 'vitest';
import { MAX_PASSWORD_LENGTH, passwordStrength } from './passwordStrength';

describe('passwordStrength', () => {
  it('counts characters, not UTF-16 units, and enforces 12–128', () => {
    expect(passwordStrength('')).toMatchObject({ score: 0, label: '', length: 0, tip: null });
    expect(passwordStrength('short pw')).toMatchObject({ score: 0, label: 'Too weak', length: 8 });
    expect(passwordStrength('short pw').tip).toMatch(/at least 12 characters/);
    expect(passwordStrength('🔐'.repeat(12)).length).toBe(12);
    const long = passwordStrength('x'.repeat(MAX_PASSWORD_LENGTH + 1));
    expect(long).toMatchObject({ score: 0, length: 129 });
    expect(long.tip).toMatch(/at most 128 characters/);
  });

  it('rates predictable passwords low and passphrases high', () => {
    expect(passwordStrength('aaaaaaaaaaaaaaaa').score).toBe(0);
    expect(passwordStrength('Password2025!').score).toBe(1);
    expect(passwordStrength('qwertyuiop123').score).toBe(1);
    expect(passwordStrength('my paymesh login!').score).toBe(1);
    expect(passwordStrength('violetanchor').score).toBe(1);
    expect(passwordStrength('Violet-Anchor-7').score).toBe(2);
    expect(passwordStrength('Violet-Anchor-77x').score).toBe(3);
    const phrase = passwordStrength('violet anchor drifting slowly');
    expect(phrase).toMatchObject({ score: 4, label: 'Strong', tip: null });
    expect(passwordStrength('violetanchordrift').tip).toMatch(/four or more unrelated words/);
  });
});
