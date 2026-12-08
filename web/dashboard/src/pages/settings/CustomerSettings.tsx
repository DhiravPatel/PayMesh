import { tenant as tenantApi } from '../../api/endpoints';
import { Button } from '../../components/Button';
import { Section } from '../../components/Misc';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';

type Switch = { key: string; title: string; byDefault: boolean; on: string; off: string };

const SWITCHES: Switch[] = [
  {
    key: 'subscription_self_cancel',
    title: 'Customers cancelling subscriptions',
    byDefault: true,
    on: 'Customers can cancel on the page of their subscription.',
    off: 'Customers see their payments, but have to ask you to cancel.',
  },
  {
    key: 'email_receipts',
    title: 'Receipts by e-mail',
    byDefault: false,
    on: 'Customers with a known e-mail address get a receipt for every live payment.',
    off: 'PayMesh sends no receipts. Every paid payment has a receipt page you can link to.',
  },
];

/** On/off account settings about customers (tenant.settings). */
export function CustomerSettings() {
  const q = useTenant();
  const canEdit = useCan('users:manage');
  const save = useApiMutation({
    fn: (v: { key: string; on: boolean }, key) => tenantApi.update({ settings: { [v.key]: v.on } }, key),
    invalidate: [['tenant']],
    successMessage: 'Setting saved.',
  });
  if (!q.data) return null; // the account settings form above shows loading and errors
  const settings = q.data.settings;
  return SWITCHES.map((s) => {
    const on = (settings?.[s.key] ?? s.byDefault) === true;
    return (
      <Section key={s.key} title={s.title} id={s.key}>
        <p>{on ? s.on : s.off}</p>
        {canEdit && (
          <Button loading={save.isPending && save.variables?.key === s.key} onClick={() => save.mutate({ key: s.key, on: !on })} aria-label={`${on ? 'Turn off' : 'Turn on'}: ${s.title}`}>
            {on ? 'Turn off' : 'Turn on'}
          </Button>
        )}
      </Section>
    );
  });
}
