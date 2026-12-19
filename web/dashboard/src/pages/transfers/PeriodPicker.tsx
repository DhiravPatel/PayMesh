import { useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { SelectField, TextField } from '../../components/Field';
import { isoDate } from '../../lib/format';
import { useDays } from '../../lib/queries';
import { PERIODS, monthDays, periodError, periodFrom } from './period';
import type { PeriodKey } from './period';

/** The period of a statement, kept in the address. range is null while it is not a valid one. */
export function usePeriod() {
  const days = useDays();
  const [params, setParams] = useSearchParams();
  const [custom, setCustom] = useState(false);
  const today = isoDate(new Date(), days.tz);
  const found = periodFrom(params, today);
  const { from, to } = found;
  const error = periodError(from, to);
  const set = (p: { from: string; to: string }) =>
    setParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.set('from', p.from);
        next.set('to', p.to);
        return next;
      },
      { replace: true },
    );
  const [start, end] = error ? [] : [days.start(from), days.end(to)];
  return {
    key: (custom ? 'custom' : found.key) as PeriodKey,
    from,
    to,
    error,
    tz: days.tz,
    hint: days.hint,
    /** [from, to) as times, once the account's time zone is known. */
    range: days.ready && start && end ? { from: start, to: end } : null,
    setKey: (k: PeriodKey) => {
      setCustom(k === 'custom');
      set(k === 'custom' ? { from, to } : monthDays(k, today));
    },
    setDays: (p: { from: string; to: string }) => {
      setCustom(true);
      set(p);
    },
  };
}

export function PeriodPicker({ period: p }: { period: ReturnType<typeof usePeriod> }) {
  return (
    <div className="filters__form filters__form--inline" role="search" aria-label="Statement period">
      <SelectField label="Period" value={p.key} onChange={(e) => p.setKey(e.target.value as PeriodKey)} options={PERIODS} />
      {p.key === 'custom' && (
        <>
          <TextField label="From" type="date" hint={p.hint} value={p.from} onChange={(e) => p.setDays({ from: e.target.value, to: p.to })} />
          <TextField label="To" type="date" hint={p.hint} value={p.to} error={p.error ?? undefined} onChange={(e) => p.setDays({ from: p.from, to: e.target.value })} />
        </>
      )}
    </div>
  );
}
