<?php

declare(strict_types=1);

namespace PayMesh;

use PayMesh\Exception\SignatureVerificationException;

/**
 * Webhook verification (07 §7.2.2).
 *
 *   PayMesh-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + raw_body)>[, v1=<…>]
 *   PayMesh-Timestamp: <unix seconds>
 *
 * Several v1 values are present during secret rotation; any match is accepted. Timestamps more
 * than 300 s away from now are rejected. After verifying, deduplicate on the event id
 * (PayMesh-Event-Id header / $event->id): delivery is at-least-once.
 */
final class Webhook
{
    public const DEFAULT_TOLERANCE = 300;

    /**
     * Verifies the signature and returns the parsed event.
     *
     * @param string $payload the raw request body exactly as received (not re-encoded JSON)
     * @throws SignatureVerificationException
     */
    public static function constructEvent(
        string $payload,
        ?string $sigHeader,
        ?string $tsHeader,
        string $secret,
        int $tolerance = self::DEFAULT_TOLERANCE,
        ?int $now = null,
    ): Event {
        self::verifySignature($payload, $sigHeader, $tsHeader, $secret, $tolerance, $now);
        try {
            $data = json_decode($payload, true, 512, JSON_THROW_ON_ERROR);
        } catch (\JsonException $e) {
            throw new SignatureVerificationException('Webhook payload is not valid JSON', 0, $e);
        }
        if (!is_array($data) || array_is_list($data)) {
            throw new SignatureVerificationException('Webhook payload is not a JSON object');
        }

        return new Event($data);
    }

    /**
     * Verifies a customer message posted to your message endpoint (signed exactly like a webhook,
     * with the endpoint's secret; PayMesh-Event-Id is the message id) and returns it.
     *
     * @param string $payload the raw request body exactly as received (not re-encoded JSON)
     * @throws SignatureVerificationException
     */
    public static function constructCustomerMessage(
        string $payload,
        ?string $sigHeader,
        ?string $tsHeader,
        string $secret,
        int $tolerance = self::DEFAULT_TOLERANCE,
        ?int $now = null,
    ): CustomerMessagePayload {
        self::verifySignature($payload, $sigHeader, $tsHeader, $secret, $tolerance, $now);
        try {
            $data = json_decode($payload, true, 512, JSON_THROW_ON_ERROR);
        } catch (\JsonException $e) {
            throw new SignatureVerificationException('Customer message payload is not valid JSON', 0, $e);
        }
        if (!is_array($data) || array_is_list($data)) {
            throw new SignatureVerificationException('Customer message payload is not a JSON object');
        }

        return new CustomerMessagePayload($data);
    }

    /**
     * @throws SignatureVerificationException
     */
    public static function verifySignature(
        string $payload,
        ?string $sigHeader,
        ?string $tsHeader,
        string $secret,
        int $tolerance = self::DEFAULT_TOLERANCE,
        ?int $now = null,
    ): void {
        if ($secret === '') {
            throw new SignatureVerificationException('Webhook secret is empty');
        }
        $ts = trim((string) $tsHeader);
        if (preg_match('/^\d{1,12}$/', $ts) !== 1) {
            throw new SignatureVerificationException('Missing or invalid PayMesh-Timestamp header');
        }
        $now ??= time();
        if ($tolerance > 0 && abs($now - (int) $ts) > $tolerance) {
            throw new SignatureVerificationException('Webhook timestamp is outside the tolerance window');
        }
        $signatures = self::parseSignatures((string) $sigHeader);
        if ($signatures === []) {
            throw new SignatureVerificationException('No v1 signature in PayMesh-Signature header');
        }
        $expected = hash_hmac('sha256', $ts . '.' . $payload, $secret);
        foreach ($signatures as $candidate) {
            if (hash_equals($expected, $candidate)) {
                return;
            }
        }
        throw new SignatureVerificationException('No signature matches the expected signature');
    }

    /**
     * Builds header values for testing your webhook handler.
     *
     * @return array{PayMesh-Signature: string, PayMesh-Timestamp: string}
     */
    public static function generateTestHeaders(string $payload, string $secret, ?int $timestamp = null): array
    {
        $ts = (string) ($timestamp ?? time());

        return [
            'PayMesh-Signature' => 'v1=' . hash_hmac('sha256', $ts . '.' . $payload, $secret),
            'PayMesh-Timestamp' => $ts,
        ];
    }

    /** @return list<string> lower-case hex v1 values; other schemes are ignored */
    private static function parseSignatures(string $header): array
    {
        $out = [];
        foreach (explode(',', $header) as $part) {
            $part = trim($part);
            if (!str_starts_with($part, 'v1=')) {
                continue;
            }
            $sig = strtolower(trim(substr($part, 3)));
            if (preg_match('/^[0-9a-f]{64}$/', $sig) === 1) {
                $out[] = $sig;
            }
        }

        return $out;
    }
}
