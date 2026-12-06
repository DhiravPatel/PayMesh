import { useEffect, useId, useState } from 'react';
import type { Condition, ConditionValue, LeafCondition, PolicyDocument, RoutingRule, Strategy } from '../../api/types';
import { Button } from '../../components/Button';
import { CheckboxField, CheckboxGroup, SelectField, TextField } from '../../components/Field';
import {
  CONDITION_FIELDS,
  FAILOVER_CODES,
  MAX_DEPTH,
  OPERATORS,
  STRATEGIES,
  defaultValue,
  describeCondition,
  fieldDef,
  isAll,
  isAny,
  isLeaf,
  isNot,
  newLeaf,
  newRule,
  textToValue,
  valueToText,
} from '../../lib/policy';

export interface ConnectionOption {
  value: string;
  label: string;
}

/**
 * Visual editor for a routing policy document. Every edit produces a new PolicyDocument that
 * is passed to `onChange`; unknown keys on the document, rules and strategies are preserved.
 */
export function VisualPolicyEditor({
  doc,
  onChange,
  connections,
  disabled,
}: {
  doc: PolicyDocument;
  onChange: (d: PolicyDocument) => void;
  connections: ConnectionOption[];
  disabled?: boolean;
}) {
  const failover = doc.defaults?.failover ?? {};
  const setDefaults = (patch: NonNullable<PolicyDocument['defaults']>) => onChange({ ...doc, defaults: { ...doc.defaults, ...patch } });
  const setRule = (i: number, r: RoutingRule) => onChange({ ...doc, rules: doc.rules.map((x, j) => (j === i ? r : x)) });
  const moveRule = (i: number, d: -1 | 1) => {
    const rules = [...doc.rules];
    const j = i + d;
    if (j < 0 || j >= rules.length) return;
    [rules[i], rules[j]] = [rules[j]!, rules[i]!];
    onChange({ ...doc, rules });
  };

  return (
    <fieldset className="visual-editor" disabled={disabled}>
      <legend className="sr-only">Visual policy editor</legend>
      <div className="grid-2">
        <TextField label="Policy name" value={doc.name} onChange={(e) => onChange({ ...doc, name: e.target.value })} required />
        <TextField label="Description" value={doc.description ?? ''} onChange={(e) => onChange({ ...doc, description: e.target.value })} />
      </div>

      <fieldset className="fieldset">
        <legend>Defaults</legend>
        <TextField
          label="Maximum attempts per payment"
          type="number"
          min={1}
          max={10}
          value={doc.defaults?.max_attempts ?? ''}
          onChange={(e) => setDefaults({ max_attempts: e.target.value === '' ? undefined : Number(e.target.value) })}
        />
        <CheckboxField
          label="Failover enabled"
          hint="PayMesh only fails over after a confirmed, eligible failure — never while an outcome is unknown."
          checked={failover.enabled ?? false}
          onChange={(e) => setDefaults({ failover: { ...failover, enabled: e.target.checked } })}
        />
        <CheckboxGroup
          legend="Fail over on these failure codes (on_codes)"
          options={Array.from(new Set([...FAILOVER_CODES, ...(failover.on_codes ?? [])]))}
          value={failover.on_codes ?? []}
          onChange={(codes) => setDefaults({ failover: { ...failover, on_codes: codes } })}
        />
      </fieldset>

      <h3>Rules (evaluated top to bottom; first match wins)</h3>
      {doc.rules.length === 0 && <p className="muted">No rules. Every payment uses the fallback strategy.</p>}
      <ol className="rule-list">
        {doc.rules.map((r, i) => (
          <li key={i} className="rule card">
            <div className="rule__header">
              <TextField label={`Rule ${i + 1} ID`} value={r.id} onChange={(e) => setRule(i, { ...r, id: e.target.value })} required />
              <div className="btn-group" role="group" aria-label={`Reorder or remove rule ${r.id || i + 1}`}>
                <Button size="sm" onClick={() => moveRule(i, -1)} disabled={i === 0} aria-label={`Move rule ${r.id} up`}>
                  ↑
                </Button>
                <Button size="sm" onClick={() => moveRule(i, 1)} disabled={i === doc.rules.length - 1} aria-label={`Move rule ${r.id} down`}>
                  ↓
                </Button>
                <Button size="sm" variant="danger" onClick={() => onChange({ ...doc, rules: doc.rules.filter((_, j) => j !== i) })} aria-label={`Delete rule ${r.id}`}>
                  Delete
                </Button>
              </div>
            </div>
            <p className="rule__summary small">
              <strong>When:</strong> {describeCondition(r.when)}
            </p>
            <fieldset className="fieldset">
              <legend>When</legend>
              <ConditionEditor
                value={r.when ?? { all: [] }}
                onChange={(when) => setRule(i, { ...r, when })}
                depth={1}
                label={`Rule ${r.id} condition`}
              />
            </fieldset>
            <StrategyEditor legend="Then route with" value={r.strategy} onChange={(strategy) => setRule(i, { ...r, strategy })} connections={connections} />
          </li>
        ))}
      </ol>
      <Button onClick={() => onChange({ ...doc, rules: [...doc.rules, newRule(doc.rules)] })}>Add rule</Button>

      <fieldset className="fieldset">
        <legend>Fallback (no rule matched)</legend>
        <CheckboxField
          label="Use a fallback strategy"
          checked={Boolean(doc.fallback)}
          onChange={(e) => {
            if (e.target.checked) onChange({ ...doc, fallback: { type: 'lowest_cost', connections: 'all_eligible' } });
            else {
              const { fallback: _fallback, ...rest } = doc;
              onChange(rest as PolicyDocument);
            }
          }}
        />
        {doc.fallback && <StrategyEditor legend="Fallback strategy" value={doc.fallback} onChange={(fallback) => onChange({ ...doc, fallback })} connections={connections} allowAllEligible />}
      </fieldset>
    </fieldset>
  );
}

// ---------------------------------------------------------------------------
// Conditions
// ---------------------------------------------------------------------------

type GroupKind = 'all' | 'any' | 'not';

function ConditionEditor({ value, onChange, depth, label }: { value: Condition; onChange: (c: Condition) => void; depth: number; label: string }) {
  if (isLeaf(value)) {
    return <LeafEditor value={value} onChange={onChange} label={label} />;
  }
  const kind: GroupKind = isAll(value) ? 'all' : isAny(value) ? 'any' : 'not';
  const children: Condition[] = isAll(value) ? value.all : isAny(value) ? value.any : isNot(value) ? [value.not] : [];
  const rebuild = (k: GroupKind, items: Condition[]): Condition => {
    if (k === 'not') return { not: items[0] ?? newLeaf() };
    return k === 'all' ? { all: items } : { any: items };
  };
  const canNest = depth < MAX_DEPTH;

  return (
    <div className="cond-group" role="group" aria-label={label}>
      <SelectField
        label="Match"
        value={kind}
        onChange={(e) => onChange(rebuild(e.target.value as GroupKind, children))}
        options={[
          { value: 'all', label: 'All of (AND)' },
          { value: 'any', label: 'Any of (OR)' },
          { value: 'not', label: 'Not' },
        ]}
      />
      <ul className="cond-group__items">
        {children.map((child, i) => (
          <li key={i} className="cond-group__item">
            <ConditionEditor
              value={child}
              depth={depth + 1}
              label={`${label}, item ${i + 1}`}
              onChange={(c) => onChange(rebuild(kind, children.map((x, j) => (j === i ? c : x))))}
            />
            {kind !== 'not' && (
              <Button size="sm" variant="ghost" onClick={() => onChange(rebuild(kind, children.filter((_, j) => j !== i)))} aria-label={`Remove ${label}, item ${i + 1}`}>
                Remove
              </Button>
            )}
          </li>
        ))}
      </ul>
      {kind !== 'not' && (
        <div className="btn-group">
          <Button size="sm" onClick={() => onChange(rebuild(kind, [...children, newLeaf()]))}>
            Add condition
          </Button>
          {canNest && (
            <Button size="sm" onClick={() => onChange(rebuild(kind, [...children, { any: [newLeaf()] }]))}>
              Add group
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

function LeafEditor({ value, onChange, label }: { value: LeafCondition; onChange: (c: Condition) => void; label: string }) {
  const def = fieldDef(value.field);
  const fieldChoice = def ? def.field : '__custom';
  const metaKey = def?.prefix ? value.field.slice(def.field.length) : '';

  return (
    <div className="cond-leaf" role="group" aria-label={label}>
      <SelectField
        label="Field"
        value={fieldChoice}
        onChange={(e) => {
          const f = e.target.value === '__custom' ? value.field : e.target.value;
          const field = f === 'metadata.' ? 'metadata.key' : f;
          onChange({ ...value, field, value: defaultValue(field, value.op) });
        }}
        options={[...CONDITION_FIELDS.map((f) => ({ value: f.field, label: f.label })), ...(def ? [] : [{ value: '__custom', label: `Other: ${value.field}` }])]}
      />
      {def?.prefix && (
        <TextField label="Metadata key" value={metaKey} onChange={(e) => onChange({ ...value, field: `${def.field}${e.target.value}` })} />
      )}
      <SelectField
        label="Operator"
        value={value.op}
        onChange={(e) => {
          const op = e.target.value;
          if (op === 'exists') onChange({ field: value.field, op, value: true });
          else onChange({ ...value, op, value: defaultValue(value.field, op) });
        }}
        options={[...OPERATORS.map((o) => ({ value: o.op, label: o.label })), ...(OPERATORS.some((o) => o.op === value.op) ? [] : [{ value: value.op, label: value.op }])]}
      />
      {value.op !== 'exists' && <ValueInput field={value.field} op={value.op} value={value.value} onChange={(v) => onChange({ ...value, value: v })} />}
    </div>
  );
}

/** Keeps the raw text while typing; commits the parsed value on every change. */
function ValueInput({ field, op, value, onChange }: { field: string; op: string; value: ConditionValue | undefined; onChange: (v: ConditionValue) => void }) {
  const def = fieldDef(field);
  const [text, setText] = useState(valueToText(value));
  const listId = useId();
  // Re-sync when the value changes from outside (e.g. JSON editor) and differs from our parse.
  useEffect(() => {
    const parsed = textToValue(field, op, text);
    if (JSON.stringify(parsed) !== JSON.stringify(value ?? null)) setText(valueToText(value));
    // eslint-disable-next-line react-hooks/exhaustive-deps -- only react to external value changes
  }, [value, field, op]);

  if (def?.type === 'bool') {
    return (
      <SelectField
        label="Value"
        value={String(value ?? true)}
        onChange={(e) => onChange(e.target.value === 'true')}
        options={[
          { value: 'true', label: 'true' },
          { value: 'false', label: 'false' },
        ]}
      />
    );
  }
  const multi = op === 'in' || op === 'not_in' || op === 'between';
  const hint = op === 'between' ? 'low, high' : multi ? 'Comma-separated values' : def?.type === 'int' ? 'Whole number' : undefined;
  return (
    <>
      <TextField
        label="Value"
        hint={hint}
        value={text}
        list={def?.options && !multi ? listId : undefined}
        inputMode={def?.type === 'int' && !multi ? 'numeric' : undefined}
        onChange={(e) => {
          setText(e.target.value);
          onChange(textToValue(field, op, e.target.value));
        }}
      />
      {def?.options && (
        <datalist id={listId}>
          {def.options.map((o) => (
            <option key={o} value={o} />
          ))}
        </datalist>
      )}
    </>
  );
}

// ---------------------------------------------------------------------------
// Strategies
// ---------------------------------------------------------------------------

function StrategyEditor({
  legend,
  value,
  onChange,
  connections,
  allowAllEligible,
}: {
  legend: string;
  value: Strategy;
  onChange: (s: Strategy) => void;
  connections: ConnectionOption[];
  allowAllEligible?: boolean;
}) {
  const help = STRATEGIES.find((s) => s.type === value.type)?.help;
  const list = Array.isArray(value.connections) ? value.connections : [];
  const allEligible = value.connections === 'all_eligible';
  const labelFor = (id: string) => connections.find((c) => c.value === id)?.label ?? id;
  const unused = connections.filter((c) => !list.includes(c.value));

  const setType = (type: string) => {
    const { connections: _c, weights: _w, ...rest } = value;
    if (type === 'weighted') {
      const ids = list.length ? list : Object.keys(value.weights ?? {});
      onChange({ ...rest, type, weights: Object.fromEntries(ids.map((id) => [id, value.weights?.[id] ?? 50])) });
    } else if (type === 'fixed') {
      onChange({ ...rest, type, connections: list.slice(0, 1) });
    } else {
      const ids = list.length ? list : Object.keys(value.weights ?? {});
      onChange({ ...rest, type, connections: allEligible ? 'all_eligible' : ids });
    }
  };

  return (
    <fieldset className="fieldset">
      <legend>{legend}</legend>
      <SelectField
        label="Strategy"
        value={value.type}
        hint={help}
        onChange={(e) => setType(e.target.value)}
        options={[...STRATEGIES.map((s) => ({ value: s.type, label: s.label })), ...(STRATEGIES.some((s) => s.type === value.type) ? [] : [{ value: value.type, label: value.type }])]}
      />

      {value.type === 'weighted' ? (
        <WeightsEditor weights={value.weights ?? {}} onChange={(weights) => onChange({ ...value, weights })} connections={connections} labelFor={labelFor} />
      ) : value.type === 'fixed' ? (
        <SelectField
          label="Connection"
          value={list[0] ?? ''}
          placeholder="Select a connection"
          onChange={(e) => onChange({ ...value, connections: e.target.value ? [e.target.value] : [] })}
          options={connections}
        />
      ) : (
        <>
          {(allowAllEligible || allEligible || value.type === 'lowest_cost' || value.type === 'best_success_rate') && (
            <CheckboxField
              label="All eligible connections"
              checked={allEligible}
              onChange={(e) => onChange({ ...value, connections: e.target.checked ? 'all_eligible' : [] })}
            />
          )}
          {!allEligible && (
            <>
              <ol className="conn-order" aria-label="Connection order">
                {list.map((id, i) => (
                  <li key={id}>
                    <span>
                      {i + 1}. {labelFor(id)}
                    </span>
                    <span className="btn-group">
                      <Button
                        size="sm"
                        disabled={i === 0}
                        aria-label={`Move ${labelFor(id)} up`}
                        onClick={() => {
                          const l = [...list];
                          [l[i - 1], l[i]] = [l[i]!, l[i - 1]!];
                          onChange({ ...value, connections: l });
                        }}
                      >
                        ↑
                      </Button>
                      <Button
                        size="sm"
                        disabled={i === list.length - 1}
                        aria-label={`Move ${labelFor(id)} down`}
                        onClick={() => {
                          const l = [...list];
                          [l[i + 1], l[i]] = [l[i]!, l[i + 1]!];
                          onChange({ ...value, connections: l });
                        }}
                      >
                        ↓
                      </Button>
                      <Button size="sm" variant="ghost" aria-label={`Remove ${labelFor(id)}`} onClick={() => onChange({ ...value, connections: list.filter((x) => x !== id) })}>
                        Remove
                      </Button>
                    </span>
                  </li>
                ))}
              </ol>
              {list.length === 0 && <p className="field__error">Add at least one connection.</p>}
              {unused.length > 0 && (
                <SelectField
                  label="Add connection"
                  value=""
                  placeholder="Choose…"
                  onChange={(e) => e.target.value && onChange({ ...value, connections: [...list, e.target.value] })}
                  options={unused}
                />
              )}
            </>
          )}
        </>
      )}
    </fieldset>
  );
}

function WeightsEditor({
  weights,
  onChange,
  connections,
  labelFor,
}: {
  weights: Record<string, number>;
  onChange: (w: Record<string, number>) => void;
  connections: ConnectionOption[];
  labelFor: (id: string) => string;
}) {
  const entries = Object.entries(weights);
  const total = entries.reduce((s, [, w]) => s + (Number.isFinite(w) ? w : 0), 0);
  const unused = connections.filter((c) => !(c.value in weights));
  return (
    <div>
      {entries.map(([id, w]) => (
        <div key={id} className="weight-row">
          <TextField
            label={`Weight for ${labelFor(id)}`}
            type="number"
            min={0}
            value={w}
            hint={total > 0 ? `${((w / total) * 100).toFixed(1)}% of traffic` : undefined}
            onChange={(e) => onChange({ ...weights, [id]: e.target.value === '' ? 0 : Number(e.target.value) })}
          />
          <Button
            size="sm"
            variant="ghost"
            aria-label={`Remove ${labelFor(id)}`}
            onClick={() => {
              const { [id]: _removed, ...rest } = weights;
              onChange(rest);
            }}
          >
            Remove
          </Button>
        </div>
      ))}
      {total <= 0 && <p className="field__error">Weights must sum to more than zero.</p>}
      {unused.length > 0 && (
        <SelectField
          label="Add connection"
          value=""
          placeholder="Choose…"
          onChange={(e) => e.target.value && onChange({ ...weights, [e.target.value]: 50 })}
          options={unused}
        />
      )}
    </div>
  );
}
