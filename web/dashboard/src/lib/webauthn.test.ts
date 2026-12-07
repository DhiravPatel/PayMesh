import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  WEBAUTHN_MESSAGES,
  WebAuthnError,
  assertionToJSON,
  base64urlDecode,
  base64urlEncode,
  createCredential,
  creationOptionsFromJSON,
  getAssertion,
  registrationToJSON,
  requestOptionsFromJSON,
  webauthnSupported,
} from './webauthn';
import { ASSERTION_CREDENTIAL, ASSERTION_JSON, REGISTRATION_CREDENTIAL, REGISTRATION_JSON, b64u, buf, mockWebAuthn, requestOptions, unmockWebAuthn } from '../test/utils';

const bytes = (b: BufferSource) => Array.from(ArrayBuffer.isView(b) ? new Uint8Array(b.buffer, b.byteOffset, b.byteLength) : new Uint8Array(b));

const CREATION = {
  challenge: b64u('create-challenge'),
  rp: { id: 'pay.example.com', name: 'PayMesh' },
  user: { id: b64u('user-handle'), name: 'ops@merchant.example', displayName: 'Ops' },
  pubKeyCredParams: [{ type: 'public-key', alg: -7 }, { type: 'public-key', alg: -8 }, { type: 'public-key', alg: -257 }],
  timeout: 300000,
  excludeCredentials: [{ type: 'public-key', id: b64u('cred-1'), transports: ['usb'] }],
  authenticatorSelection: { residentKey: 'discouraged', userVerification: 'preferred' },
  attestation: 'none',
};

describe('base64url', () => {
  it('encodes without padding and with the URL alphabet', () => {
    expect(base64urlEncode(new Uint8Array([0xfb, 0xff, 0xfe]))).toBe('-__-');
    expect(base64urlEncode(buf('a'))).toBe('YQ');
    expect(base64urlEncode(new Uint8Array(0))).toBe('');
    // A view into a larger buffer encodes only its own bytes.
    expect(base64urlEncode(new Uint8Array([9, 1, 2, 9]).subarray(1, 3))).toBe('AQI');
  });

  it('decodes base64url and standard base64, with or without padding', () => {
    for (const s of ['-__-', '+//+']) expect(bytes(base64urlDecode(s))).toEqual([0xfb, 0xff, 0xfe]);
    for (const s of ['YQ', 'YQ==', ' YQ ']) expect(bytes(base64urlDecode(s))).toEqual([97]);
    for (const s of ['Y', 'Y*==', 'ab$c']) expect(() => base64urlDecode(s)).toThrow(TypeError);
  });

  it('round-trips every byte value', () => {
    const all = Uint8Array.from({ length: 256 }, (_, i) => i);
    expect(bytes(base64urlDecode(base64urlEncode(all)))).toEqual(Array.from(all));
  });
});

describe('option conversion', () => {
  it('turns the binary members of the creation options into buffers', () => {
    const o = creationOptionsFromJSON(CREATION);
    expect(bytes(o.challenge)).toEqual(bytes(buf('create-challenge')));
    expect(bytes(o.user.id)).toEqual(bytes(buf('user-handle')));
    expect(o.user.name).toBe('ops@merchant.example');
    expect(bytes(o.excludeCredentials![0]!.id)).toEqual(bytes(buf('cred-1')));
    expect(o.excludeCredentials![0]!.transports).toEqual(['usb']);
    expect(o.pubKeyCredParams.map((p) => p.alg)).toEqual([-7, -8, -257]);
    expect(o.attestation).toBe('none');
    expect(o.authenticatorSelection).toEqual({ residentKey: 'discouraged', userVerification: 'preferred' });
  });

  it('turns the binary members of the request options into buffers', () => {
    const o = requestOptionsFromJSON(requestOptions('get-challenge'));
    expect(bytes(o.challenge)).toEqual(bytes(buf('get-challenge')));
    expect(bytes(o.allowCredentials![0]!.id)).toEqual(bytes(buf('cred-1')));
    expect(o.rpId).toBe('localhost');
    expect(o.userVerification).toBe('preferred');
  });
});

describe('result serialisation', () => {
  it('serialises results of browsers without toJSON', () => {
    expect(assertionToJSON(ASSERTION_CREDENTIAL as never)).toEqual(ASSERTION_JSON);
    expect(registrationToJSON(REGISTRATION_CREDENTIAL as never)).toEqual(REGISTRATION_JSON);
  });

  it('keeps only the fields the API accepts from toJSON()', () => {
    const withExtras = {
      ...REGISTRATION_CREDENTIAL,
      toJSON: () => ({
        ...REGISTRATION_JSON,
        response: { ...REGISTRATION_JSON.response, publicKey: 'x', publicKeyAlgorithm: -7, authenticatorData: 'y' },
        extra: true,
      }),
    };
    expect(registrationToJSON(withExtras as never)).toEqual(REGISTRATION_JSON);
    const assertion = {
      ...ASSERTION_CREDENTIAL,
      toJSON: () => ({ ...ASSERTION_JSON, authenticatorAttachment: null, response: { ...ASSERTION_JSON.response, userHandle: b64u('handle') } }),
    };
    expect(assertionToJSON(assertion as never)).toEqual({
      ...ASSERTION_JSON,
      authenticatorAttachment: 'cross-platform',
      response: { ...ASSERTION_JSON.response, userHandle: b64u('handle') },
    });
  });
});

describe('ceremonies', () => {
  afterEach(() => unmockWebAuthn());

  it('detects support', () => {
    expect(webauthnSupported()).toBe(false);
    mockWebAuthn();
    expect(webauthnSupported()).toBe(true);
  });

  it('passes converted options to the browser and returns the JSON result', async () => {
    const { get, create } = mockWebAuthn();
    await expect(getAssertion(requestOptions('c1'))).resolves.toEqual(ASSERTION_JSON);
    expect(bytes((get.mock.calls[0] as unknown as [{ publicKey: PublicKeyCredentialRequestOptions }])[0].publicKey.challenge)).toEqual(bytes(buf('c1')));
    await expect(createCredential(CREATION)).resolves.toEqual(REGISTRATION_JSON);
    expect((create.mock.calls[0] as unknown as [{ publicKey: PublicKeyCredentialCreationOptions }])[0].publicKey.rp.name).toBe('PayMesh');
  });

  it('uses the browser parser when there is one, and the manual one when it throws', async () => {
    const { get } = mockWebAuthn();
    const parsed = { challenge: buf('native') };
    const parse = vi.fn(() => parsed);
    vi.stubGlobal('PublicKeyCredential', Object.assign(class {}, { parseRequestOptionsFromJSON: parse }));
    const o = requestOptions('c1');
    await getAssertion(o);
    expect(parse).toHaveBeenCalledWith(o);
    expect((get.mock.calls[0] as unknown as [{ publicKey: unknown }])[0].publicKey).toBe(parsed);

    parse.mockImplementation(() => {
      throw new TypeError('not implemented');
    });
    await getAssertion(o);
    expect(bytes((get.mock.calls[1] as unknown as [{ publicKey: PublicKeyCredentialRequestOptions }])[0].publicKey.challenge)).toEqual(bytes(buf('c1')));
  });

  it('explains cancelled, repeated, unsupported and refused requests', async () => {
    const fail = (name: string) => async () => {
      throw new DOMException('x', name);
    };
    mockWebAuthn({ get: fail('NotAllowedError'), create: fail('InvalidStateError') });
    await expect(getAssertion(requestOptions('c'))).rejects.toMatchObject({ kind: 'cancelled', message: WEBAUTHN_MESSAGES.cancelled });
    await expect(createCredential(CREATION)).rejects.toMatchObject({ kind: 'already_registered' });
    mockWebAuthn({ get: fail('SecurityError'), create: async () => null });
    await expect(getAssertion(requestOptions('c'))).rejects.toMatchObject({ kind: 'not_allowed_here' });
    await expect(createCredential(CREATION)).rejects.toMatchObject({ kind: 'cancelled' });
    unmockWebAuthn();
    await expect(getAssertion(requestOptions('c'))).rejects.toBeInstanceOf(WebAuthnError);
    await expect(getAssertion(requestOptions('c'))).rejects.toMatchObject({ kind: 'unsupported' });
  });
});
