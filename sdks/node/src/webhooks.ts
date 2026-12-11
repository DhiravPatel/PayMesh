import { Buffer } from "node:buffer";
import { createHmac, timingSafeEqual } from "node:crypto";
import { SignatureVerificationError } from "./errors.js";
import type { CustomerMessagePayload, Event } from "./types.js";

/** Default timestamp tolerance in seconds (07 §7.2.2). */
export const DEFAULT_TOLERANCE = 300;

export const SIGNATURE_HEADER = "PayMesh-Signature";
export const TIMESTAMP_HEADER = "PayMesh-Timestamp";
export const EVENT_ID_HEADER = "PayMesh-Event-Id";

type RawBody = string | Uint8Array | ArrayBuffer;

function toBytes(body: RawBody): Buffer {
  if (typeof body === "string") return Buffer.from(body, "utf8");
  if (body instanceof ArrayBuffer) return Buffer.from(new Uint8Array(body));
  return Buffer.from(body.buffer, body.byteOffset, body.byteLength);
}

/** Extract every `v1=` signature from a `PayMesh-Signature` header (comma separated, spaces allowed). */
export function parseSignatureHeader(header: string | null | undefined): string[] {
  if (!header) return [];
  const out: string[] = [];
  for (const part of header.split(",")) {
    const p = part.trim();
    if (p.startsWith("v1=")) {
      const v = p.slice(3).trim();
      if (v) out.push(v);
    }
  }
  return out;
}

/** Hex HMAC-SHA256(secret, `${timestamp}.${rawBody}`). */
export function computeSignature(rawBody: RawBody, secret: string, timestamp: string | number): string {
  return createHmac("sha256", secret)
    .update(`${timestamp}.`, "utf8")
    .update(toBytes(rawBody))
    .digest("hex");
}

function safeEqualHex(a: string, b: string): boolean {
  const ab = Buffer.from(a, "utf8");
  const bb = Buffer.from(b, "utf8");
  if (ab.length !== bb.length) {
    // Still do a constant-time comparison of equal-length data to avoid an early exit shortcut.
    timingSafeEqual(ab, ab);
    return false;
  }
  return timingSafeEqual(ab, bb);
}

export interface GenerateTestHeadersParams {
  payload: RawBody;
  /** One secret, or several to simulate rotation (one `v1=` per secret). */
  secret: string | string[];
  /** Unix seconds; defaults to now. */
  timestamp?: number;
}

/** Webhook verification helpers (07 §7.2.2). Available as `paymesh.webhooks` and as a named export. */
export class Webhooks {
  /**
   * Verify a webhook delivery and return the parsed event.
   *
   * @param rawBody   The exact bytes received (Buffer/string). Never re-serialise parsed JSON.
   * @param signatureHeader `PayMesh-Signature` header value.
   * @param timestampHeader `PayMesh-Timestamp` header value (unix seconds).
   * @param secret    The endpoint secret (`whsec_...`).
   * @param tolerance Maximum allowed |now − timestamp| in seconds. Default 300.
   * @param now       Current unix time in seconds (for tests). Defaults to the system clock.
   * @throws SignatureVerificationError
   */
  constructEvent<T = Event>(
    rawBody: RawBody,
    signatureHeader: string | null | undefined,
    timestampHeader: string | null | undefined,
    secret: string,
    tolerance: number = DEFAULT_TOLERANCE,
    now?: number,
  ): T {
    this.verifySignature(rawBody, signatureHeader, timestampHeader, secret, tolerance, now);
    try {
      return JSON.parse(toBytes(rawBody).toString("utf8")) as T;
    } catch (err) {
      throw new SignatureVerificationError({ message: "Webhook payload is not valid JSON", code: "invalid_payload", cause: err });
    }
  }

  /**
   * Verify a customer message posted to your message endpoint and return its payload. Messages are signed
   * exactly like webhooks, with the message endpoint's secret; `PayMesh-Event-Id` carries the message id.
   * Arguments as for `constructEvent`.
   * @throws SignatureVerificationError
   */
  constructCustomerMessage(
    rawBody: RawBody,
    signatureHeader: string | null | undefined,
    timestampHeader: string | null | undefined,
    secret: string,
    tolerance: number = DEFAULT_TOLERANCE,
    now?: number,
  ): CustomerMessagePayload {
    return this.constructEvent<CustomerMessagePayload>(rawBody, signatureHeader, timestampHeader, secret, tolerance, now);
  }

  /** Verify only; throws SignatureVerificationError on failure, returns true on success. */
  verifySignature(
    rawBody: RawBody,
    signatureHeader: string | null | undefined,
    timestampHeader: string | null | undefined,
    secret: string,
    tolerance: number = DEFAULT_TOLERANCE,
    now?: number,
  ): true {
    if (!secret) {
      throw new SignatureVerificationError({ message: "Webhook secret is empty", code: "missing_secret" });
    }
    if (typeof rawBody !== "string" && !(rawBody instanceof Uint8Array) && !(rawBody instanceof ArrayBuffer)) {
      throw new SignatureVerificationError({
        message: "rawBody must be the raw request body (string or Buffer), not parsed JSON",
        code: "invalid_payload",
      });
    }
    const signatures = parseSignatureHeader(signatureHeader);
    if (signatures.length === 0) {
      throw new SignatureVerificationError({ message: "No v1 signatures found in PayMesh-Signature header", code: "no_signatures" });
    }
    const ts = (timestampHeader ?? "").trim();
    if (!/^\d+$/.test(ts)) {
      throw new SignatureVerificationError({ message: "PayMesh-Timestamp header is missing or not an integer", code: "invalid_timestamp" });
    }
    const current = now ?? Math.floor(Date.now() / 1000);
    if (Math.abs(current - Number(ts)) > tolerance) {
      throw new SignatureVerificationError({ message: "Webhook timestamp is outside the tolerance window", code: "timestamp_outside_tolerance" });
    }
    const expected = computeSignature(rawBody, secret, ts);
    let ok = false;
    for (const sig of signatures) {
      if (safeEqualHex(expected, sig.toLowerCase())) ok = true;
    }
    if (!ok) {
      throw new SignatureVerificationError({ message: "No signature matches the expected signature for the payload", code: "signature_mismatch" });
    }
    return true;
  }

  /** Compute a `v1` signature (hex). Useful for tests. */
  generateSignature(payload: RawBody, secret: string, timestamp: number | string): string {
    return computeSignature(payload, secret, timestamp);
  }

  /** Build `PayMesh-Signature` / `PayMesh-Timestamp` headers for a payload (tests and local tooling). */
  generateTestHeaders(params: GenerateTestHeadersParams): { "PayMesh-Signature": string; "PayMesh-Timestamp": string } {
    const ts = String(params.timestamp ?? Math.floor(Date.now() / 1000));
    const secrets = Array.isArray(params.secret) ? params.secret : [params.secret];
    const sig = secrets.map((s) => `v1=${computeSignature(params.payload, s, ts)}`).join(", ");
    return { "PayMesh-Signature": sig, "PayMesh-Timestamp": ts };
  }
}

/** Shared stateless instance. */
export const webhooks = new Webhooks();
