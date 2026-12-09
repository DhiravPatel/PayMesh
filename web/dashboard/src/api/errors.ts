import type { ApiErrorBody, MfaMethod, ProviderErrorInfo, WebAuthnRequestOptionsJSON } from './types';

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

  /** 403 password_change_required / mfa_enrollment_required: the session must pass a gate first. */
  get isSessionGate(): boolean {
    return this.status === 403 && (this.code === 'password_change_required' || this.code === 'mfa_enrollment_required');
  }
}

/** What a 401 mfa_required asks for: the account's methods and, for security keys, a single-use challenge. */
export interface MfaChallenge {
  methods: MfaMethod[];
  webauthn: WebAuthnRequestOptionsJSON | null;
}

/**
 * Reads error.details of a 401 mfa_required (mfa_methods, webauthn). Returns null for any other
 * error. A server that sends no details is treated as authenticator-app only (the API before
 * security keys and recovery codes).
 */
export function mfaChallengeOf(e: unknown): MfaChallenge | null {
  if (!isApiError(e) || e.code !== 'mfa_required') return null;
  const d = e.details ?? {};
  const raw = Array.isArray(d.mfa_methods) ? d.mfa_methods.filter((m): m is string => typeof m === 'string') : [];
  const w = d.webauthn;
  const webauthn =
    w && typeof w === 'object' && typeof (w as { challenge?: unknown }).challenge === 'string' ? (w as WebAuthnRequestOptionsJSON) : null;
  return { methods: raw.length ? raw : ['totp'], webauthn };
}

export function isApiError(e: unknown): e is ApiError {
  return e instanceof ApiError;
}

/** Human readable one-liner used by toasts and inline error states. */
export function describeError(e: unknown): string {
  if (isApiError(e)) {
    if (e.isReauthRequired) return 'Re-authentication is required for this action. The action was not performed.';
    const parts = [e.message];
    if (e.param) parts.push(`(field: ${e.param})`);
    return parts.join(' ');
  }
  if (e instanceof Error) return e.message;
  return 'Something went wrong.';
}
