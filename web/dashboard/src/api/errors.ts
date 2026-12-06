import type { ApiErrorBody, ProviderErrorInfo } from './types';

/**
 * Error raised for every non-2xx response (and for network failures, with
 * code `network_error`). Carries the fields of the 04 §4.2 error envelope.
 */
export class ApiError extends Error {
  readonly status: number;
  readonly type: string;
  readonly code: string;
  readonly param: string | null;
  readonly requestId: string | null;
  readonly retryable: boolean;
  readonly provider: ProviderErrorInfo | null;
  readonly details: Record<string, unknown> | null;

  constructor(status: number, body: Partial<ApiErrorBody>, requestIdHeader?: string | null) {
    super(body.message || `Request failed with status ${status}`);
    this.name = 'ApiError';
    this.status = status;
    this.type = body.type ?? 'api_error';
    this.code = body.code ?? (status === 0 ? 'network_error' : 'unknown_error');
    this.param = body.param ?? null;
    this.requestId = body.request_id ?? requestIdHeader ?? null;
    this.retryable = body.retryable ?? (status === 0 || status === 429 || status >= 500);
    this.provider = body.provider ?? null;
    this.details = body.details ?? null;
  }

  /** snake_case accessor mirroring the wire format. */
  get request_id(): string | null {
    return this.requestId;
  }

  get isReauthRequired(): boolean {
    return this.status === 403 && this.code === 'reauthentication_required';
  }

  get isUnauthenticated(): boolean {
    return this.status === 401;
  }
}

export function isApiError(e: unknown): e is ApiError {
  return e instanceof ApiError;
}

/** Human readable one-liner used by toasts and inline error states. */
export function describeError(e: unknown): string {
  if (isApiError(e)) {
    const parts = [e.message];
    if (e.param) parts.push(`(field: ${e.param})`);
    return parts.join(' ');
  }
  if (e instanceof Error) return e.message;
  return 'Something went wrong.';
}
