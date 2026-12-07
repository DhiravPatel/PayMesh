import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { tenant as tenantApi } from '../../api/endpoints';
import { describeError } from '../../api/errors';
import type { RequireMfa } from '../../api/types';
import { Button } from '../../components/Button';
import { SelectField } from '../../components/Field';
import { Callout, Section } from '../../components/Misc';
import { useReauth } from '../../components/Reauth';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';

const OPTIONS = [
  { value: 'off', label: 'Off' },
  { value: 'admins', label: 'Owners and admins' },
  { value: 'all', label: 'Everyone' },
];

const EFFECT: Record<string, string> = {
  off: 'Members decide for themselves whether to use two-step verification.',
  admins: 'Owners and admins must set up two-step verification before they can use this account.',
  all: 'Every member must set up two-step verification before they can use this account.',
};

export function requireMfaOf(settings: Record<string, unknown> | undefined): RequireMfa {
  const v = settings?.require_mfa;
  return typeof v === 'string' && v ? v : 'off';
}

/**
 * Account setting settings.require_mfa (owner only: the tenant:dangerous permission). Any change,
 * relaxing it included, needs the owner's own session to be confirmed with a second factor (the
 * server answers 409 otherwise), so an owner who has one but signed in before using it
 * re-authenticates first.
 */
export function RequireMfaSetting() {
  const q = useTenant();
  const canEdit = useCan('tenant:dangerous');
  const { user, mfaVerified, refresh } = useSession();
  const reauth = useReauth();
  const current = requireMfaOf(q.data?.settings);
  const [value, setValue] = useState<RequireMfa>(current);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setValue(current), [current]);

  const save = useApiMutation({
    fn: (v: RequireMfa, key) => tenantApi.update({ settings: { require_mfa: v } }, key),
    invalidate: [['tenant']],
    silentError: true,
    successMessage: (_r, v) => (v === 'off' ? 'Two-step verification is no longer required.' : 'Two-step verification requirement saved.'),
    onSuccess: () => void refresh(),
  });

  if (!q.data) return null; // the account settings form above shows loading and errors
  const changing = value !== current;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    if (user?.mfa_enabled && !mfaVerified && !(await reauth())) return;
    try {
      await save.mutateAsync(value);
    } catch (err) {
      setError(describeError(err));
    }
  };

  return (
    <Section title="Two-step verification" id="tenant-mfa">
      <form className="form" onSubmit={submit} aria-label="Two-step verification requirement">
        <SelectField
          label="Require two-step verification"
          hint={EFFECT[value] ?? `Current value: ${value}.`}
          value={value}
          onChange={(e) => setValue(e.target.value)}
          options={OPTIONS.some((o) => o.value === value) ? OPTIONS : [...OPTIONS, { value, label: value }]}
          disabled={!canEdit}
        />
        {canEdit && changing && !user?.mfa_enabled && (
          <Callout tone="warning">
            Turn on two-step verification for yourself first, in <Link to="/settings/security">Settings → Security</Link>.
          </Callout>
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        {canEdit ? (
          <div className="form-actions">
            <Button type="submit" variant="primary" loading={save.isPending} disabled={!changing}>
              Save requirement
            </Button>
          </div>
        ) : (
          <p className="muted small">Only owners can change this.</p>
        )}
      </form>
    </Section>
  );
}
