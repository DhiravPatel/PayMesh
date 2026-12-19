import { SelectField, TextField } from '../../components/Field';
import { humanize } from '../../lib/format';

interface Property {
  type?: string;
  enum?: unknown[];
  default?: unknown;
  description?: string;
}

interface Schema {
  properties?: Record<string, Property>;
  required?: string[];
}

/** Settings as typed: every value is text, '' means not set. */
export type SettingsDraft = Record<string, string>;

const isSimple = (p: Property) => !!p.enum || ['string', 'boolean', 'number', 'integer'].includes(p.type ?? '');

/** The settings with a field of their own, the required ones first. Nested ones (the sandbox's profile) are edited as JSON. */
function simple(schema: Record<string, unknown>): [string, Property][] {
  const required = (schema as Schema).required ?? [];
  return Object.entries((schema as Schema).properties ?? {})
    .filter(([, p]) => isSimple(p))
    .sort(([a], [b]) => Number(required.includes(b)) - Number(required.includes(a)));
}

export function hasNestedSettings(schema: Record<string, unknown>): boolean {
  return Object.values((schema as Schema).properties ?? {}).some((p) => !isSimple(p));
}

/** The stored settings that have a field here, as text. */
export function settingsToDraft(schema: Record<string, unknown>, settings: Record<string, unknown>): SettingsDraft {
  return Object.fromEntries(simple(schema).flatMap(([k]) => (settings[k] === undefined || settings[k] === null ? [] : [[k, String(settings[k])]])));
}

export function draftToSettings(draft: SettingsDraft): Record<string, string> {
  return Object.fromEntries(Object.entries(draft).flatMap(([k, v]) => (v.trim() ? [[k, v.trim()]] : [])));
}

export function missingSettings(schema: Record<string, unknown>, draft: SettingsDraft): string[] {
  return ((schema as Schema).required ?? []).filter((k) => !(draft[k] ?? '').trim()).map(humanize);
}

/** One input per setting the adapter declares, with the adapter's own explanation. */
export function SettingsFields({ schema, values, onChange }: { schema: Record<string, unknown>; values: SettingsDraft; onChange: (v: SettingsDraft) => void }) {
  const required = (schema as Schema).required ?? [];
  return (
    <>
      {simple(schema).map(([name, p]) => {
        const props = { label: humanize(name), hint: p.description, required: required.includes(name), value: values[name] ?? '' };
        const set = (v: string) => onChange({ ...values, [name]: v });
        const options = p.enum?.map(String) ?? (p.type === 'boolean' ? ['true', 'false'] : undefined);
        const standard = p.default === undefined ? undefined : String(p.default);
        if (options) {
          return (
            <SelectField
              key={name}
              {...props}
              options={options.filter((o) => o !== '').map((o) => ({ value: o, label: o === 'true' ? 'Yes' : o === 'false' ? 'No' : humanize(o) }))}
              placeholder={standard ? `Default (${standard === 'true' ? 'Yes' : standard === 'false' ? 'No' : humanize(standard)})` : 'Not set'}
              onChange={(e) => set(e.target.value)}
            />
          );
        }
        return (
          <TextField
            key={name}
            {...props}
            placeholder={standard}
            inputMode={p.type === 'number' || p.type === 'integer' ? 'decimal' : undefined}
            spellCheck={false}
            autoComplete="off"
            onChange={(e) => set(e.target.value)}
          />
        );
      })}
    </>
  );
}
