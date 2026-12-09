import { useRef } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import type { QueryKey } from '@tanstack/react-query';
import { createIdempotencyKey } from '../api/client';
import { describeError, isApiError } from '../api/errors';
import { useToast } from '../components/Toasts';

/**
 * Holds one Idempotency-Key per user action and input. The key is reused while the user retries the
 * same action with the same input (e.g. after a network error or 409 in-progress), also after trying
 * another input in between, and dropped once the action succeeds or is refused. A changed body needs
 * its own key (422 idempotency_key_reused).
 */
export class ActionKey {
  private readonly keys = new Map<string, string>();

  constructor(private readonly gen: () => string = createIdempotencyKey) {}

  for(input: unknown): string {
    const fp = stableStringify(input);
    const key = this.keys.get(fp) ?? this.gen();
    this.keys.set(fp, key);
    return key;
  }

  /** Call after a definitive result so the next action gets a fresh key. */
  complete(input: unknown): void {
    this.keys.delete(stableStringify(input));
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

/** No answer, or none yet: the request may have been carried out. */
export function isUnclear(e: unknown): boolean {
  return !isApiError(e) || e.status === 0 || e.status >= 500 || e.code === 'idempotency_request_in_progress';
}

/** Errors after which retrying with the same key is meaningful. The server replays any other 409. */
function keepsKey(e: unknown): boolean {
  return isUnclear(e) || (isApiError(e) && (e.status === 429 || e.isReauthRequired));
}

export interface ApiMutationOptions<TVars, TResult> {
  /** Performs the request; receives the idempotency key for this action. */
  fn: (vars: TVars, idempotencyKey: string) => Promise<TResult>;
  /** Query keys to invalidate on success, and when an error means that the page is or may be out of date. */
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
      keyRef.current.complete(v);
      if (opts.invalidate) await Promise.all(opts.invalidate.map((queryKey) => qc.invalidateQueries({ queryKey })));
      if (opts.successMessage) {
        toast.success(typeof opts.successMessage === 'function' ? opts.successMessage(r, v) : opts.successMessage);
      }
      opts.onSuccess?.(r, v);
    },
    onError: (e, v) => {
      if (!keepsKey(e)) keyRef.current.complete(v);
      if (isUnclear(e) || (isApiError(e) && e.status === 409)) opts.invalidate?.forEach((queryKey) => void qc.invalidateQueries({ queryKey }));
      if (opts.silentError) return;
      toast.error(describeError(e), isApiError(e) && e.requestId ? `Request ID: ${e.requestId}` : undefined);
    },
  });
}
