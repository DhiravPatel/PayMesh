import { useRef } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import type { QueryKey } from '@tanstack/react-query';
import { createIdempotencyKey } from '../api/client';
import { describeError, isApiError } from '../api/errors';
import { useToast } from '../components/Toasts';

/**
 * Holds one Idempotency-Key per user action. The key is reused while the user retries the same
 * action with the same input (e.g. after a network error or 409 in-progress) and rotated once the
 * action succeeds or its input changes (a changed body under the same key would be rejected with
 * 422 idempotency_key_reused).
 */
export class ActionKey {
  private key: string | null = null;
  private fingerprint: string | null = null;

  constructor(private readonly gen: () => string = createIdempotencyKey) {}

  for(input: unknown): string {
    const fp = stableStringify(input);
    if (this.key === null || fp !== this.fingerprint) {
      this.key = this.gen();
      this.fingerprint = fp;
    }
    return this.key;
  }

  /** Call after a definitive result so the next action gets a fresh key. */
  complete(): void {
    this.key = null;
    this.fingerprint = null;
  }
}

export function stableStringify(v: unknown): string {
  if (v === undefined) return 'undefined';
  if (v === null || typeof v !== 'object') return JSON.stringify(v);
  if (v instanceof File) return `file:${v.name}:${v.size}:${v.lastModified}`;
  if (Array.isArray(v)) return `[${v.map(stableStringify).join(',')}]`;
  const o = v as Record<string, unknown>;
  return `{${Object.keys(o)
    .sort()
    .map((key) => `${JSON.stringify(key)}:${stableStringify(o[key])}`)
    .join(',')}}`;
}

/** Errors after which retrying with the same key is meaningful. */
function keepsKey(e: unknown): boolean {
  if (!isApiError(e)) return true;
  return e.status === 0 || e.status >= 500 || e.status === 409 || e.status === 429 || e.isReauthRequired;
}

export interface ApiMutationOptions<TVars, TResult> {
  /** Performs the request; receives the idempotency key for this action. */
  fn: (vars: TVars, idempotencyKey: string) => Promise<TResult>;
  /** Query keys to invalidate on success. */
  invalidate?: QueryKey[];
  successMessage?: string | ((r: TResult, v: TVars) => string);
  /** Suppress the error toast (the caller renders the error inline). */
  silentError?: boolean;
  onSuccess?: (r: TResult, v: TVars) => void;
}

export function useApiMutation<TVars = void, TResult = unknown>(opts: ApiMutationOptions<TVars, TResult>) {
  const keyRef = useRef(new ActionKey());
  const qc = useQueryClient();
  const toast = useToast();
  return useMutation<TResult, Error, TVars>({
    mutationFn: (vars) => opts.fn(vars, keyRef.current.for(vars)),
    onSuccess: async (r, v) => {
      keyRef.current.complete();
      if (opts.invalidate) await Promise.all(opts.invalidate.map((queryKey) => qc.invalidateQueries({ queryKey })));
      if (opts.successMessage) {
        toast.success(typeof opts.successMessage === 'function' ? opts.successMessage(r, v) : opts.successMessage);
      }
      opts.onSuccess?.(r, v);
    },
    onError: (e) => {
      if (!keepsKey(e)) keyRef.current.complete();
      if (opts.silentError) return;
      if (isApiError(e) && e.isReauthRequired) {
        toast.error('Re-authentication is required for this action. The action was not performed.');
        return;
      }
      toast.error(describeError(e), isApiError(e) && e.requestId ? `Request ID: ${e.requestId}` : undefined);
    },
  });
}
