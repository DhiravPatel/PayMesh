import type {
  WebAuthnAssertionJSON,
  WebAuthnCreationOptionsJSON,
  WebAuthnCredentialDescriptorJSON,
  WebAuthnRegistrationJSON,
  WebAuthnRequestOptionsJSON,
} from '../api/types';

/**
 * Security keys and passkeys (WebAuthn Level 3) for the dashboard.
 *
 * The server speaks the JSON forms of the WebAuthn dictionaries (every binary value base64url
 * without padding). This module turns them into the ArrayBuffer forms navigator.credentials
 * needs and serialises the browser's answer back. Browsers with
 * PublicKeyCredential.parseCreationOptionsFromJSON / parseRequestOptionsFromJSON / toJSON() do the
 * conversion themselves; older ones use the manual fallback below. The answer always carries only
 * the fields the API accepts (its JSON decoding rejects unknown fields), so the extras some
 * browsers add to toJSON() (publicKey, publicKeyAlgorithm, authenticatorData of a registration)
 * are left out.
 */

// ---------------------------------------------------------------------------
// base64url (RFC 4648 §5)
// ---------------------------------------------------------------------------

function toBytes(data: ArrayBuffer | ArrayBufferView): Uint8Array {
  return ArrayBuffer.isView(data) ? new Uint8Array(data.buffer, data.byteOffset, data.byteLength) : new Uint8Array(data);
}

/** base64url without padding. */
export function base64urlEncode(data: ArrayBuffer | ArrayBufferView): string {
  const bytes = toBytes(data);
  let bin = '';
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]!);
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

/** Decodes base64url or standard base64, with or without padding. Throws on other input. */
export function base64urlDecode(text: string): ArrayBuffer {
  const s = text.trim().replace(/-/g, '+').replace(/_/g, '/').replace(/=+$/, '');
  if (!/^[A-Za-z0-9+/]*$/.test(s) || s.length % 4 === 1) throw new TypeError('invalid base64url value');
  const bin = atob(s + '='.repeat((4 - (s.length % 4)) % 4));
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out.buffer;
}

// ---------------------------------------------------------------------------
// Feature detection and errors
// ---------------------------------------------------------------------------

/** The browser has the WebAuthn API (a secure context: https, or http://localhost). */
export function webauthnSupported(): boolean {
  return (
    typeof window !== 'undefined' &&
    typeof window.PublicKeyCredential === 'function' &&
    typeof navigator !== 'undefined' &&
    !!navigator.credentials &&
    typeof navigator.credentials.get === 'function'
  );
}

export type WebAuthnFailure = 'unsupported' | 'cancelled' | 'already_registered' | 'not_allowed_here' | 'not_supported' | 'failed';

/** A failed or cancelled navigator.credentials call, with a message fit for the page. */
export class WebAuthnError extends Error {
  readonly kind: WebAuthnFailure;
  constructor(kind: WebAuthnFailure, message: string) {
    super(message);
    this.name = 'WebAuthnError';
    this.kind = kind;
  }
}

export const WEBAUTHN_MESSAGES: Record<WebAuthnFailure, string> = {
  unsupported: 'This browser cannot use security keys. Choose another way, or use a current version of Chrome, Edge, Firefox or Safari.',
  cancelled: 'The security key request was cancelled or timed out. Try again when your key is ready.',
  already_registered: 'This security key is already registered to your account.',
  not_allowed_here: 'Security keys cannot be used at this address. Open the dashboard at its usual address (a domain name, not an IP address).',
  not_supported: 'This security key or browser does not support what PayMesh asks for. Try another key.',
  failed: 'The security key did not respond. Try again, or choose another way.',
};

function toWebAuthnError(e: unknown, creating: boolean): WebAuthnError {
  if (e instanceof WebAuthnError) return e;
  const name = e instanceof Error || (typeof DOMException !== 'undefined' && e instanceof DOMException) ? (e as Error).name : '';
  switch (name) {
    // NotAllowedError covers a cancelled prompt, a timeout and "no matching key" (on purpose: the
    // browser does not tell the page which).
    case 'NotAllowedError':
    case 'AbortError':
      return new WebAuthnError('cancelled', WEBAUTHN_MESSAGES.cancelled);
    case 'InvalidStateError':
      return creating
        ? new WebAuthnError('already_registered', WEBAUTHN_MESSAGES.already_registered)
        : new WebAuthnError('failed', WEBAUTHN_MESSAGES.failed);
    case 'SecurityError':
      return new WebAuthnError('not_allowed_here', WEBAUTHN_MESSAGES.not_allowed_here);
    case 'NotSupportedError':
    case 'ConstraintError':
      return new WebAuthnError('not_supported', WEBAUTHN_MESSAGES.not_supported);
    default:
      return new WebAuthnError('failed', WEBAUTHN_MESSAGES.failed);
  }
}

// ---------------------------------------------------------------------------
// Options: JSON → browser form
// ---------------------------------------------------------------------------

function descriptors(list?: WebAuthnCredentialDescriptorJSON[]): PublicKeyCredentialDescriptor[] | undefined {
  return list?.map((d) => ({
    type: d.type as PublicKeyCredentialType,
    id: base64urlDecode(d.id),
    ...(d.transports ? { transports: d.transports as AuthenticatorTransport[] } : {}),
  }));
}

/** Manual equivalent of PublicKeyCredential.parseCreationOptionsFromJSON. */
export function creationOptionsFromJSON(o: WebAuthnCreationOptionsJSON): PublicKeyCredentialCreationOptions {
  const out: PublicKeyCredentialCreationOptions = {
    challenge: base64urlDecode(o.challenge),
    rp: { ...o.rp },
    user: { id: base64urlDecode(o.user.id), name: o.user.name, displayName: o.user.displayName },
    pubKeyCredParams: o.pubKeyCredParams.map((p) => ({ type: p.type as PublicKeyCredentialType, alg: p.alg })),
  };
  if (o.timeout !== undefined) out.timeout = o.timeout;
  const exclude = descriptors(o.excludeCredentials);
  if (exclude) out.excludeCredentials = exclude;
  if (o.authenticatorSelection) out.authenticatorSelection = o.authenticatorSelection as AuthenticatorSelectionCriteria;
  if (o.attestation) out.attestation = o.attestation as AttestationConveyancePreference;
  // Only JSON-valued inputs are used (credProps: true), so they pass through unchanged.
  if (o.extensions) out.extensions = o.extensions as AuthenticationExtensionsClientInputs;
  return out;
}

/** Manual equivalent of PublicKeyCredential.parseRequestOptionsFromJSON. */
export function requestOptionsFromJSON(o: WebAuthnRequestOptionsJSON): PublicKeyCredentialRequestOptions {
  const out: PublicKeyCredentialRequestOptions = { challenge: base64urlDecode(o.challenge) };
  if (o.rpId) out.rpId = o.rpId;
  if (o.timeout !== undefined) out.timeout = o.timeout;
  if (o.userVerification) out.userVerification = o.userVerification as UserVerificationRequirement;
  const allow = descriptors(o.allowCredentials);
  if (allow) out.allowCredentials = allow;
  return out;
}

type PKCStatic = {
  parseCreationOptionsFromJSON?: (o: unknown) => PublicKeyCredentialCreationOptions;
  parseRequestOptionsFromJSON?: (o: unknown) => PublicKeyCredentialRequestOptions;
};

function pkcStatic(): PKCStatic | null {
  return typeof window !== 'undefined' && typeof window.PublicKeyCredential === 'function'
    ? (window.PublicKeyCredential as unknown as PKCStatic)
    : null;
}

function parseCreation(o: WebAuthnCreationOptionsJSON): PublicKeyCredentialCreationOptions {
  const parse = pkcStatic()?.parseCreationOptionsFromJSON;
  if (typeof parse === 'function') {
    try {
      return parse.call(window.PublicKeyCredential, o);
    } catch {
      // fall through to the manual conversion
    }
  }
  return creationOptionsFromJSON(o);
}

function parseRequest(o: WebAuthnRequestOptionsJSON): PublicKeyCredentialRequestOptions {
  const parse = pkcStatic()?.parseRequestOptionsFromJSON;
  if (typeof parse === 'function') {
    try {
      return parse.call(window.PublicKeyCredential, o);
    } catch {
      // fall through to the manual conversion
    }
  }
  return requestOptionsFromJSON(o);
}

// ---------------------------------------------------------------------------
// Results: browser form → JSON
// ---------------------------------------------------------------------------

type CredentialLike = {
  id: string;
  rawId: ArrayBuffer;
  type: string;
  authenticatorAttachment?: string | null;
  response: AuthenticatorResponse;
  getClientExtensionResults?: () => AuthenticationExtensionsClientOutputs;
  toJSON?: () => unknown;
};

type JSONResponse = Record<string, unknown> & { response?: Record<string, unknown> };

function nativeJSON(cred: CredentialLike): JSONResponse | null {
  if (typeof cred.toJSON !== 'function') return null;
  try {
    const j = cred.toJSON();
    return j && typeof j === 'object' ? (j as JSONResponse) : null;
  } catch {
    return null;
  }
}

function str(v: unknown): string | undefined {
  return typeof v === 'string' ? v : undefined;
}

function extensionResults(cred: CredentialLike, native: JSONResponse | null): Record<string, unknown> {
  const fromNative = native?.clientExtensionResults;
  if (fromNative && typeof fromNative === 'object') return fromNative as Record<string, unknown>;
  try {
    const r = cred.getClientExtensionResults?.();
    // Only plain JSON values: binary extension outputs are not used by PayMesh.
    return r ? (JSON.parse(JSON.stringify(r)) as Record<string, unknown>) : {};
  } catch {
    return {};
  }
}

function attachment(cred: CredentialLike, native: JSONResponse | null): string | undefined {
  return str(native?.authenticatorAttachment) ?? (cred.authenticatorAttachment || undefined);
}

/** Serialises a new credential with exactly the fields of the API's RegistrationResponse. */
export function registrationToJSON(cred: CredentialLike): WebAuthnRegistrationJSON {
  const native = nativeJSON(cred);
  const r = cred.response as AuthenticatorAttestationResponse;
  const nr = native?.response;
  let transports: string[] | undefined;
  if (Array.isArray(nr?.transports)) transports = (nr.transports as unknown[]).filter((t): t is string => typeof t === 'string');
  else if (typeof r.getTransports === 'function') {
    try {
      transports = r.getTransports();
    } catch {
      transports = undefined;
    }
  }
  const out: WebAuthnRegistrationJSON = {
    id: str(native?.id) ?? cred.id,
    rawId: str(native?.rawId) ?? base64urlEncode(cred.rawId),
    type: str(native?.type) ?? cred.type,
    response: {
      clientDataJSON: str(nr?.clientDataJSON) ?? base64urlEncode(r.clientDataJSON),
      attestationObject: str(nr?.attestationObject) ?? base64urlEncode(r.attestationObject),
      ...(transports ? { transports } : {}),
    },
    clientExtensionResults: extensionResults(cred, native),
  };
  const att = attachment(cred, native);
  if (att) out.authenticatorAttachment = att;
  return out;
}

/** Serialises an assertion with exactly the fields of the API's AssertionResponse. */
export function assertionToJSON(cred: CredentialLike): WebAuthnAssertionJSON {
  const native = nativeJSON(cred);
  const r = cred.response as AuthenticatorAssertionResponse;
  const nr = native?.response;
  const userHandle = str(nr?.userHandle) ?? (r.userHandle && r.userHandle.byteLength > 0 ? base64urlEncode(r.userHandle) : undefined);
  const out: WebAuthnAssertionJSON = {
    id: str(native?.id) ?? cred.id,
    rawId: str(native?.rawId) ?? base64urlEncode(cred.rawId),
    type: str(native?.type) ?? cred.type,
    response: {
      clientDataJSON: str(nr?.clientDataJSON) ?? base64urlEncode(r.clientDataJSON),
      authenticatorData: str(nr?.authenticatorData) ?? base64urlEncode(r.authenticatorData),
      signature: str(nr?.signature) ?? base64urlEncode(r.signature),
      ...(userHandle ? { userHandle } : {}),
    },
    clientExtensionResults: extensionResults(cred, native),
  };
  const att = attachment(cred, native);
  if (att) out.authenticatorAttachment = att;
  return out;
}

// ---------------------------------------------------------------------------
// Ceremonies
// ---------------------------------------------------------------------------

/** Registers a new security key or passkey (navigator.credentials.create). Throws WebAuthnError. */
export async function createCredential(options: WebAuthnCreationOptionsJSON, signal?: AbortSignal): Promise<WebAuthnRegistrationJSON> {
  if (!webauthnSupported()) throw new WebAuthnError('unsupported', WEBAUTHN_MESSAGES.unsupported);
  let cred: Credential | null;
  try {
    cred = await navigator.credentials.create({ publicKey: parseCreation(options), signal });
  } catch (e) {
    throw toWebAuthnError(e, true);
  }
  if (!cred) throw new WebAuthnError('cancelled', WEBAUTHN_MESSAGES.cancelled);
  return registrationToJSON(cred as unknown as CredentialLike);
}

/**
 * Signs the server's challenge with a registered key (navigator.credentials.get). Throws
 * WebAuthnError. `signal` ends a pending prompt, which would otherwise block the next one.
 */
export async function getAssertion(options: WebAuthnRequestOptionsJSON, signal?: AbortSignal): Promise<WebAuthnAssertionJSON> {
  if (!webauthnSupported()) throw new WebAuthnError('unsupported', WEBAUTHN_MESSAGES.unsupported);
  let cred: Credential | null;
  try {
    cred = await navigator.credentials.get({ publicKey: parseRequest(options), signal });
  } catch (e) {
    throw toWebAuthnError(e, false);
  }
  if (!cred) throw new WebAuthnError('cancelled', WEBAUTHN_MESSAGES.cancelled);
  return assertionToJSON(cred as unknown as CredentialLike);
}
