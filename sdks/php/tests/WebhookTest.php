<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use PayMesh\Exception\SignatureVerificationException;
use PayMesh\Webhook;

final class WebhookTest extends \PHPUnit\Framework\TestCase
{
    private const SECRET = 'whsec_test_secret';
    private const NOW = 1764399600;
    private const PAYLOAD = '{"id":"evt_01","object":"event","type":"payment.succeeded","data":{"object":{"id":"pay_01","object":"payment","status":"succeeded"}}}';

    private static function sign(string $payload, string $secret, int $ts): string
    {
        return hash_hmac('sha256', $ts . '.' . $payload, $secret);
    }

    public function testValidSignature(): void
    {
        $sig = 'v1=' . self::sign(self::PAYLOAD, self::SECRET, self::NOW);
        $event = Webhook::constructEvent(self::PAYLOAD, $sig, (string) self::NOW, self::SECRET, 300, self::NOW + 10);
        self::assertSame('evt_01', $event->getId());
        self::assertSame('payment.succeeded', $event->getType());
        self::assertSame('succeeded', $event->getDataObject()->status);
        self::assertSame('pay_01', $event->data->object->id);
    }

    public function testKnownVector(): void
    {
        // HMAC-SHA256("whsec_test_secret", "1764399600." + payload), computed independently.
        $expected = hash_hmac('sha256', '1764399600.' . self::PAYLOAD, 'whsec_test_secret');
        $headers = Webhook::generateTestHeaders(self::PAYLOAD, self::SECRET, self::NOW);
        self::assertSame('v1=' . $expected, $headers['PayMesh-Signature']);
        self::assertSame('1764399600', $headers['PayMesh-Timestamp']);
    }

    public function testRotationAnyV1MayMatch(): void
    {
        $old = self::sign(self::PAYLOAD, 'whsec_old', self::NOW);
        $new = self::sign(self::PAYLOAD, self::SECRET, self::NOW);
        $header = "v1={$old}, v0=ignored, v1={$new}";
        $event = Webhook::constructEvent(self::PAYLOAD, $header, (string) self::NOW, self::SECRET, 300, self::NOW);
        self::assertSame('evt_01', $event->id);
        // and with the old secret during the overlap window
        Webhook::constructEvent(self::PAYLOAD, $header, (string) self::NOW, 'whsec_old', 300, self::NOW);
        $this->addToAssertionCount(1);
    }

    public function testTamperedBodyIsRejected(): void
    {
        $sig = 'v1=' . self::sign(self::PAYLOAD, self::SECRET, self::NOW);
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent(str_replace('succeeded', 'failed', self::PAYLOAD), $sig, (string) self::NOW, self::SECRET, 300, self::NOW);
    }

    public function testWrongSecretIsRejected(): void
    {
        $sig = 'v1=' . self::sign(self::PAYLOAD, 'whsec_other', self::NOW);
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent(self::PAYLOAD, $sig, (string) self::NOW, self::SECRET, 300, self::NOW);
    }

    /** @return iterable<string, array{int}> */
    public static function outsideTolerance(): iterable
    {
        yield 'stale' => [self::NOW + 301];
        yield 'future' => [self::NOW - 301];
    }

    #[\PHPUnit\Framework\Attributes\DataProvider('outsideTolerance')]
    public function testTimestampOutsideToleranceIsRejected(int $now): void
    {
        $sig = 'v1=' . self::sign(self::PAYLOAD, self::SECRET, self::NOW);
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent(self::PAYLOAD, $sig, (string) self::NOW, self::SECRET, 300, $now);
    }

    public function testTimestampAtToleranceBoundaryIsAccepted(): void
    {
        $sig = 'v1=' . self::sign(self::PAYLOAD, self::SECRET, self::NOW);
        Webhook::constructEvent(self::PAYLOAD, $sig, (string) self::NOW, self::SECRET, 300, self::NOW + 300);
        $this->addToAssertionCount(1);
    }

    /** @return iterable<string, array{?string, ?string}> */
    public static function malformed(): iterable
    {
        yield 'empty signature' => ['', (string) self::NOW];
        yield 'no v1' => ['v0=abc, t=123', (string) self::NOW];
        yield 'not hex' => ['v1=zzzz', (string) self::NOW];
        yield 'null headers' => [null, null];
        yield 'non numeric ts' => ['v1=' . str_repeat('a', 64), 'yesterday'];
        yield 'negative ts' => ['v1=' . str_repeat('a', 64), '-5'];
    }

    #[\PHPUnit\Framework\Attributes\DataProvider('malformed')]
    public function testMalformedHeadersAreRejected(?string $sig, ?string $ts): void
    {
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent(self::PAYLOAD, $sig, $ts, self::SECRET, 300, self::NOW);
    }

    public function testInvalidJsonIsRejectedAfterValidSignature(): void
    {
        $payload = 'not json';
        $sig = 'v1=' . self::sign($payload, self::SECRET, self::NOW);
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent($payload, $sig, (string) self::NOW, self::SECRET, 300, self::NOW);
    }
}
