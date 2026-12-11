import { useState } from 'react';
import { Link } from 'react-router-dom';
import { customers } from '../../api/endpoints';
import type { DataExport } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { Callout, Mono } from '../../components/Misc';
import { useApiMutation } from '../../lib/useApiMutation';

/** Where exports are listed and downloaded. */
export const EXPORTS_PAGE = '/settings/exports';

/**
 * Exports everything PayMesh holds about one customer, for a data subject's access request. The
 * export is built in the background; it is downloaded from the Data export page once completed.
 */
export function CustomerDataExportDialog({ open, onClose, customerId }: { open: boolean; onClose: () => void; customerId: string }) {
  const [created, setCreated] = useState<DataExport | null>(null);
  const create = useApiMutation({
    fn: (_: void, key) => customers.exportData(customerId, key),
    silentError: true,
    invalidate: [['exports']],
    onSuccess: (e) => setCreated(e),
  });

  return (
    <Dialog open={open} onClose={onClose} title="Export customer data" busy={create.isPending} error={create.error}>
      {!created ? (
        <div className="form">
          <p>The file holds all of this customer’s personal data, in clear, for an access request.</p>
          <p className="muted small">
            It is one JSON document: the customer, their payments, refunds, subscriptions, invoices, mandates and saved methods. Payment providers
            keep their own records, which are not included. Exports are audited.
          </p>
          <div className="form-actions">
            <Button onClick={onClose} disabled={create.isPending}>
              Cancel
            </Button>
            <Button variant="primary" onClick={() => create.mutate()} loading={create.isPending}>
              Create export
            </Button>
          </div>
        </div>
      ) : (
        <div className="form">
          <Callout>
            Export <Mono>{created.id}</Mono> is being prepared. Download it from <Link to={EXPORTS_PAGE}>Data export</Link> once it is completed.
          </Callout>
          <div className="form-actions">
            <Button variant="primary" onClick={onClose}>
              Done
            </Button>
          </div>
        </div>
      )}
    </Dialog>
  );
}
