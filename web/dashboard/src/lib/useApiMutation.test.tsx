import type { ReactNode } from 'react';
import { describe, expect, it, vi } from 'vitest';
import { act, renderHook } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { ApiError } from '../api/errors';
import { ToastProvider } from '../components/Toasts';
import { ActionKey, stableStringify, useApiMutation } from './useApiMutation';

describe('ActionKey', () => {
  it('reuses the key for the same input and rotates on new input or completion', () => {
    let n = 0;
    const k = new ActionKey(() => `key-${++n}`);
    expect(k.for({ amount: 100, reason: 'duplicate' })).toBe('key-1');
    // Same action retried (key order irrelevant) → same key.
    expect(k.for({ reason: 'duplicate', amount: 100 })).toBe('key-1');
    // Input changed → new key (a different body under the old key would be rejected).
    expect(k.for({ amount: 200, reason: 'duplicate' })).toBe('key-2');
    // Back to the first input, whose result is still unknown → its key, not a second refund.
    expect(k.for({ amount: 100, reason: 'duplicate' })).toBe('key-1');
    k.complete({ amount: 200, reason: 'duplicate' });
    expect(k.for({ amount: 200, reason: 'duplicate' })).toBe('key-3');
  });

  it('stableStringify sorts keys recursively', () => {
    expect(stableStringify({ b: 1, a: { d: [1, { z: 1, y: 2 }], c: null } })).toBe('{"a":{"c":null,"d":[1,{"y":2,"z":1}]},"b":1}');
  });
});

function wrapper({ children }: { children: ReactNode }) {
  const qc = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  return (
    <QueryClientProvider client={qc}>
      <ToastProvider>{children}</ToastProvider>
    </QueryClientProvider>
  );
}

describe('useApiMutation idempotency', () => {
  it('reuses the Idempotency-Key when the same action is retried after a retryable failure', async () => {
    const keys: string[] = [];
    const fn = vi
      .fn<(v: { amount: number }, key: string) => Promise<string>>()
      .mockImplementationOnce(async (_v, key) => {
        keys.push(key);
        throw new ApiError(0, { code: 'network_error', message: 'offline' });
      })
      .mockImplementationOnce(async (_v, key) => {
        keys.push(key);
        throw new ApiError(409, { code: 'idempotency_request_in_progress', message: 'wait' });
      })
      .mockImplementation(async (_v, key) => {
        keys.push(key);
        return 'ok';
      });

    const { result } = renderHook(() => useApiMutation({ fn, silentError: true }), { wrapper });
    await act(async () => {
      await result.current.mutateAsync({ amount: 100 }).catch(() => undefined);
    });
    await act(async () => {
      await result.current.mutateAsync({ amount: 100 }).catch(() => undefined);
    });
    await act(async () => {
      await result.current.mutateAsync({ amount: 100 });
    });
    // A new action after success gets a new key.
    await act(async () => {
      await result.current.mutateAsync({ amount: 100 });
    });

    expect(keys).toHaveLength(4);
    expect(keys[0]).toBe(keys[1]);
    expect(keys[1]).toBe(keys[2]);
    expect(keys[3]).not.toBe(keys[2]);
  });

  it.each([
    [400, 'amount_invalid'],
    [409, 'connection_disabled'], // stored by the server: the old key would replay it
  ])('rotates the key after a definitive error (%i)', async (status, code) => {
    const keys: string[] = [];
    const fn = vi
      .fn<(v: number, key: string) => Promise<void>>()
      .mockImplementationOnce(async (_v, key) => {
        keys.push(key);
        throw new ApiError(status, { code, message: 'bad' });
      })
      .mockImplementation(async (_v, key) => {
        keys.push(key);
      });
    const { result } = renderHook(() => useApiMutation({ fn, silentError: true }), { wrapper });
    await act(async () => {
      await result.current.mutateAsync(1).catch(() => undefined);
    });
    await act(async () => {
      await result.current.mutateAsync(1);
    });
    expect(keys[0]).not.toBe(keys[1]);
  });
});
