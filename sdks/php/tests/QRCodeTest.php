<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use PayMesh\Webhook;

final class QRCodeTest extends TestCase
{
    private static function open(string $id = 'qrc_1'): array
    {
        return ['id' => $id, 'object' => 'qr_code', 'status' => 'active', 'usage' => 'multiple_use', 'amount' => null, 'currency' => 'INR',
            'name' => 'Counter 1', 'reference' => 'COUNTER-1', 'connection_id' => 'conn_1', 'provider' => 'sandbox', 'upi_uri' => 'upi://pay?pa=x',
            'expires_at' => null, 'payments_count' => 2, 'amount_received' => 50000, 'metadata' => [], 'livemode' => false,
            'created_at' => '2026-12-14T00:00:00.000Z', 'updated_at' => '2026-12-14T00:00:00.000Z'];
    }

    private static function closed(): array
    {
        return ['id' => 'qrc_2', 'object' => 'qr_code', 'status' => 'closed', 'usage' => 'single_use', 'amount' => 25000, 'currency' => 'INR',
            'name' => 'Invoice 7', 'description' => 'Invoice 7', 'reference' => 'INV-7', 'customer_id' => 'cus_1', 'connection_id' => 'conn_1',
            'provider' => 'razorpay', 'image_url' => 'https://rzp.example/qr.png', 'upi_uri' => 'upi://pay?pa=y', 'svg' => '<svg/>',
            'expires_at' => '2026-12-15T00:00:00.000Z', 'close_reason' => 'paid', 'closed_at' => '2026-12-14T00:05:00.000Z', 'payments_count' => 1,
            'amount_received' => 25000, 'metadata' => ['till' => '1'], 'livemode' => true, 'created_at' => '2026-12-14T00:00:00.000Z',
            'updated_at' => '2026-12-14T00:05:00.000Z'];
    }

    private static function oneOf(array $item, bool $more = false): array
    {
        return ['object' => 'list', 'data' => [$item], 'has_more' => $more, 'next_cursor' => $item['id']];
    }

    /** @return list<string> "METHOD path?query" of every request */
    private function lines(): array
    {
        return array_map(static function ($r): string {
            $q = $r->getUri()->getQuery();

            return $r->getMethod() . ' ' . $r->getUri()->getPath() . ($q === '' ? '' : '?' . $q);
        }, $this->http->requests);
    }

    private function body(int $i): string
    {
        return (string) $this->http->requests[$i]->getBody();
    }

    public function testQRCodes(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::closed());
        $this->http->queueJson(201, self::open());
        $this->http->queueJson(200, self::closed());
        $this->http->queueJson(200, self::oneOf(self::open('qrc_3'), true));
        $this->http->queueJson(200, self::oneOf(self::open()));
        $this->http->queueJson(200, self::closed());
        $this->http->queueJson(200, self::open());
        $this->http->queueJson(200, self::open());

        $q = $client->qrCodes->create(['usage' => 'single_use', 'amount' => 25000, 'currency' => 'INR', 'name' => 'Invoice 7', 'description' => 'Invoice 7',
            'reference' => 'INV-7', 'customer_id' => 'cus_1', 'connection_id' => 'conn_1', 'expires_at' => '2027-01-31T00:00:00.000Z',
            'metadata' => ['till' => '1']], ['idempotency_key' => 'qr-1']);
        foreach (self::closed() as $field => $value) {
            if ($field !== 'metadata') {
                self::assertSame($value, $q->{$field}, $field);
            }
        }
        self::assertSame('1', $q->metadata->till);
        $open = $client->qrCodes->create(['currency' => 'INR']);
        self::assertNull($open->amount);
        self::assertNull($open->expires_at);
        self::assertNull($open->svg);
        self::assertSame('<svg/>', $client->qrCodes->retrieve('qrc_2')->svg);
        $ids = [];
        foreach ($client->qrCodes->list(['status' => 'active', 'usage' => 'multiple_use', 'reference' => 'COUNTER-1', 'limit' => 1])->autoPagingIterator() as $each) {
            $ids[] = $each->id;
        }
        self::assertSame(['qrc_3', 'qrc_1'], $ids);
        self::assertSame('paid', $client->qrCodes->close('qrc_2')->close_reason);
        $client->qrCodes->testPayment('qrc_1', ['amount' => 25000]);
        $client->qrCodes->testPayment('qrc_1');

        self::assertSame([
            'POST /v1/qr_codes',
            'POST /v1/qr_codes',
            'GET /v1/qr_codes/qrc_2',
            'GET /v1/qr_codes?status=active&usage=multiple_use&reference=COUNTER-1&limit=1',
            'GET /v1/qr_codes?status=active&usage=multiple_use&reference=COUNTER-1&limit=1&starting_after=qrc_3',
            'POST /v1/qr_codes/qrc_2/close',
            'POST /v1/qr_codes/qrc_1/test_payment',
            'POST /v1/qr_codes/qrc_1/test_payment',
        ], $this->lines());
        self::assertSame('{"usage":"single_use","amount":25000,"currency":"INR","name":"Invoice 7","description":"Invoice 7","reference":"INV-7",'
            . '"customer_id":"cus_1","connection_id":"conn_1","expires_at":"2027-01-31T00:00:00.000Z","metadata":{"till":"1"}}', $this->body(0));
        self::assertSame('qr-1', $this->http->requests[0]->getHeaderLine('Idempotency-Key'));
        self::assertSame('{"currency":"INR"}', $this->body(1));
        self::assertTrue($this->http->requests[1]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[2]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[3]->hasHeader('Idempotency-Key'));
        self::assertSame('{}', $this->body(5));
        self::assertTrue($this->http->requests[5]->hasHeader('Idempotency-Key'));
        self::assertSame('{"amount":25000}', $this->body(6));
        self::assertTrue($this->http->requests[6]->hasHeader('Idempotency-Key'));
        self::assertSame('{}', $this->body(7));
    }

    public function testPaymentsOfACode(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, self::oneOf(['id' => 'pay_1', 'object' => 'payment', 'order_id' => 'COUNTER-1/pay_x', 'amount' => 100, 'currency' => 'INR',
            'status' => 'succeeded', 'qr_code_id' => 'qrc_1']));
        self::assertSame('qrc_1', $client->payments->list(['qr_code_id' => 'qrc_1'])->getData()[0]->qr_code_id);
        self::assertSame(['GET /v1/payments?qr_code_id=qrc_1'], $this->lines());
    }

    public function testEvents(): void
    {
        foreach (['qr_code.created' => self::open(), 'qr_code.closed' => self::closed()] as $type => $object) {
            $payload = json_encode(['id' => 'evt_1', 'object' => 'event', 'type' => $type, 'data' => ['object' => $object]], JSON_THROW_ON_ERROR);
            $headers = Webhook::generateTestHeaders($payload, 'whsec_x', 1764399600);
            $event = Webhook::constructEvent($payload, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], 'whsec_x', 300, 1764399600);
            self::assertSame($type, $event->getType());
            self::assertSame($object['id'], $event->getDataObject()->id);
            self::assertSame($object['amount'], $event->getDataObject()->amount);
        }
    }
}
