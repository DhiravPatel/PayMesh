import { tenant as tenantApi } from '../../api/endpoints';
import { Button } from '../../components/Button';
import { Section } from '../../components/Misc';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';

/** Account setting settings.subscription_self_cancel (on unless switched off). */
export function SelfCancelSetting() {
  const q = useTenant();
  const canEdit = useCan('users:manage');
  const save = useApiMutation({
    fn: (on: boolean, key) => tenantApi.update({ settings: { subscription_self_cancel: on } }, key),
    invalidate: [['tenant']],
    successMessage: (_r, on) => (on ? 'Customers can cancel their subscriptions.' : 'Customers can no longer cancel on their page.'),
  });
  if (!q.data) return null; // the account settings form above shows loading and errors
  const on = q.data.settings?.subscription_self_cancel !== false;
  return (
    <Section title="Customers cancelling subscriptions" id="self-cancel">
      <p>{on ? 'Customers can cancel on the page of their subscription.' : 'Customers see their payments, but have to ask you to cancel.'}</p>
      {canEdit && (
        <Button loading={save.isPending} onClick={() => save.mutate(!on)}>
          {on ? 'Do not allow cancelling' : 'Allow cancelling'}
        </Button>
      )}
    </Section>
  );
}
