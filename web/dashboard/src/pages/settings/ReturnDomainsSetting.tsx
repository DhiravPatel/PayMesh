import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { tenant as tenantApi } from '../../api/endpoints';
import { describeError } from '../../api/errors';
import { Button } from '../../components/Button';
import { TextAreaField } from '../../components/Field';
import { Section } from '../../components/Misc';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';

const MAX_DOMAINS = 50;
// The server's rule (internal/tenant domainRe).
const DOMAIN = /^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$/;

function domainsOf(settings: Record<string, unknown> | undefined): string[] {
  const v = settings?.return_url_domains;
  return Array.isArray(v) ? v.filter((d): d is string => typeof d === 'string') : [];
}

/** The domain in one entry: people paste whole URLs, and international names need their ASCII form. */
function toDomain(entry: string): string {
  const bare = entry.replace(/^https?:\/\//i, '');
  const wildcard = bare.startsWith('*.');
  try {
    const host = new URL(`https://${wildcard ? bare.slice(2) : bare}`).hostname.replace(/\.$/, '');
    return (wildcard ? '*.' : '') + host;
  } catch {
    return bare;
  }
}

export function parseDomains(text: string): { domains: string[]; error: string | null } {
  const domains = Array.from(new Set(text.split(/[\s,;]+/).filter(Boolean).map(toDomain)));
  const bad = domains.find((d) => d.length > 253 || !DOMAIN.test(d));
  if (bad) return { domains, error: `“${bad}” is not a domain. Use a name such as shop.example.com or *.example.com.` };
  if (domains.length > MAX_DOMAINS) return { domains, error: `Enter at most ${MAX_DOMAINS} domains.` };
  return { domains, error: null };
}

/** Account setting settings.return_url_domains (owner only: the tenant:dangerous permission). */
export function ReturnDomainsSetting() {
  const q = useTenant();
  const canEdit = useCan('tenant:dangerous');
  const saved = domainsOf(q.data?.settings).join('\n');
  const [text, setText] = useState(saved);
  const [invalid, setInvalid] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setText(saved), [saved]);

  const save = useApiMutation({
    fn: (domains: string[], key) => tenantApi.update({ settings: { return_url_domains: domains } }, key),
    invalidate: [['tenant']],
    silentError: true,
    successMessage: (_r, d) => (d.length ? 'Allowed return domains saved.' : 'Customers can now return to any https address.'),
  });

  if (!q.data) return null; // the account settings form above shows loading and errors
  const parsed = parseDomains(text);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    setInvalid(parsed.error);
    if (parsed.error) return;
    try {
      await save.mutateAsync(parsed.domains);
      setText(parsed.domains.join('\n'));
    } catch (err) {
      setError(describeError(err));
    }
  };

  return (
    <Section title="Return addresses" id="tenant-return-domains">
      <form className="form" onSubmit={submit} aria-label="Allowed return domains" noValidate>
        <TextAreaField
          label="Allowed return domains"
          hint="One per line, such as shop.example.com, or *.example.com for every subdomain. New payments, checkout sessions, payment links and mandates with a return_url on another domain are refused, and customers are no longer sent to a domain you remove. Leave empty to allow any https address. localhost stays allowed in test mode."
          rows={4}
          className="mono-input"
          placeholder="shop.example.com"
          spellCheck={false}
          autoCapitalize="none"
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            setInvalid(null);
          }}
          error={invalid}
          disabled={!canEdit}
        />
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        {canEdit ? (
          <div className="form-actions">
            <Button type="submit" variant="primary" loading={save.isPending} disabled={parsed.domains.join('\n') === saved}>
              Save domains
            </Button>
          </div>
        ) : (
          <p className="muted small">Only owners can change the allowed domains.</p>
        )}
      </form>
    </Section>
  );
}
