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

    public function testTamperedTimestampIsRejected(): void
    {
        $sig = 'v1=' . self::sign(self::PAYLOAD, self::SECRET, self::NOW);
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent(self::PAYLOAD, $sig, (string) (self::NOW + 1), self::SECRET, 300, self::NOW);
    }

    public function testToleratesOddSpacingAndIgnoresUnknownSchemes(): void
    {
        $sig = self::sign(self::PAYLOAD, self::SECRET, self::NOW);
        $event = Webhook::constructEvent(self::PAYLOAD, " v0=deadbeef ,v1={$sig},  v2=abc ", ' ' . self::NOW . ' ', self::SECRET, 300, self::NOW);
        self::assertSame('evt_01', $event->getId());
        $event = Webhook::constructEvent(self::PAYLOAD, 'v1=' . strtoupper($sig), (string) self::NOW, self::SECRET, 300, self::NOW);
        self::assertSame('evt_01', $event->getId());
    }

    public function testHonoursACustomTolerance(): void
    {
        $old = self::NOW - 1000;
        $sig = 'v1=' . self::sign(self::PAYLOAD, self::SECRET, $old);
        try {
            Webhook::constructEvent(self::PAYLOAD, $sig, (string) $old, self::SECRET, 300, self::NOW);
            self::fail('expected SignatureVerificationException');
        } catch (SignatureVerificationException) {
        }
        self::assertSame('evt_01', Webhook::constructEvent(self::PAYLOAD, $sig, (string) $old, self::SECRET, 1200, self::NOW)->getId());
    }

    public function testEmptySecretIsRejected(): void
    {
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent(self::PAYLOAD, 'v1=' . self::sign(self::PAYLOAD, '', self::NOW), (string) self::NOW, '', 300, self::NOW);
    }

    public function testUsesTheSystemClockByDefault(): void
    {
        $headers = Webhook::generateTestHeaders(self::PAYLOAD, self::SECRET);
        $event = Webhook::constructEvent(self::PAYLOAD, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], self::SECRET);
        self::assertSame('evt_01', $event->getId());
    }

    // ---------------------------------------------------------------- signatures made by the server

    /*
     * Produced once by the PayMesh server's own signer (internal/webhooks Sign / SignatureHeader,
     * the code that signs real deliveries) for two secrets in the server's whsec_ format: the
     * active secret first, then the previous secret during its rotation overlap (REQ-WHO-004). The
     * body has multi-byte UTF-8 and HTML characters to pin raw-byte hashing. The values were
     * cross-checked with the server's Verify and an independent HMAC implementation.
     */
    private const SERVER_ACTIVE = 'whsec_zOG3GM-bwN7Lckww8Nr4GC1dEQzGSHlYxxBS_4wDN2g';
    private const SERVER_PREVIOUS = 'whsec_YIJQ-jG4P1hFELxoXuXMcK-fHHKv3T7m9-pv8ILXol8';
    private const SERVER_TS = 1764399600;
    private const SERVER_BODY = '{"id":"evt_01JDA7VECTOR0000000000000000","object":"event","type":"payment.succeeded",'
        . '"api_version":"2026-12-01","created_at":"2026-11-29T07:00:00.000Z","livemode":false,"tenant_id":"ten_01JDVECTOR",'
        . '"data":{"object":{"id":"pay_01JDA6S4W5Y7Q8Z9X0V1B2N3M4","object":"payment","order_id":"order_12345",'
        . '"amount":250000,"currency":"INR","status":"succeeded","description":"Order ₹2,500.00 for Zoë",'
        . '"metadata":{"note":"a/b <tag>"}},"previous_attributes":{"status":"requires_customer_action"}},"sequence":4}';
    /** PayMesh-Signature during rotation, exactly as the server sends it. */
    private const SERVER_ROTATION_HEADER = 'v1=0d826b0bad8d1fba249c126d9610a502ee4d3637db329b033802b6bb2791d061, '
        . 'v1=5f60369467385c8f5bb49a062d84d2b8e5855dfdff71de70ec39982f29ca85bc';
    /** PayMesh-Signature once the overlap has ended (active secret only). */
    private const SERVER_SINGLE_HEADER = 'v1=0d826b0bad8d1fba249c126d9610a502ee4d3637db329b033802b6bb2791d061';

    public function testServerVectorBodyIsTheExactByteSequenceThatWasSigned(): void
    {
        self::assertSame(502, strlen(self::SERVER_BODY));
    }

    public function testVerifiesServerSignaturesWithEitherSecretDuringRotation(): void
    {
        foreach ([self::SERVER_ACTIVE, self::SERVER_PREVIOUS] as $secret) {
            $event = Webhook::constructEvent(self::SERVER_BODY, self::SERVER_ROTATION_HEADER, (string) self::SERVER_TS, $secret, 300, self::SERVER_TS);
            self::assertSame('evt_01JDA7VECTOR0000000000000000', $event->getId());
            self::assertSame(4, $event->sequence);
            self::assertSame('Order ₹2,500.00 for Zoë', $event->getDataObject()->description);
        }
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent(self::SERVER_BODY, self::SERVER_ROTATION_HEADER, (string) self::SERVER_TS, 'whsec_some_other_secret', 300, self::SERVER_TS);
    }

    public function testServerSingleSignatureAcceptsOnlyTheActiveSecretAfterTheOverlap(): void
    {
        $event = Webhook::constructEvent(self::SERVER_BODY, self::SERVER_SINGLE_HEADER, (string) self::SERVER_TS, self::SERVER_ACTIVE, 300, self::SERVER_TS);
        self::assertSame('evt_01JDA7VECTOR0000000000000000', $event->getId());
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent(self::SERVER_BODY, self::SERVER_SINGLE_HEADER, (string) self::SERVER_TS, self::SERVER_PREVIOUS, 300, self::SERVER_TS);
    }

    public function testServerSignaturesHonourTheThreeHundredSecondTolerance(): void
    {
        foreach ([self::SERVER_TS - 300, self::SERVER_TS + 300] as $now) {
            $event = Webhook::constructEvent(self::SERVER_BODY, self::SERVER_ROTATION_HEADER, (string) self::SERVER_TS, self::SERVER_ACTIVE, 300, $now);
            self::assertSame('evt_01JDA7VECTOR0000000000000000', $event->getId());
        }
        foreach ([self::SERVER_TS - 301, self::SERVER_TS + 301] as $now) {
            try {
                Webhook::constructEvent(self::SERVER_BODY, self::SERVER_ROTATION_HEADER, (string) self::SERVER_TS, self::SERVER_ACTIVE, 300, $now);
                self::fail("accepted at now={$now}");
            } catch (SignatureVerificationException) {
            }
        }
        // A body re-encoded by json_encode (escaped unicode and slashes) is not the signed byte sequence.
        $reencoded = json_encode(json_decode(self::SERVER_BODY, true));
        self::assertNotSame(self::SERVER_BODY, $reencoded);
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructEvent($reencoded, self::SERVER_ROTATION_HEADER, (string) self::SERVER_TS, self::SERVER_ACTIVE, 300, self::SERVER_TS);
    }

    public function testTestHeaderHelperMatchesTheServerSigner(): void
    {
        [$active, $previous] = explode(', ', self::SERVER_ROTATION_HEADER);
        self::assertSame($active, Webhook::generateTestHeaders(self::SERVER_BODY, self::SERVER_ACTIVE, self::SERVER_TS)['PayMesh-Signature']);
        self::assertSame($previous, Webhook::generateTestHeaders(self::SERVER_BODY, self::SERVER_PREVIOUS, self::SERVER_TS)['PayMesh-Signature']);
    }

    private const MESSAGE = '{"id":"msg_01","object":"customer_message","kind":"payment_link","channel":"whatsapp","to":"+919800000000",'
        . '"text":"Pay ₹2,500.00 to Shop: https://pay.example/l/1","template":"payment_link",'
        . '"variables":{"merchant":"Shop","amount":"₹2,500.00","url":"https://pay.example/l/1"},'
        . '"object_type":"payment_link","object_id":"plink_1","livemode":false,"created_at":"2026-12-10T00:00:00Z"}';

    public function testCustomerMessageWithAValidSignature(): void
    {
        $headers = Webhook::generateTestHeaders(self::MESSAGE, self::SECRET, self::NOW);
        $m = Webhook::constructCustomerMessage(self::MESSAGE, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], self::SECRET, 300, self::NOW + 5);
        self::assertInstanceOf(\PayMesh\CustomerMessagePayload::class, $m);
        self::assertSame('msg_01', $m->getId());
        self::assertSame('whatsapp', $m->getChannel());
        self::assertSame('+919800000000', $m->getTo());
        self::assertSame('payment_link', $m->getTemplate());
        self::assertSame('₹2,500.00', $m->getVariables()['amount']);
        self::assertSame('plink_1', $m->object_id);
    }

    public function testCustomerMessageWithAWrongSignatureIsRejected(): void
    {
        $sig = 'v1=' . self::sign(self::MESSAGE, 'whsec_other', self::NOW);
        $this->expectException(SignatureVerificationException::class);
        Webhook::constructCustomerMessage(self::MESSAGE, $sig, (string) self::NOW, self::SECRET, 300, self::NOW);
    }
}
