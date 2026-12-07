import { useId, useState } from 'react';
import type { InputHTMLAttributes, ReactNode } from 'react';
import { MAX_PASSWORD_LENGTH, passwordStrength } from '../lib/passwordStrength';

export type PasswordFieldProps = Omit<InputHTMLAttributes<HTMLInputElement>, 'className' | 'type' | 'value'> & {
  label: ReactNode;
  hint?: ReactNode;
  error?: string | null;
  className?: string;
  value: string;
  /** New-password fields: show a strength meter, the character count and passphrase advice. */
  meter?: boolean;
};

/**
 * A password input with a show/hide toggle (ASVS V2.1.12) and, for new passwords, an advisory
 * strength meter (ASVS V2.1.8). Pasting and password managers work as in a plain input.
 */
export function PasswordField({ label, hint, error, className, id, value, meter = false, ...input }: PasswordFieldProps) {
  const auto = useId();
  const fid = id ?? auto;
  const [visible, setVisible] = useState(false);
  const strength = meter ? passwordStrength(value) : null;
  const describedBy = [hint ? `${fid}-hint` : null, strength ? `${fid}-strength` : null, error ? `${fid}-error` : null].filter(Boolean).join(' ');
  return (
    <div className={['field', error ? 'field--invalid' : '', className ?? ''].filter(Boolean).join(' ')}>
      <label htmlFor={fid} className="field__label">
        {label}
        {input.required && <span aria-hidden="true"> *</span>}
      </label>
      <div className="password-input">
        <input
          id={fid}
          className="input"
          type={visible ? 'text' : 'password'}
          value={value}
          spellCheck={false}
          autoCapitalize="off"
          aria-invalid={error ? true : undefined}
          aria-describedby={describedBy || undefined}
          {...input}
        />
        <button
          type="button"
          className="password-input__toggle"
          aria-controls={fid}
          aria-pressed={visible}
          onClick={() => setVisible((v) => !v)}
        >
          {visible ? 'Hide' : 'Show'}
          <span className="sr-only"> password</span>
        </button>
      </div>
      {hint && (
        <p id={`${fid}-hint`} className="field__hint">
          {hint}
        </p>
      )}
      {strength && (
        <div id={`${fid}-strength`} className="password-meter">
          <div className="password-meter__bar" aria-hidden="true">
            {[1, 2, 3, 4].map((i) => (
              <span key={i} className={strength.length > 0 && i <= Math.max(strength.score, 1) ? 'is-on' : undefined} />
            ))}
          </div>
          <p className="field__hint">
            {strength.label && (
              <>
                Strength: <strong>{strength.label}</strong> ·{' '}
              </>
            )}
            {strength.length}/{MAX_PASSWORD_LENGTH} characters
          </p>
          {strength.tip && <p className="field__hint">{strength.tip}</p>}
        </div>
      )}
      {error && (
        <p id={`${fid}-error`} className="field__error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}
