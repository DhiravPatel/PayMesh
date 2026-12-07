/**
 * Advisory strength estimate for a new password (ASVS V2.1.8). The server applies the real
 * policy (12–128 characters, common passwords, the e-mail address, optional breach check); this
 * only nudges people towards long passphrases. Length counts characters, as the server does.
 */
export const MIN_PASSWORD_LENGTH = 12;
export const MAX_PASSWORD_LENGTH = 128;

export type StrengthScore = 0 | 1 | 2 | 3 | 4;

export interface PasswordStrength {
  score: StrengthScore;
  label: string;
  /** Characters (Unicode code points), as the server counts them. */
  length: number;
  /** A suggestion to make the password stronger, or null. */
  tip: string | null;
}

/** Fragments that make a password easy to guess, whatever its length. */
const PREDICTABLE = ['password', 'passw0rd', 'qwerty', 'asdfgh', '123456', 'abcdef', 'letmein', 'iloveyou', 'welcome', 'admin', 'paymesh', 'changeme'];

const LABELS = ['Too weak', 'Weak', 'Fair', 'Good', 'Strong'] as const;

const PASSPHRASE_TIP = 'Tip: four or more unrelated words, like a short odd sentence, are long and easy to remember.';

export function passwordStrength(password: string): PasswordStrength {
  const chars = [...password];
  const length = chars.length;
  const result = (score: StrengthScore, tip: string | null): PasswordStrength => ({ score, label: LABELS[score], length, tip });

  if (length === 0) return { score: 0, label: '', length, tip: null };
  if (length < MIN_PASSWORD_LENGTH) return result(0, `Use at least ${MIN_PASSWORD_LENGTH} characters. ${PASSPHRASE_TIP}`);
  if (length > MAX_PASSWORD_LENGTH) return result(0, `Use at most ${MAX_PASSWORD_LENGTH} characters.`);

  const lower = password.toLowerCase();
  if (new Set(chars).size <= 2) return result(0, 'Avoid repeating the same characters. ' + PASSPHRASE_TIP);
  if (PREDICTABLE.some((p) => lower.includes(p))) return result(1, 'Avoid common words and keyboard patterns. ' + PASSPHRASE_TIP);

  const classes = [/[a-z]/, /[A-Z]/, /[0-9]/, /[^A-Za-z0-9\s]/, /\s/].filter((re) => re.test(password)).length;
  const words = password.trim().split(/[\s\-_.]+/).filter((w) => w.length >= 3).length;

  let score = length >= 20 ? 3 : length >= 16 ? 2 : 1;
  if (classes >= 3) score += 1;
  if (words >= 4 && length >= 20) score += 1;
  const capped = Math.min(score, 4) as StrengthScore;
  return result(capped, capped >= 3 ? null : PASSPHRASE_TIP);
}
