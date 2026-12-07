import { describe, expect, it } from 'vitest';
import { normalizeRecoveryCode, recoveryCodesText } from './recoveryCodes';

describe('recovery codes', () => {
  it('accepts any case, spaces and hyphens, and maps the letters that are never used', () => {
    expect(normalizeRecoveryCode('ABCD-EFGH-JKMN-PQRS')).toBe('ABCD-EFGH-JKMN-PQRS');
    expect(normalizeRecoveryCode('  abcd efgh jkmn pqrs ')).toBe('ABCD-EFGH-JKMN-PQRS');
    expect(normalizeRecoveryCode('abcdefghjkmnpqrs')).toBe('ABCD-EFGH-JKMN-PQRS');
    // O is read as 0, I and L as 1 (Crockford base32 has none of them).
    expect(normalizeRecoveryCode('0O1I-LEFG-HJKM-NPQR')).toBe('0011-1EFG-HJKM-NPQR');
  });

  it('refuses anything that cannot be a code', () => {
    for (const s of ['', 'ABCD-EFGH', 'ABCD-EFGH-JKMN-PQRSX', 'UBCD-EFGH-JKMN-PQRS', 'ABCD-EFGH-JKMN-PQR!']) {
      expect(normalizeRecoveryCode(s), s).toBeNull();
    }
  });

  it('writes the codes one per line for the download', () => {
    const text = recoveryCodesText(['AAAA-BBBB-CCCC-DDDD', '1111-2222-3333-4444'], 'ops@merchant.example', new Date('2026-12-07T10:00:00Z'));
    expect(text).toContain('PayMesh recovery codes for ops@merchant.example');
    expect(text).toContain('Created 2026-12-07');
    expect(text.split('\n').slice(-3)).toEqual(['AAAA-BBBB-CCCC-DDDD', '1111-2222-3333-4444', '']);
  });
});
