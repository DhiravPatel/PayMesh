import { useEffect, useRef, useState } from 'react';
import { payments } from '../../api/endpoints';
import { isApiError } from '../../api/errors';
import type { PaymentLookup } from './rows';

const AT_ONCE = 4;

async function lookUp(key: string): Promise<PaymentLookup> {
  if (key.startsWith('id:')) {
    try {
      return { currency: (await payments.get(key.slice(3))).currency };
    } catch (e) {
      if (isApiError(e) && (e.status === 404 || e.status === 400)) return { problem: 'No payment has this ID.' };
      throw e;
    }
  }
  const { data } = await payments.list({ order_id: key.slice(6), status: 'succeeded', limit: 2 });
  if (data.length === 1) return { currency: data[0]!.currency };
  return { problem: data.length === 0 ? 'No paid payment has this order_id.' : 'Several paid payments have this order_id. Name the one to refund with payment_id.' };
}

/** Reads the payments that refunds name (rows.ts lookupKey), a few at a time. */
export function usePaymentLookups(keys: string[]) {
  const found = useRef(new Map<string, PaymentLookup>());
  const [version, setVersion] = useState(0);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const wanted = JSON.stringify([...new Set(keys)]);
  const missing = new Set(keys.filter((k) => !found.current.has(k))).size;

  useEffect(() => {
    const todo = (JSON.parse(wanted) as string[]).filter((k) => !found.current.has(k));
    if (todo.length === 0) return;
    let stopped = false;
    setError(null);
    const worker = async () => {
      for (let key = todo.shift(); key !== undefined && !stopped; key = todo.shift()) {
        try {
          found.current.set(key, await lookUp(key));
        } catch (e) {
          if (!stopped) setError(e);
          stopped = true;
          return;
        }
        // Not for each one: every change reads the rows again.
        if (!stopped && todo.length % 25 === 0) setVersion((v) => v + 1);
      }
    };
    // While somebody types, wait for them to finish.
    const t = window.setTimeout(() => {
      void Promise.all(Array.from({ length: AT_ONCE }, worker)).then(() => setVersion((v) => v + 1));
    }, 300);
    return () => {
      stopped = true;
      window.clearTimeout(t);
    };
  }, [wanted, attempt]);

  return { get: (key: string) => found.current.get(key), version, missing, error, retry: () => setAttempt((a) => a + 1) };
}
