import { useId } from 'react';
import type { InputHTMLAttributes, ReactNode, SelectHTMLAttributes, TextareaHTMLAttributes } from 'react';

interface FieldChrome {
  label: ReactNode;
  hint?: ReactNode;
  error?: string | null;
  /** Visually hide the label (still read by assistive tech). */
  hideLabel?: boolean;
  className?: string;
}

function describedBy(id: string, hint?: ReactNode, error?: string | null): string | undefined {
  const ids = [hint ? `${id}-hint` : null, error ? `${id}-error` : null].filter(Boolean);
  return ids.length ? ids.join(' ') : undefined;
}

function Chrome({ id, label, hint, error, hideLabel, className, required, children }: FieldChrome & { id: string; required?: boolean; children: ReactNode }) {
  return (
    <div className={['field', error ? 'field--invalid' : '', className ?? ''].filter(Boolean).join(' ')}>
      <label htmlFor={id} className={hideLabel ? 'sr-only' : 'field__label'}>
        {label}
        {required && <span aria-hidden="true"> *</span>}
      </label>
      {children}
      {hint && (
        <p id={`${id}-hint`} className="field__hint">
          {hint}
        </p>
      )}
      {error && (
        <p id={`${id}-error`} className="field__error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

export type TextFieldProps = FieldChrome & Omit<InputHTMLAttributes<HTMLInputElement>, 'className'>;

export function TextField({ label, hint, error, hideLabel, className, id, ...input }: TextFieldProps) {
  const auto = useId();
  const fid = id ?? auto;
  return (
    <Chrome id={fid} label={label} hint={hint} error={error} hideLabel={hideLabel} className={className} required={input.required}>
      <input
        id={fid}
        className="input"
        aria-invalid={error ? true : undefined}
        aria-describedby={describedBy(fid, hint, error)}
        {...input}
      />
    </Chrome>
  );
}

export type SelectFieldProps = FieldChrome &
  Omit<SelectHTMLAttributes<HTMLSelectElement>, 'className'> & {
    options: ReadonlyArray<{ value: string; label: string } | string>;
    placeholder?: string;
  };

export function SelectField({ label, hint, error, hideLabel, className, id, options, placeholder, ...select }: SelectFieldProps) {
  const auto = useId();
  const fid = id ?? auto;
  return (
    <Chrome id={fid} label={label} hint={hint} error={error} hideLabel={hideLabel} className={className} required={select.required}>
      <select
        id={fid}
        className="input"
        aria-invalid={error ? true : undefined}
        aria-describedby={describedBy(fid, hint, error)}
        {...select}
      >
        {placeholder !== undefined && <option value="">{placeholder}</option>}
        {options.map((o) => {
          const opt = typeof o === 'string' ? { value: o, label: o } : o;
          return (
            <option key={opt.value} value={opt.value}>
              {opt.label}
            </option>
          );
        })}
      </select>
    </Chrome>
  );
}

export type TextAreaFieldProps = FieldChrome & Omit<TextareaHTMLAttributes<HTMLTextAreaElement>, 'className'>;

export function TextAreaField({ label, hint, error, hideLabel, className, id, ...ta }: TextAreaFieldProps) {
  const auto = useId();
  const fid = id ?? auto;
  return (
    <Chrome id={fid} label={label} hint={hint} error={error} hideLabel={hideLabel} className={className} required={ta.required}>
      <textarea
        id={fid}
        className="input textarea"
        aria-invalid={error ? true : undefined}
        aria-describedby={describedBy(fid, hint, error)}
        {...ta}
      />
    </Chrome>
  );
}

export type CheckboxFieldProps = Omit<InputHTMLAttributes<HTMLInputElement>, 'type' | 'className'> & {
  label: ReactNode;
  hint?: ReactNode;
  error?: string | null;
  /** An on/off setting that takes effect as a whole, shown as a switch. */
  variant?: 'checkbox' | 'switch';
};

export function CheckboxField({ label, hint, error, id, variant = 'checkbox', ...input }: CheckboxFieldProps) {
  const auto = useId();
  const fid = id ?? auto;
  const describedBy = [hint && `${fid}-hint`, error && `${fid}-error`].filter(Boolean).join(' ') || undefined;
  return (
    <div className={`field field--checkbox${variant === 'switch' ? ' field--switch' : ''}`}>
      <input
        id={fid}
        type="checkbox"
        role={variant === 'switch' ? 'switch' : undefined}
        aria-invalid={error ? true : undefined}
        aria-describedby={describedBy}
        {...input}
      />
      <label htmlFor={fid}>{label}</label>
      {hint && (
        <p id={`${fid}-hint`} className="field__hint">
          {hint}
        </p>
      )}
      {error && (
        <p id={`${fid}-error`} className="field__error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

/** Group of checkboxes for picking several values (methods, scopes, events). */
export function CheckboxGroup({
  legend,
  options,
  value,
  onChange,
  hint,
}: {
  legend: string;
  options: ReadonlyArray<{ value: string; label: string } | string>;
  value: string[];
  onChange: (v: string[]) => void;
  hint?: ReactNode;
}) {
  const hintId = useId();
  return (
    <fieldset className="fieldset" aria-describedby={hint ? hintId : undefined}>
      <legend>{legend}</legend>
      {hint && (
        <p id={hintId} className="field__hint">
          {hint}
        </p>
      )}
      <div className="checkbox-grid">
        {options.map((o) => {
          const opt = typeof o === 'string' ? { value: o, label: o } : o;
          return (
            <CheckboxField
              key={opt.value}
              label={opt.label}
              checked={value.includes(opt.value)}
              onChange={(e) =>
                onChange(e.target.checked ? [...value, opt.value] : value.filter((x) => x !== opt.value))
              }
            />
          );
        })}
      </div>
    </fieldset>
  );
}
