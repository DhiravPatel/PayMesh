import { useState } from 'react';
import type { FormEvent } from 'react';
import { connections } from '../../api/endpoints';
import type { AdapterManifest, Connection } from '../../api/types';
import { Button } from '../../components/Button';
import { Callout, CopyButton, Mono } from '../../components/Misc';
import { useApiMutation } from '../../lib/useApiMutation';
import { CredentialFields } from './connectionForms';

/** Whether a provider can reach the URL: their servers refuse plain http and local addresses. */
export function isPublicUrl(url: string): boolean {
  try {
    const u = new URL(url);
    return u.protocol === 'https:' && !/^(localhost|.*\.(localhost|local|internal)|127\..*|10\..*|192\.168\..*|\[::1\])$/.test(u.hostname);
  } catch {
    return false;
  }
}

/** What to do in the provider's dashboard: the webhook URL, its events and the steps of this provider. */
export function ProviderSetup({ connection: c, adapter }: { connection: Connection; adapter?: AdapterManifest | null }) {
  const events = adapter?.webhook_events ?? [];
  const sandbox = c.provider === 'sandbox';
  return (
    <>
      <p>
        {sandbox
          ? 'The sandbox sends its webhooks to this URL on its own. There is nothing to set up.'
          : 'Add this webhook URL in the provider’s dashboard. Without it, PayMesh learns about payments late or not at all.'}
      </p>
      <div className="secret-box">
        <Mono>{c.webhook_url}</Mono>
        <CopyButton value={c.webhook_url} label="Copy webhook URL" />
      </div>
      {!sandbox && !isPublicUrl(c.webhook_url) && (
        <Callout tone="warning">
          Providers cannot reach this address. It must be public and begin with https://. Set PAYMESH_PUBLIC_BASE_URL to the public address of PayMesh.
        </Callout>
      )}
      {(adapter?.setup?.length ?? 0) > 0 && (
        <>
          <h3>Steps in the provider’s dashboard</h3>
          <ol>
            {adapter!.setup!.map((s) => (
              <li key={s}>{s}</li>
            ))}
          </ol>
        </>
      )}
      {!sandbox && events.length > 0 && (
        <details>
          <summary>Webhook events to choose ({events.length})</summary>
          <ul>
            {events.map((e) => (
              <li key={e}>
                <Mono>{e}</Mono>
              </li>
            ))}
          </ul>
          <CopyButton value={events.join('\n')} label="Copy events" />
        </details>
      )}
      <WebhookSecretForm connection={c} adapter={adapter} />
    </>
  );
}

/** Asks for the webhook secret that the provider issued with the webhook, while it is missing. */
function WebhookSecretForm({ connection: c, adapter }: { connection: Connection; adapter?: AdapterManifest | null }) {
  const fields = (adapter?.credentials ?? []).filter((f) => f.after_webhook && !(c.credential_fields ?? []).includes(f.name));
  const [values, setValues] = useState<Record<string, string>>({});
  const [done, setDone] = useState(false);
  const save = useApiMutation({
    fn: (v: Record<string, string>, key) => connections.rotateCredentials(c.id, v, 0, key),
    invalidate: [['connections']],
    successMessage: 'Webhook secret saved.',
    onSuccess: () => {
      setValues({});
      setDone(true);
    },
  });
  if (fields.length === 0 || done) return null;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    save.mutate(values);
  };
  return (
    <form className="form" onSubmit={submit} aria-label="Webhook secret">
      <Callout tone="warning">One thing is missing: the provider shows the webhook’s secret after you have added the URL. Until it is saved here, PayMesh refuses the webhooks.</Callout>
      <CredentialFields fields={fields} values={values} onChange={setValues} />
      <div className="form-actions">
        <Button type="submit" variant="primary" loading={save.isPending} disabled={fields.some((f) => !(values[f.name] ?? '').trim())}>
          Save webhook secret
        </Button>
      </div>
    </form>
  );
}
