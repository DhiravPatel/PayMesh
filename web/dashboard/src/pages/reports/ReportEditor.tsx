import { useEffect, useId, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { reportSchedules } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import type { ReportSchedule } from '../../api/types';
import { Button } from '../../components/Button';
import { CheckboxField, CheckboxGroup, SelectField, TextField } from '../../components/Field';
import { Callout, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading } from '../../components/States';
import { humanize, sentence } from '../../lib/format';
import { useLeaveWarning } from '../../lib/leave';
import { useCan } from '../../lib/permissions';
import { CURRENCIES, useTenant } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { memberLabel, useRecipients } from './members';
import {
  EXPORT_OBJECTS,
  FORMATS,
  FREQUENCIES,
  KINDS,
  MAX_NAME,
  MAX_RECIPIENTS,
  WEEKDAYS,
  coversWords,
  createBody,
  draftOf,
  emptyDraft,
  errorPlace,
  hourLabel,
  kindLabel,
  ordinal,
  readDraft,
  scheduleWords,
  updateBody,
  whyNot,
} from './schedule';
import type { FieldName, ReportDraft } from './schedule';

/** The server's message as a sentence; one that starts with an id (usr_…) keeps it as it is. */
const say = (message: string) => (/^[a-z]+_[0-9A-Za-z]/.test(message) ? message : sentence(message));

/** Schedules a report (/reports/new), or changes one (/reports/:id/edit). */
export default function ReportEditor() {
  const { id } = useParams();
  const canManage = useCan('exports');
  const tenant = useTenant();
  const q = useQuery({ queryKey: ['report_schedules', 'detail', id], queryFn: () => reportSchedules.get(id!), enabled: id !== undefined });
  const title = id ? 'Edit report' : 'Schedule a report';
  const breadcrumb = id ? { to: `/reports/${id}`, label: q.data?.name ?? 'Report' } : { to: '/reports', label: 'Reports' };

  if ((id && q.isPending) || tenant.isPending) return <Loading />;
  if (id && !q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  return (
    <>
      <PageHeader breadcrumb={breadcrumb} title={title} />
      {canManage ? (
        <ReportForm key={id ?? 'new'} schedule={q.data} currency={tenant.data?.default_currency || 'INR'} tz={tenant.data?.timezone || 'UTC'} />
      ) : (
        <Callout>Your role cannot change reports. Owners, admins, finance and auditors can.</Callout>
      )}
    </>
  );
}

function ReportForm({ schedule: current, currency, tz }: { schedule?: ReportSchedule; currency: string; tz: string }) {
  const navigate = useNavigate();
  const { user } = useSession();
  const form = useRef<HTMLFormElement>(null);
  // The form starts from the schedule as it was when it was opened.
  const [saved] = useState(current);
  const [initial] = useState(() => (saved ? draftOf(saved) : emptyDraft(user ? [user.id] : [])));
  const [d, setD] = useState<ReportDraft>(initial);
  // Every active member (all may read a summary), and those who may receive an export. Both are loaded
  // for a new report, so that choosing another kind shows at once who may receive it.
  const everyone = useRecipients('summary');
  const exporters = useRecipients('export', !saved || saved.kind === 'export');
  const eligible = d.kind === 'export' ? exporters : everyone;
  const [tried, setTried] = useState(0);
  const dirty = JSON.stringify(d) !== JSON.stringify(initial);
  useLeaveWarning(dirty);

  const save = useApiMutation({
    fn: (draft: ReportDraft, key) => (saved ? reportSchedules.update(saved.id, updateBody(draft, saved), key) : reportSchedules.create(createBody(draft), key)),
    invalidate: [['report_schedules']],
    silentError: true,
    successMessage: saved ? 'Report saved.' : 'Report scheduled.',
    onSuccess: (s) => navigate(`/reports/${s.id}`),
  });

  // Who cannot receive this kind of report. Like the server, recipients are checked only when they
  // change: one who left or lost the permission later is skipped when a report is sent.
  const unchanged = saved !== undefined && d.recipients.length === saved.recipients.length && d.recipients.every((r) => saved.recipients.includes(r));
  const blocked = unchanged || !eligible.data ? [] : d.recipients.filter((r) => !eligible.byId(r));
  const local = readDraft(d, blocked);
  const refused = isApiError(save.error) ? errorPlace(save.error.param) : null;
  const errors: Partial<Record<FieldName, string>> = tried === 0 ? {} : { ...(refused ? { [refused]: say(save.error!.message) } : {}), ...local };
  const err = (name: FieldName) => errors[name] ?? null;

  // A change answers the server's refusal.
  const update = (change: Partial<ReportDraft>) => {
    setD((x) => ({ ...x, ...change }));
    if (save.isError) save.reset();
  };

  const serverError = save.error;
  useEffect(() => {
    if (tried > 0) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [tried]);
  useEffect(() => {
    if (serverError) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [serverError]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTried(tried + 1);
    if (Object.keys(local).length > 0) return;
    if (saved && Object.keys(updateBody(d, saved)).length === 0) navigate(`/reports/${saved.id}`);
    else save.mutate(d);
  };

  const problems = Object.keys(errors).length;
  const codes = !d.currency || CURRENCIES.includes(d.currency) ? CURRENCIES : [d.currency, ...CURRENCIES];
  const currencies = [{ value: '', label: `Account’s currency (${currency})` }, ...codes.map((c) => ({ value: c, label: c }))];

  return (
    <form ref={form} onSubmit={submit} noValidate aria-label={saved ? 'Edit report' : 'Schedule a report'}>
      <Section title="Report" id="report-what">
        <TextField
          label="Name"
          hint="The subject of the e-mail starts with it."
          value={d.name}
          onChange={(e) => update({ name: e.target.value })}
          error={err('name')}
          maxLength={MAX_NAME}
          required
        />
        {saved ? (
          <TextField label="Kind" value={kindLabel(saved.kind)} readOnly hint="The kind of a report never changes." />
        ) : (
          <KindChoice value={d.kind} onChange={(kind) => update({ kind })} error={err('kind')} />
        )}
        {d.kind === 'summary' ? (
          <SelectField
            label="Currency"
            hint={d.currency ? 'The amounts of the summary are in this currency.' : 'The amounts of the summary are in the account’s currency, also if it changes.'}
            value={d.currency}
            onChange={(e) => update({ currency: e.target.value })}
            error={err('currency')}
            options={currencies}
          />
        ) : (
          <>
            <CheckboxGroup legend="Records" options={EXPORT_OBJECTS} value={d.objects} onChange={(objects) => update({ objects })} />
            {err('objects') && (
              <p className="field__error" role="alert">
                {err('objects')}
              </p>
            )}
            <SelectField label="Format" value={d.format} onChange={(e) => update({ format: e.target.value as ReportDraft['format'] })} error={err('format')} options={FORMATS} />
          </>
        )}
      </Section>

      <Section title="When" id="report-when">
        <div className="grid-3">
          <SelectField
            label="Frequency"
            hint={coversWords(d.frequency)}
            value={d.frequency}
            onChange={(e) => update({ frequency: e.target.value as ReportDraft['frequency'] })}
            error={err('frequency')}
            options={FREQUENCIES}
          />
          {d.frequency === 'weekly' && (
            <SelectField
              label="Day of the week"
              value={String(d.weekday)}
              onChange={(e) => update({ weekday: Number(e.target.value) })}
              error={err('weekday')}
              options={WEEKDAYS.slice(1).map((w, i) => ({ value: String(i + 1), label: w }))}
            />
          )}
          {d.frequency === 'monthly' && (
            <SelectField
              label="Day of the month"
              hint="Up to the 28th, so that it is sent every month."
              value={String(d.monthDay)}
              onChange={(e) => update({ monthDay: Number(e.target.value) })}
              error={err('month_day')}
              options={Array.from({ length: 28 }, (_, i) => ({ value: String(i + 1), label: ordinal(i + 1) }))}
            />
          )}
          <SelectField
            label="Hour"
            hint={`In the account’s time zone, ${tz}.`}
            value={String(d.hour)}
            onChange={(e) => update({ hour: Number(e.target.value) })}
            error={err('hour')}
            options={Array.from({ length: 24 }, (_, h) => ({ value: String(h), label: hourLabel(h) }))}
          />
        </div>
        <p className="muted small">
          {scheduleWords({ frequency: d.frequency, weekday: d.weekday, month_day: d.monthDay, hour: d.hour })} ({tz}).
        </p>
      </Section>

      <Section title="Recipients" id="report-who">
        <Recipients draft={d} saved={saved} everyone={everyone} eligible={eligible} onChange={(recipients) => update({ recipients })} error={err('recipients')} />
      </Section>

      {save.isError && !refused && (
        <p className="form-error" role="alert">
          {describeError(save.error)}
          {isApiError(save.error) && save.error.requestId ? ` (request ${save.error.requestId})` : ''}
        </p>
      )}
      {problems > 0 && (
        <p className="form-error" role="alert">
          Not saved. {problems === 1 ? 'One field has a problem' : `${problems} fields have a problem`}, marked above.
        </p>
      )}
      <div className="form-actions">
        <Link to={saved ? `/reports/${saved.id}` : '/reports'} className="btn btn--secondary">
          Cancel
        </Link>
        <Button type="submit" variant="primary" loading={save.isPending}>
          {saved ? 'Save changes' : 'Schedule report'}
        </Button>
      </div>
    </form>
  );
}

function KindChoice({ value, onChange, error }: { value: ReportDraft['kind']; onChange: (kind: ReportDraft['kind']) => void; error: string | null }) {
  const name = useId();
  return (
    <fieldset className="fieldset">
      <legend>Kind</legend>
      {KINDS.map((k) => (
        <div key={k.value} className="field field--checkbox">
          <input id={`${name}-${k.value}`} type="radio" name={name} value={k.value} checked={value === k.value} onChange={() => onChange(k.value)} aria-describedby={`${name}-${k.value}-hint`} />
          <label htmlFor={`${name}-${k.value}`}>{k.label}</label>
          <p id={`${name}-${k.value}-hint`} className="field__hint">
            {k.hint}
          </p>
        </div>
      ))}
      {error && (
        <p className="field__error" role="alert">
          {error}
        </p>
      )}
    </fieldset>
  );
}

type RecipientList = ReturnType<typeof useRecipients>;

/**
 * The members who receive the report, from the server's lists of who may receive each kind. A member
 * who may not receive this kind cannot be chosen (one already chosen can be taken off). Chosen members
 * who are in no list any more (they left, or lost the permission) are shown by id, to be taken off.
 */
function Recipients({
  draft: d,
  saved,
  everyone,
  eligible,
  onChange,
  error,
}: {
  draft: ReportDraft;
  saved?: ReportSchedule;
  everyone: RecipientList;
  eligible: RecipientList;
  onChange: (recipients: string[]) => void;
  error: string | null;
}) {
  const { environment } = useSession();
  const hintId = useId();
  const members = [...everyone.list, ...eligible.list.filter((m) => !everyone.byId(m.id))];
  const known = new Set(members.map((m) => m.id));
  // Chosen, but not a member who may receive any report now.
  const others = [...new Set([...(saved?.recipients ?? []), ...d.recipients])].filter((id) => !known.has(id));
  const toggle = (id: string, on: boolean) => onChange(on ? [...d.recipients, id] : d.recipients.filter((r) => r !== id));
  const what = d.kind === 'export' ? 'An export can go to owners, admins, finance and auditors.' : 'A summary can go to every member.';
  const failed = [everyone, eligible].find((q) => q.isError && !q.data);

  return (
    <fieldset className="fieldset fieldset--plain" aria-describedby={hintId}>
      <legend className="sr-only">Recipients</legend>
      <p id={hintId} className="field__hint">
        Members of the account, up to {MAX_RECIPIENTS}. {what} Members who leave the account are skipped.
      </p>
      {failed ? (
        <ErrorState title="Could not load the members" error={failed.error} onRetry={() => void failed.refetch()} />
      ) : everyone.isPending || eligible.isPending ? (
        <Loading label="Loading members…" />
      ) : (
        <div className="checkbox-grid">
          {members.map((m) => {
            const checked = d.recipients.includes(m.id);
            const problem = eligible.byId(m.id) ? null : whyNot(m, d.kind, environment);
            return (
              <CheckboxField
                key={m.id}
                label={memberLabel(m)}
                hint={problem ?? humanize(m.role)}
                checked={checked}
                disabled={problem !== null && !checked}
                onChange={(e) => toggle(m.id, e.target.checked)}
              />
            );
          })}
          {others.map((id) => (
            <CheckboxField
              key={id}
              label={<span className="mono">{id}</span>}
              hint="Can no longer receive this report: not an active member any more."
              checked={d.recipients.includes(id)}
              disabled={!d.recipients.includes(id)}
              onChange={(e) => toggle(id, e.target.checked)}
            />
          ))}
        </div>
      )}
      {error && (
        <p className="field__error" role="alert">
          {error}
        </p>
      )}
      <p className="muted small" aria-live="polite">
        {d.recipients.length === 1 ? '1 member chosen.' : `${d.recipients.length} members chosen.`}
      </p>
    </fieldset>
  );
}
