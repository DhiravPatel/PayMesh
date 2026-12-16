<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use PayMesh\Collection;
use PayMesh\Webhook;

final class TransferTest extends TestCase
{
    private static function recipient(string $id = 'trcp_1'): array
    {
        return ['id' => $id, 'object' => 'transfer_recipient', 'connection_id' => 'conn_1', 'provider_account_id' => 'acc_GRWKk7qQsLnDjX',
            'name' => 'Seller A', 'reference' => 'seller-a', 'status' => 'active', 'metadata' => ['tier' => 'gold'], 'livemode' => false,
            'created_at' => '2026-12-14T00:00:00.000Z', 'updated_at' => '2026-12-14T00:00:00.000Z'];
    }

    private static function transfer(string $id = 'xfr_1'): array
    {
        return ['id' => $id, 'object' => 'transfer', 'payment_id' => 'pay_1', 'recipient_id' => 'trcp_1', 'amount' => 60000, 'currency' => 'INR',
            'status' => 'processed', 'amount_reversed' => 0, 'on_hold' => false, 'hold_until' => null, 'settlement_status' => 'pending',
            'description' => 'Order 1042', 'metadata' => ['order' => '1042'], 'livemode' => false, 'created_at' => '2026-12-14T00:00:00.000Z',
            'processed_at' => '2026-12-14T00:00:05.000Z'];
    }

    private static function heldFailed(): array
    {
        return ['id' => 'xfr_2', 'object' => 'transfer', 'payment_id' => 'pay_1', 'recipient_id' => 'trcp_2', 'amount' => 30000, 'currency' => 'INR',
            'status' => 'failed', 'amount_reversed' => 0, 'on_hold' => true, 'hold_until' => '2027-01-31T00:00:00.000Z', 'settlement_status' => 'on_hold',
            'failure_code' => 'provider_unconfirmed', 'failure_message' => 'The provider never confirmed the transfer', 'metadata' => [],
            'livemode' => true, 'created_at' => '2026-12-14T00:00:00.000Z'];
    }

    private static function reversal(string $id = 'xfrv_1', string $status = 'succeeded'): array
    {
        return ['id' => $id, 'object' => 'transfer_reversal', 'transfer_id' => 'xfr_1', 'amount' => 20000, 'status' => $status,
            'livemode' => false, 'created_at' => '2026-12-15T00:00:00.000Z'];
    }

    private static function oneOf(array $item, bool $more = false): array
    {
        return ['object' => 'list', 'data' => [$item], 'has_more' => $more, 'next_cursor' => $more ? $item['id'] : null];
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

    public function testTransferRecipients(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::recipient());
        $this->http->queueJson(200, self::recipient());
        $this->http->queueJson(200, self::oneOf(self::recipient('trcp_2'), true));
        $this->http->queueJson(200, self::oneOf(self::recipient()));
        $this->http->queueJson(200, ['status' => 'disabled', 'name' => 'Seller A (old)'] + self::recipient());

        $r = $client->transferRecipients->create(['provider_account_id' => 'acc_GRWKk7qQsLnDjX', 'name' => 'Seller A', 'reference' => 'seller-a',
            'connection_id' => 'conn_1', 'metadata' => ['tier' => 'gold']], ['idempotency_key' => 'rcp-1']);
        foreach (self::recipient() as $field => $value) {
            if ($field !== 'metadata') {
                self::assertSame($value, $r->{$field}, $field);
            }
        }
        self::assertSame('gold', $r->metadata->tier);
        self::assertSame('acc_GRWKk7qQsLnDjX', $client->transferRecipients->retrieve('trcp_1')->provider_account_id);
        $ids = [];
        foreach ($client->transferRecipients->list(['status' => 'active', 'reference' => 'seller-a', 'limit' => 1])->autoPagingIterator() as $each) {
            $ids[] = $each->id;
        }
        self::assertSame(['trcp_2', 'trcp_1'], $ids);
        $u = $client->transferRecipients->update('trcp_1', ['name' => 'Seller A (old)', 'status' => 'disabled', 'metadata' => ['tier' => 'silver']]);
        self::assertSame('disabled', $u->status);

        self::assertSame([
            'POST /v1/transfer_recipients',
            'GET /v1/transfer_recipients/trcp_1',
            'GET /v1/transfer_recipients?status=active&reference=seller-a&limit=1',
            'GET /v1/transfer_recipients?status=active&reference=seller-a&limit=1&starting_after=trcp_2',
            'PATCH /v1/transfer_recipients/trcp_1',
        ], $this->lines());
        self::assertSame('{"provider_account_id":"acc_GRWKk7qQsLnDjX","name":"Seller A","reference":"seller-a","connection_id":"conn_1",'
            . '"metadata":{"tier":"gold"}}', $this->body(0));
        self::assertSame('rcp-1', $this->http->requests[0]->getHeaderLine('Idempotency-Key'));
        self::assertFalse($this->http->requests[1]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[2]->hasHeader('Idempotency-Key'));
        self::assertSame('{"name":"Seller A (old)","status":"disabled","metadata":{"tier":"silver"}}', $this->body(4));
        self::assertTrue($this->http->requests[4]->hasHeader('Idempotency-Key'));
    }

    public function testTransfers(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, ['object' => 'list', 'data' => [self::transfer(), self::heldFailed()], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(200, self::heldFailed());
        $this->http->queueJson(200, self::oneOf(self::transfer('xfr_3'), true));
        $this->http->queueJson(200, self::oneOf(self::transfer()));

        $made = $client->transfers->create('pay_1', ['transfers' => [
            ['recipient_id' => 'trcp_1', 'amount' => 60000, 'description' => 'Order 1042', 'metadata' => ['order' => '1042']],
            ['recipient_id' => 'trcp_2', 'amount' => 30000, 'on_hold' => true, 'hold_until' => '2027-01-31T00:00:00.000Z'],
        ]], ['idempotency_key' => 'split-1']);
        self::assertInstanceOf(Collection::class, $made);
        self::assertCount(2, $made);
        [$first, $second] = $made->getData();
        foreach (self::transfer() as $field => $value) {
            if ($field !== 'metadata') {
                self::assertSame($value, $first->{$field}, $field);
            }
        }
        self::assertSame('1042', $first->metadata->order);
        self::assertNull($first->failure_code);
        foreach (self::heldFailed() as $field => $value) {
            if ($field !== 'metadata') {
                self::assertSame($value, $second->{$field}, $field);
            }
        }
        self::assertSame('provider_unconfirmed', $client->transfers->retrieve('xfr_2')->failure_code);
        $ids = [];
        foreach ($client->transfers->list(['payment_id' => 'pay_1', 'recipient_id' => 'trcp_1', 'status' => 'processed', 'limit' => 1])->autoPagingIterator() as $each) {
            $ids[] = $each->id;
        }
        self::assertSame(['xfr_3', 'xfr_1'], $ids);

        self::assertSame([
            'POST /v1/payments/pay_1/transfers',
            'GET /v1/transfers/xfr_2',
            'GET /v1/transfers?payment_id=pay_1&recipient_id=trcp_1&status=processed&limit=1',
            'GET /v1/transfers?payment_id=pay_1&recipient_id=trcp_1&status=processed&limit=1&starting_after=xfr_3',
        ], $this->lines());
        self::assertSame('{"transfers":[{"recipient_id":"trcp_1","amount":60000,"description":"Order 1042","metadata":{"order":"1042"}},'
            . '{"recipient_id":"trcp_2","amount":30000,"on_hold":true,"hold_until":"2027-01-31T00:00:00.000Z"}]}', $this->body(0));
        self::assertSame('split-1', $this->http->requests[0]->getHeaderLine('Idempotency-Key'));
        self::assertFalse($this->http->requests[1]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[2]->hasHeader('Idempotency-Key'));
    }

    public function testReversalsHoldAndRelease(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::reversal());
        $this->http->queueJson(201, ['failure_message' => 'Insufficient balance'] + self::reversal('xfrv_2', 'failed'));
        $this->http->queueJson(200, ['object' => 'list', 'data' => [self::reversal(), self::reversal('xfrv_2', 'failed')], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(200, ['on_hold' => true, 'hold_until' => '2027-01-31T00:00:00.000Z'] + self::transfer());
        $this->http->queueJson(200, ['on_hold' => true] + self::transfer());
        $this->http->queueJson(200, self::transfer());

        $rev = $client->transfers->reverse('xfr_1', ['amount' => 20000], ['idempotency_key' => 'rev-1']);
        foreach (self::reversal() as $field => $value) {
            self::assertSame($value, $rev->{$field}, $field);
        }
        self::assertNull($rev->failure_message);
        self::assertSame('Insufficient balance', $client->transfers->reverse('xfr_1')->failure_message);
        $all = $client->transfers->listReversals('xfr_1');
        self::assertSame(['xfrv_1', 'xfrv_2'], array_map(static fn ($r) => $r->id, $all->getData()));
        self::assertFalse($all->hasMore());
        $held = $client->transfers->hold('xfr_1', ['hold_until' => '2027-01-31T00:00:00.000Z'], ['idempotency_key' => 'hold-1']);
        self::assertTrue($held->on_hold);
        self::assertSame('2027-01-31T00:00:00.000Z', $held->hold_until);
        self::assertNull($client->transfers->hold('xfr_1')->hold_until);
        $released = $client->transfers->release('xfr_1', ['idempotency_key' => 'release-1']);
        self::assertFalse($released->on_hold);

        self::assertSame([
            'POST /v1/transfers/xfr_1/reversals',
            'POST /v1/transfers/xfr_1/reversals',
            'GET /v1/transfers/xfr_1/reversals',
            'POST /v1/transfers/xfr_1/hold',
            'POST /v1/transfers/xfr_1/hold',
            'POST /v1/transfers/xfr_1/release',
        ], $this->lines());
        self::assertSame('{"amount":20000}', $this->body(0));
        self::assertSame('rev-1', $this->http->requests[0]->getHeaderLine('Idempotency-Key'));
        self::assertSame('{}', $this->body(1));
        self::assertTrue($this->http->requests[1]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[2]->hasHeader('Idempotency-Key'));
        self::assertSame('{"hold_until":"2027-01-31T00:00:00.000Z"}', $this->body(3));
        self::assertSame('hold-1', $this->http->requests[3]->getHeaderLine('Idempotency-Key'));
        self::assertSame('{}', $this->body(4));
        self::assertTrue($this->http->requests[4]->hasHeader('Idempotency-Key'));
        self::assertSame('{}', $this->body(5));
        self::assertSame('release-1', $this->http->requests[5]->getHeaderLine('Idempotency-Key'));
    }

    public function testEvents(): void
    {
        $reversed = ['status' => 'partially_reversed', 'amount_reversed' => 20000] + self::transfer();
        foreach (['transfer.processed' => self::transfer(), 'transfer.failed' => self::heldFailed(), 'transfer.reversed' => $reversed] as $type => $object) {
            $payload = json_encode(['id' => 'evt_1', 'object' => 'event', 'type' => $type, 'data' => ['object' => $object]], JSON_THROW_ON_ERROR);
            $headers = Webhook::generateTestHeaders($payload, 'whsec_x', 1764399600);
            $event = Webhook::constructEvent($payload, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], 'whsec_x', 300, 1764399600);
            self::assertSame($type, $event->getType());
            self::assertSame($object['id'], $event->getDataObject()->id);
            self::assertSame($object['status'], $event->getDataObject()->status);
            self::assertSame($object['amount_reversed'], $event->getDataObject()->amount_reversed);
        }
    }
}
