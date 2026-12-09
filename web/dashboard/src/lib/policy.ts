import type {
  AllCondition,
  AnyCondition,
  Condition,
  ConditionValue,
  LeafCondition,
  NotCondition,
  PolicyDocument,
  RoutingRule,
  Strategy,
} from '../api/types';

/**
 * Routing policy document helpers (spec 06 §6.3). The visual editor and the JSON editor share
 * one source of truth: the PolicyDocument object. JSON → document goes through
 * `parsePolicyJson` (structural checks only; the server's /validate is authoritative), and
 * document → JSON through `serializePolicy`. Unknown keys are preserved in both directions.
 */

export type FieldType = 'int' | 'string' | 'enum' | 'bool';

export interface FieldDef {
  field: string;
  label: string;
  type: FieldType;
  options?: string[];
  /** e.g. `metadata.` — the user supplies the suffix. */
  prefix?: boolean;
}

/** Condition fields of spec 06 §6.3.1. */
export const CONDITION_FIELDS: FieldDef[] = [
  { field: 'amount', label: 'Amount (minor units)', type: 'int' },
  { field: 'currency', label: 'Currency', type: 'string' },
  {
    field: 'payment_method.type',
    label: 'Payment method type',
    type: 'enum',
    options: ['upi', 'card', 'netbanking', 'wallet', 'emi', 'bnpl', 'paylater', 'bank_transfer', 'international_apm'],
  },
  { field: 'payment_method.flow', label: 'Payment method flow', type: 'enum', options: ['intent', 'qr', 'collect', 'redirect', 'seamless'] },
  { field: 'card.network', label: 'Card network', type: 'enum', options: ['visa', 'mastercard', 'rupay', 'amex', 'diners', 'discover', 'jcb'] },
  { field: 'card.issuer_country', label: 'Card issuer country (ISO 3166)', type: 'string' },
  { field: 'card.type', label: 'Card type', type: 'enum', options: ['credit', 'debit', 'prepaid'] },
  { field: 'card.bin', label: 'Card BIN (6–8 digits)', type: 'string' },
  { field: 'netbanking.bank_code', label: 'Netbanking bank code', type: 'string' },
  { field: 'wallet.provider', label: 'Wallet provider', type: 'string' },
  { field: 'customer.id', label: 'Customer ID', type: 'string' },
  { field: 'customer.segment', label: 'Customer segment', type: 'string' },
  { field: 'metadata.', label: 'Metadata key…', type: 'string', prefix: true },
  { field: 'time.hour_local', label: 'Hour (tenant time zone)', type: 'int' },
  { field: 'time.weekday', label: 'Weekday (tenant time zone)', type: 'int' },
  { field: 'is_recurring', label: 'Is recurring', type: 'bool' },
  { field: 'is_mandate_execution', label: 'Is mandate execution', type: 'bool' },
  { field: 'channel', label: 'Channel', type: 'enum', options: ['web', 'app', 'pos', 'api'] },
];

export const OPERATORS: { op: string; label: string }[] = [
  { op: 'eq', label: 'equals' },
  { op: 'neq', label: 'does not equal' },
  { op: 'in', label: 'is one of' },
  { op: 'not_in', label: 'is not one of' },
  { op: 'gt', label: '>' },
  { op: 'gte', label: '≥' },
  { op: 'lt', label: '<' },
  { op: 'lte', label: '≤' },
  { op: 'between', label: 'between (inclusive)' },
  { op: 'prefix', label: 'starts with' },
  { op: 'exists', label: 'exists' },
];

export const STRATEGIES: { type: string; label: string; help: string }[] = [
  { type: 'priority', label: 'Priority', help: 'Ordered list; the first healthy eligible connection is tried first.' },
  { type: 'weighted', label: 'Weighted', help: 'Weighted random among healthy eligible connections.' },
  { type: 'lowest_cost', label: 'Lowest cost', help: 'Ordered by estimated fee from your fee schedules; ties by list order.' },
  { type: 'best_success_rate', label: 'Best success rate', help: 'Ordered by the Wilson lower bound of success rate in the segment.' },
  { type: 'fixed', label: 'Fixed', help: 'Exactly one connection, no failover.' },
];

/** Normalized failure codes that may be listed in failover.on_codes (spec 04 §4.12). */
export const FAILOVER_CODES = [
  'provider_unavailable',
  'provider_rate_limited',
  'upi_bank_unavailable',
  'netbanking_bank_unavailable',
  'amount_limit_exceeded',
  'not_found_at_provider',
  'provider_configuration_error',
  'processing_error',
  'risk_rejected_by_provider',
  'card_declined',
  'insufficient_funds',
  'do_not_honor',
  'authentication_required',
];

export const MAX_DEPTH = 4;
export const MAX_RULES = 200;

export const isLeaf = (c: Condition): c is LeafCondition => typeof (c as LeafCondition).field === 'string';
export const isAll = (c: Condition): c is AllCondition => Array.isArray((c as AllCondition).all);
export const isAny = (c: Condition): c is AnyCondition => Array.isArray((c as AnyCondition).any);
export const isNot = (c: Condition): c is NotCondition =>
  typeof (c as NotCondition).not === 'object' && (c as NotCondition).not !== null;

export function fieldDef(field: string): FieldDef | undefined {
  return CONDITION_FIELDS.find((f) => (f.prefix ? field.startsWith(f.field) : f.field === field));
}

export function newLeaf(): LeafCondition {
  return { field: 'payment_method.type', op: 'eq', value: 'upi' };
}

export function newRule(existing: RoutingRule[]): RoutingRule {
  let n = existing.length + 1;
  const ids = new Set(existing.map((r) => r.id));
  while (ids.has(`rule-${n}`)) n++;
  return { id: `rule-${n}`, when: { all: [newLeaf()] }, strategy: { type: 'priority', connections: [] } };
}

export function emptyPolicy(name = 'new-policy'): PolicyDocument {
  return {
    name,
    description: '',
    defaults: { max_attempts: 3, failover: { enabled: true, on_codes: FAILOVER_CODES.slice(0, 7) } },
    rules: [],
    fallback: { type: 'lowest_cost', connections: 'all_eligible' },
  };
}

/** Default value for an operator/field combination. */
export function defaultValue(field: string, op: string): ConditionValue {
  const def = fieldDef(field);
  if (op === 'exists') return true;
  if (op === 'in' || op === 'not_in') return [];
  if (op === 'between') return [0, 0];
  if (def?.type === 'int') return 0;
  if (def?.type === 'bool') return true;
  if (def?.type === 'enum') return def.options?.[0] ?? '';
  return '';
}

/** Converts a condition value to the text shown in the visual editor. */
export function valueToText(value: ConditionValue | undefined): string {
  if (value === undefined || value === null) return '';
  if (Array.isArray(value)) return value.join(', ');
  return String(value);
}

/** Parses the visual editor's text back into a typed value for the field/op. */
export function textToValue(field: string, op: string, text: string): ConditionValue {
  const def = fieldDef(field);
  const numeric = def?.type === 'int';
  const conv = (s: string): string | number => {
    const t = s.trim();
    if (numeric && /^-?\d+$/.test(t)) return Number(t);
    return t;
  };
  if (op === 'in' || op === 'not_in' || op === 'between') {
    return text
      .split(',')
      .map((s) => s.trim())
      .filter((s) => s !== '')
      .map(conv);
  }
  if (op === 'exists' || def?.type === 'bool') return text.trim() !== 'false';
  return conv(text);
}

// ---------------------------------------------------------------------------
// Structural validation
// ---------------------------------------------------------------------------

export interface StructuralIssue {
  path: string;
  message: string;
}

function checkCondition(c: unknown, path: string, depth: number, issues: StructuralIssue[]): void {
  if (typeof c !== 'object' || c === null || Array.isArray(c)) {
    issues.push({ path, message: 'condition must be an object' });
    return;
  }
  if (depth > MAX_DEPTH) {
    issues.push({ path, message: `conditions may be nested at most ${MAX_DEPTH} levels deep` });
    return;
  }
  const o = c as Record<string, unknown>;
  if ('all' in o || 'any' in o) {
    const key = 'all' in o ? 'all' : 'any';
    const list = o[key];
    if (!Array.isArray(list)) {
      issues.push({ path: `${path}.${key}`, message: `"${key}" must be an array` });
      return;
    }
    list.forEach((x, i) => checkCondition(x, `${path}.${key}[${i}]`, depth + 1, issues));
    return;
  }
  if ('not' in o) {
    checkCondition(o.not, `${path}.not`, depth + 1, issues);
    return;
  }
  if (typeof o.field !== 'string' || o.field === '') issues.push({ path: `${path}.field`, message: 'field is required' });
  if (typeof o.op !== 'string' || o.op === '') issues.push({ path: `${path}.op`, message: 'op is required' });
  const op = o.op as string;
  if ((op === 'in' || op === 'not_in') && !Array.isArray(o.value)) {
    issues.push({ path: `${path}.value`, message: `"${op}" needs an array value` });
  }
  if (op === 'between' && !(Array.isArray(o.value) && o.value.length === 2)) {
    issues.push({ path: `${path}.value`, message: '"between" needs a [low, high] array' });
  }
}

function checkStrategy(s: unknown, path: string, issues: StructuralIssue[]): void {
  if (typeof s !== 'object' || s === null || Array.isArray(s)) {
    issues.push({ path, message: 'strategy must be an object' });
    return;
  }
  const o = s as Strategy;
  if (typeof o.type !== 'string' || !o.type) {
    issues.push({ path: `${path}.type`, message: 'strategy type is required' });
    return;
  }
  if (o.type === 'weighted') {
    if (typeof o.weights !== 'object' || o.weights === null || Array.isArray(o.weights)) {
      issues.push({ path: `${path}.weights`, message: 'weighted strategy needs a weights object' });
    }
  } else if (o.connections !== undefined && o.connections !== 'all_eligible' && !Array.isArray(o.connections)) {
    issues.push({ path: `${path}.connections`, message: 'connections must be an array or "all_eligible"' });
  }
}

/** Structural checks so the visual editor can safely render the document. */
export function checkPolicy(doc: unknown): StructuralIssue[] {
  const issues: StructuralIssue[] = [];
  if (typeof doc !== 'object' || doc === null || Array.isArray(doc)) {
    return [{ path: '$', message: 'policy must be a JSON object' }];
  }
  const d = doc as Record<string, unknown>;
  if (typeof d.name !== 'string' || !d.name.trim()) issues.push({ path: '$.name', message: 'name is required' });
  if (!Array.isArray(d.rules)) {
    issues.push({ path: '$.rules', message: 'rules must be an array' });
  } else {
    if (d.rules.length > MAX_RULES) issues.push({ path: '$.rules', message: `at most ${MAX_RULES} rules are allowed` });
    const seen = new Set<string>();
    d.rules.forEach((r, i) => {
      const p = `$.rules[${i}]`;
      if (typeof r !== 'object' || r === null) {
        issues.push({ path: p, message: 'rule must be an object' });
        return;
      }
      const rule = r as Record<string, unknown>;
      if (typeof rule.id !== 'string' || !rule.id) issues.push({ path: `${p}.id`, message: 'rule id is required' });
      else if (seen.has(rule.id)) issues.push({ path: `${p}.id`, message: `duplicate rule id "${rule.id}"` });
      else seen.add(rule.id);
      if (rule.when !== undefined) checkCondition(rule.when, `${p}.when`, 1, issues);
      checkStrategy(rule.strategy, `${p}.strategy`, issues);
    });
  }
  if (d.defaults !== undefined) {
    const def = d.defaults as Record<string, unknown>;
    if (typeof def !== 'object' || def === null) issues.push({ path: '$.defaults', message: 'defaults must be an object' });
    else if (def.max_attempts !== undefined && (!Number.isInteger(def.max_attempts) || (def.max_attempts as number) < 1)) {
      issues.push({ path: '$.defaults.max_attempts', message: 'max_attempts must be a positive integer' });
    }
  }
  if (d.fallback !== undefined && d.fallback !== null) checkStrategy(d.fallback, '$.fallback', issues);
  return issues;
}

export type ParseResult = { ok: true; doc: PolicyDocument } | { ok: false; issues: StructuralIssue[] };

export function parsePolicyJson(text: string): ParseResult {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (e) {
    return { ok: false, issues: [{ path: '$', message: `Invalid JSON: ${(e as Error).message}` }] };
  }
  const issues = checkPolicy(parsed);
  if (issues.length) return { ok: false, issues };
  return { ok: true, doc: parsed as PolicyDocument };
}

export function serializePolicy(doc: PolicyDocument): string {
  return JSON.stringify(doc, null, 2);
}

/**
 * Whether two documents mean the same. The server stores the draft with its keys in another order
 * and without an empty description, so the serialized texts differ after every save.
 */
export function samePolicy(a: PolicyDocument, b: PolicyDocument): boolean {
  return canonical({ ...a, description: a.description || undefined }) === canonical({ ...b, description: b.description || undefined });
}

function canonical(v: unknown): string {
  return JSON.stringify(v, (_k, x: unknown) =>
    x !== null && typeof x === 'object' && !Array.isArray(x) ? Object.fromEntries(Object.entries(x).sort(([p], [q]) => (p < q ? -1 : 1))) : x,
  );
}

/** Plain-language rendering of a condition, used in rule summaries. */
export function describeCondition(c: Condition | undefined): string {
  if (!c) return 'always';
  if (isLeaf(c)) {
    const opLabel = OPERATORS.find((o) => o.op === c.op)?.label ?? c.op;
    if (c.op === 'exists') return `${c.field} exists`;
    return `${c.field} ${opLabel} ${Array.isArray(c.value) ? `[${c.value.join(', ')}]` : String(c.value)}`;
  }
  if (isAll(c)) return c.all.length ? c.all.map(describeCondition).join(' AND ') : 'always';
  if (isAny(c)) return c.any.length ? `(${c.any.map(describeCondition).join(' OR ')})` : 'never';
  if (isNot(c)) return `NOT (${describeCondition(c.not)})`;
  return 'custom condition';
}
