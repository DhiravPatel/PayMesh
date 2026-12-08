import { Link } from 'react-router-dom';
import { useSession } from '../lib/session';
import { CopyButton } from './Misc';

/** The quickstart's payment against this server. The order ID comes from the clock, so it can be run again. */
export function firstPaymentCommand(origin: string): string {
  return `curl -X POST ${origin}/v1/payments \\
  -H "Authorization: Bearer $PAYMESH_SECRET_KEY" \\
  -H "Idempotency-Key: $(uuidgen)" -H "Content-Type: application/json" \\
  -d '{"amount":250003,"currency":"INR","order_id":"order_'$(date +%s)'","payment_method":{"type":"upi","upi":{"flow":"intent"}},"return_url":"https://merchant.example/payment-result"}'`;
}

/** What to do in an account without payments. */
export function FirstPayment() {
  const { environment } = useSession();
  if (environment !== 'test') return <p>Payments you create with a live secret key appear here.</p>;
  const command = firstPaymentCommand(window.location.origin);
  return (
    <div className="first-payment">
      <p>
        Run this in a terminal, with your test secret key in <code className="mono">PAYMESH_SECRET_KEY</code>. With the sandbox
        connection, the payment succeeds by itself after 30 seconds. No key at hand? Create one in{' '}
        <Link to="/developers/api-keys">Developers</Link>.
      </p>
      <pre className="first-payment__code">
        {command}
      </pre>
      <CopyButton value={command} label="Copy command" />
    </div>
  );
}
