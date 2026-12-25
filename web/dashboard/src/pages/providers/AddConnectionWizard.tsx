import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { adapters, connections } from '../../api/endpoints';
import type { AdapterManifest, Connection, CreateConnectionRequest, FeeScheduleRow } from '../../api/types';
import { Badge, MaturityBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { CheckboxField, CheckboxGroup, TextAreaField, TextField } from '../../components/Field';
import { Callout, DescriptionList, PageHeader, Section } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { formatBps, formatMoney, parseMajorToMinor } from '../../lib/money';
import { humanize } from '../../lib/format';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { CredentialFields, FeeScheduleEditor, credentialProblem, draftToFeeRow, missingCredentials } from './connectionForms';
import type { FeeRowDraft } from './connectionForms';
import { ProviderSetup } from './ProviderSetup';
import { SettingsFields, draftToSettings, hasNestedSettings, missingSettings } from './SettingsFields';
import type { SettingsDraft } from './SettingsFields';

/** A manifest's docs link is shown only when it is an https URL (plugins supply their own). */
function isHttpsUrl(v: string | undefined): v is string {
  return !!v && /^https:\/\/[^\s/]/i.test(v);
}

const STEPS = ['Provider', 'Credentials', 'Methods & limits', 'Fees', 'Review'] as const;

interface LimitDraft {
  min: string;
  max: string;
}

export default function AddConnectionWizard() {
  const { environment } = useSession();
  const q = useQuery({ queryKey: ['adapters'], queryFn: adapters.list, staleTime: 300_000 });
  const [step, setStep] = useState(0);
  const [adapter, setAdapter] = useState<AdapterManifest | null>(null);
  const [displayName, setDisplayName] = useState('');
  const [creds, setCreds] = useState<Record<string, string>>({});
  const [methods, setMethods] = useState<string[]>([]);
  const [currencies, setCurrencies] = useState<string[]>([]);
  const [limits, setLimits] = useState<Record<string, LimitDraft>>({});
  const [fees, setFees] = useState<FeeRowDraft[]>([]);
  const [settingsDraft, setSettingsDraft] = useState<SettingsDraft>({});
  const [settingsText, setSettingsText] = useState('{}');
  const [allowExperimental, setAllowExperimental] = useState(false);
  const [testFirst, setTestFirst] = useState(true);
  const [skipReason, setSkipReason] = useState('');
  const [stepError, setStepError] = useState<string | null>(null);
  const [created, setCreated] = useState<Connection | null>(null);

  // Stripe and Adyen issue the webhook secret once they have the webhook URL: it is asked for at the end.
  const nowFields = adapter?.credentials.filter((f) => !f.after_webhook) ?? [];
  const currency = currencies[0] ?? adapter?.currencies[0] ?? 'INR';

  const create = useApiMutation({
    fn: (body: CreateConnectionRequest, key) => connections.create(body, key),
    invalidate: [['connections']],
    successMessage: 'Connection created.',
    onSuccess: (c) => {
      setCreds({}); // drop secrets from memory as soon as possible
      setCreated(c);
    },
  });
  const validate = useApiMutation({
    fn: (id: string, key) => connections.validate(id, key),
    silentError: false,
  });

  const built = buildRequest();

  function buildRequest(): CreateConnectionRequest | string {
    if (!adapter) return 'Choose a provider';
    const lim: CreateConnectionRequest['limits'] = {};
    for (const m of methods) {
      const d = limits[m];
      if (!d) continue;
      const entry: { min_amount?: number; max_amount?: number } = {};
      if (d.min.trim()) {
        const v = parseMajorToMinor(d.min, currency);
        if (v === null) return `Minimum for ${m} must be an amount in ${currency}`;
        entry.min_amount = v;
      }
      if (d.max.trim()) {
        const v = parseMajorToMinor(d.max, currency);
        if (v === null) return `Maximum for ${m} must be an amount in ${currency}`;
        entry.max_amount = v;
      }
      if (entry.min_amount !== undefined && entry.max_amount !== undefined && entry.min_amount > entry.max_amount) {
        return `Minimum for ${m} is above its maximum`;
      }
      if (Object.keys(entry).length) lim[m] = entry;
    }
    const feeRows: FeeScheduleRow[] = [];
    for (const d of fees) {
      const r = draftToFeeRow(d, currency);
      if (typeof r === 'string') return r;
      feeRows.push(r);
    }
    let settings: Record<string, unknown>;
    try {
      const parsed: unknown = JSON.parse(settingsText || '{}');
      if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return 'More settings must be a JSON object';
      settings = { ...(parsed as Record<string, unknown>), ...draftToSettings(settingsDraft) };
    } catch {
      return 'More settings is not valid JSON';
    }
    return {
      provider: adapter.code,
      display_name: displayName.trim() || adapter.display_name,
      environment,
      credentials: Object.fromEntries(Object.entries(creds).filter(([, v]) => v !== '')),
      enabled_methods: methods,
      currencies,
      limits: lim,
      fees: feeRows,
      settings,
      allow_experimental: allowExperimental,
      ...(environment === 'live'
        ? testFirst
          ? { status: 'disabled_for_new_payments' as const }
          : { status: 'active' as const, skip_check: true, skip_check_reason: skipReason.trim() }
        : {}),
    };
  }

  const next = (e?: FormEvent) => {
    e?.preventDefault();
    setStepError(null);
    if (step === 0 && !adapter) return setStepError('Choose a provider to continue.');
    if (step === 1 && adapter) {
      const missing = missingCredentials(nowFields, creds);
      if (missing.length) return setStepError(`Required: ${missing.join(', ')}`);
      if (nowFields.some((f) => credentialProblem(f, creds[f.name] ?? ''))) return setStepError('Check the marked credentials.');
    }
    if (step === 2) {
      if (methods.length === 0) return setStepError('Enable at least one payment method.');
      if (currencies.length === 0) return setStepError('Enable at least one currency.');
    }
    if (step === 2 && adapter) {
      const missing = missingSettings(adapter.settings_schema, settingsDraft);
      if (missing.length) return setStepError(`Required setting: ${missing.join(', ')}`);
    }
    if (step >= 2 && typeof built === 'string' && step < 4) {
      // Only block on errors relevant to the steps completed so far.
      if (step === 2 && /Minimum|Maximum|settings/.test(built)) return setStepError(built);
      if (step === 3 && /fee|percent|tax|fixed/i.test(built)) return setStepError(built);
    }
    setStep((s) => Math.min(s + 1, STEPS.length - 1));
  };

  if (created) {
    return (
      <>
        <PageHeader breadcrumb={{ to: '/providers', label: 'Providers' }} title="Connection created" />
        <Section title={`Set up ${adapter?.display_name ?? 'the provider'}`} id="wiz-webhook">
          <ProviderSetup connection={created} adapter={adapter} />
          {validate.data && (
            <Callout tone={validate.data.valid ? 'info' : 'danger'}>
              {validate.data.valid ? (
                <Badge tone="success">Credentials valid</Badge>
              ) : (
                <>
                  <Badge tone="danger">Validation failed</Badge>
                  <ul>
                    {validate.data.issues.map((i) => (
                      <li key={`${i.path}-${i.code}`}>{i.message}</li>
                    ))}
                  </ul>
                </>
              )}
            </Callout>
          )}
          <div className="form-actions">
            <Button onClick={() => validate.mutate(created.id)} loading={validate.isPending}>
              Validate credentials now
            </Button>
            <Link className="btn btn--primary" to={`/providers/${created.id}`}>
              Open connection and test it
            </Link>
          </div>
        </Section>
      </>
    );
  }

  return (
    <>
      <PageHeader breadcrumb={{ to: '/providers', label: 'Providers' }} title="Add connection" subtitle={`New ${environment} connection`} />
      <ol className="stepper" aria-label="Steps">
        {STEPS.map((s, i) => (
          <li key={s} className={i === step ? 'stepper__step stepper__step--current' : i < step ? 'stepper__step stepper__step--done' : 'stepper__step'} aria-current={i === step ? 'step' : undefined}>
            <span className="stepper__num">{i + 1}</span> {s}
            {i < step && <span className="sr-only"> (completed)</span>}
          </li>
        ))}
      </ol>

      <form onSubmit={next} className="card form" aria-labelledby="wiz-step-title">
        <h2 id="wiz-step-title">
          Step {step + 1}: {STEPS[step]}
        </h2>

        {step === 0 && (
          <QueryState query={q} isEmpty={(q.data?.data.length ?? 0) === 0} empty={<EmptyState title="No adapters installed" />}>
            <fieldset className="fieldset">
              <legend>Provider</legend>
              <div className="adapter-grid">
                {(q.data?.data ?? []).map((a) => {
                  const disabled = environment === 'live' && !a.live_allowed;
                  return (
                    <label key={a.code} className={`adapter-card${adapter?.code === a.code ? ' adapter-card--selected' : ''}${disabled ? ' adapter-card--disabled' : ''}`}>
                      <input
                        type="radio"
                        name="adapter"
                        value={a.code}
                        checked={adapter?.code === a.code}
                        disabled={disabled}
                        onChange={() => {
                          setAdapter(a);
                          setCreds({});
                          setSettingsDraft({});
                          setSettingsText('{}');
                          setMethods(a.methods.filter((m) => m.verified).map((m) => m.type));
                          // Not the first of a long alphabetical list (AED) when the usual one is there.
                          setCurrencies(a.currencies.includes('INR') ? ['INR'] : a.currencies.slice(0, 1));
                          setDisplayName(`${a.display_name} ${environment}`);
                        }}
                      />
                      <span className="adapter-card__name">{a.display_name}</span>
                      <span className="small">
                        v{a.version} · <MaturityBadge maturity={a.maturity} />
                      </span>
                      {disabled && <span className="small">Not allowed in live mode</span>}
                      {a.plugin && (
                        <span className="small">
                          <Badge tone={a.plugin.state === 'up' ? 'success' : 'danger'} title="Runs as a separate program next to PayMesh">
                            Plugin {a.plugin.state}
                          </Badge>
                        </span>
                      )}
                      {a.plugin && a.plugin.state !== 'up' && (
                        <span className="small">Its connections cannot take payments until it is back. Your operator can see why in the PayMesh logs.</span>
                      )}
                      {isHttpsUrl(a.docs_url) && (
                        <a href={a.docs_url} target="_blank" rel="noreferrer noopener" className="small">
                          Adapter docs
                        </a>
                      )}
                    </label>
                  );
                })}
              </div>
            </fieldset>
          </QueryState>
        )}

        {step === 1 && adapter && (
          <>
            <TextField label="Display name" value={displayName} onChange={(e) => setDisplayName(e.target.value)} required />
            <Callout tone="info">
              Credentials are sent once over TLS, stored encrypted and never returned by the API. Use {environment} credentials from your{' '}
              {adapter.display_name} account.
            </Callout>
            <CredentialFields fields={nowFields} values={creds} onChange={setCreds} />
            {nowFields.length < adapter.credentials.length && (
              <p className="muted small">{adapter.display_name} shows the webhook secret once it has the webhook URL. You add it after the connection is created.</p>
            )}
          </>
        )}

        {step === 2 && adapter && (
          <>
            <CheckboxGroup
              legend="Enabled methods"
              hint="Unverified methods are experimental for this adapter."
              options={adapter.methods.map((m) => ({ value: m.type, label: `${humanize(m.type)}${m.verified ? '' : ' (unverified)'} — ${m.flows.join(', ')}` }))}
              value={methods}
              onChange={setMethods}
            />
            <CheckboxGroup legend="Currencies" options={adapter.currencies} value={currencies} onChange={setCurrencies} />
            {methods.length > 0 && (
              <fieldset className="fieldset">
                <legend>Amount limits per method ({currency}, optional)</legend>
                {methods.map((m) => (
                  <div className="fee-row" key={m} role="group" aria-label={`Limits for ${humanize(m)}`}>
                    <TextField
                      label={`${humanize(m)} minimum`}
                      inputMode="decimal"
                      value={limits[m]?.min ?? ''}
                      onChange={(e) => setLimits({ ...limits, [m]: { min: e.target.value, max: limits[m]?.max ?? '' } })}
                    />
                    <TextField
                      label={`${humanize(m)} maximum`}
                      inputMode="decimal"
                      value={limits[m]?.max ?? ''}
                      onChange={(e) => setLimits({ ...limits, [m]: { min: limits[m]?.min ?? '', max: e.target.value } })}
                    />
                  </div>
                ))}
              </fieldset>
            )}
            {environment === 'live' && (
              <CheckboxField
                label="Allow experimental capabilities in live mode"
                hint="When off, capabilities below test_account_verified are excluded from live routing."
                checked={allowExperimental}
                onChange={(e) => setAllowExperimental(e.target.checked)}
              />
            )}
            <SettingsFields schema={adapter.settings_schema} values={settingsDraft} onChange={setSettingsDraft} />
            {hasNestedSettings(adapter.settings_schema) && (
              <TextAreaField
                label="More settings (JSON)"
                hint={`Schema: ${JSON.stringify(adapter.settings_schema).slice(0, 300)}`}
                rows={4}
                spellCheck={false}
                className="mono-input"
                value={settingsText}
                onChange={(e) => setSettingsText(e.target.value)}
              />
            )}
          </>
        )}

        {step === 3 && adapter && <FeeScheduleEditor rows={fees} onChange={setFees} methods={methods} currency={currency} />}

        {step === 4 && adapter && (
          <>
            {typeof built === 'string' ? (
              <Callout tone="danger">{built}</Callout>
            ) : (
              <>
                <DescriptionList
                  items={[
                    ['Provider', `${adapter.display_name} (v${adapter.version})`],
                    ['Display name', built.display_name],
                    ['Environment', environment === 'live' ? <Badge tone="live">Live</Badge> : 'Test'],
                    ['Credentials', `${Object.keys(built.credentials).length} field(s) provided (values hidden)`],
                    ['Methods', built.enabled_methods.map(humanize).join(', ')],
                    ['Currencies', built.currencies.join(', ')],
                    [
                      'Limits',
                      Object.keys(built.limits).length
                        ? Object.entries(built.limits)
                            .map(([m, l]) => `${m}: ${l.min_amount !== undefined ? formatMoney(l.min_amount, currency) : '—'} – ${l.max_amount !== undefined ? formatMoney(l.max_amount, currency) : '—'}`)
                            .join('; ')
                        : 'None',
                    ],
                    [
                      'Fees',
                      built.fees.length
                        ? built.fees
                            .map((f) => `${f.method}${f.network ? `/${f.network}` : ''}: ${formatBps(f.percent_bps)} + ${formatMoney(f.fixed, currency)}${f.tax_bps !== undefined ? ` (+${formatBps(f.tax_bps)} tax)` : ''}`)
                            .join('; ')
                        : 'None',
                    ],
                  ]}
                />
                {environment === 'live' && (
                  <>
                    <CheckboxField
                      label="Test it before customers can use it (recommended)"
                      hint="The connection stays off for customers. Make a test payment on its page, then enable it."
                      checked={testFirst}
                      onChange={(e) => setTestFirst(e.target.checked)}
                    />
                    {!testFirst && (
                      <>
                        <Callout tone="warning">Customers can pay through this connection as soon as it is created, before anything has proved that it works.</Callout>
                        <TextAreaField
                          label="Why customers may use it at once"
                          hint="At least 10 characters. Kept in the audit log with your name."
                          required
                          rows={2}
                          maxLength={500}
                          value={skipReason}
                          onChange={(e) => setSkipReason(e.target.value)}
                        />
                      </>
                    )}
                  </>
                )}
              </>
            )}
          </>
        )}

        {stepError && (
          <p className="form-error" role="alert">
            {stepError}
          </p>
        )}

        <div className="form-actions">
          {step > 0 && (
            <Button onClick={() => setStep((s) => s - 1)} disabled={create.isPending}>
              Back
            </Button>
          )}
          {step < STEPS.length - 1 ? (
            <Button type="submit" variant="primary">
              Continue
            </Button>
          ) : (
            <Button
              variant="primary"
              loading={create.isPending}
              disabled={typeof built === 'string' || (environment === 'live' && !testFirst && [...skipReason.trim()].length < 10)}
              onClick={() => typeof built !== 'string' && create.mutate(built)}
            >
              Create connection
            </Button>
          )}
        </div>
      </form>
    </>
  );
}
