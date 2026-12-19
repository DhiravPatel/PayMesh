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

    private static function plan(): array
    {
        return ['object' => 'transfer_plan', 'payment_id' => 'pay_1', 'status' => 'done', 'transfers' => self::PLAN,
            'transfer_ids' => ['xfr_1', 'xfr_2'], 'livemode' => false, 'created_at' => '2026-12-14T00:00:00.000Z',
            'updated_at' => '2026-12-14T00:01:00.000Z'];
    }

    private const PLAN = [
        ['recipient_id' => 'trcp_1', 'percent' => 87.5, 'description' => 'Seller share'],
        ['recipient_id' => 'trcp_2', 'amount' => 2000, 'on_hold' => true, 'hold_days' => 7],
    ];

    public function testSplitPlans(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, ['id' => 'pay_1', 'object' => 'payment', 'status' => 'requires_action']);
        $this->http->queueJson(201, ['id' => 'cs_1', 'object' => 'checkout_session', 'status' => 'open', 'amount' => 100000,
            'currency' => 'INR', 'order_id' => 'o', 'url' => 'https://pay/cs_1', 'transfers' => [['recipient_id' => 'trcp_1', 'percent' => 12.25]]]);
        $this->http->queueJson(201, ['id' => 'plink_1', 'object' => 'payment_link', 'url' => 'https://pay/l/1', 'amount' => 50000,
            'currency' => 'INR', 'transfers' => self::PLAN]);

        $client->payments->create(['amount' => 100000, 'currency' => 'INR', 'order_id' => 'o', 'transfers' => self::PLAN]);
        $session = $client->checkoutSessions->create(['amount' => 100000, 'currency' => 'INR', 'order_id' => 'o', 'return_url' => 'https://m/r',
            'transfers' => [['recipient_id' => 'trcp_1', 'percent' => 12.25], ['recipient_id' => 'trcp_2', 'amount' => 60000, 'on_hold' => true]]]);
        $link = $client->paymentLinks->create(['amount' => 50000, 'currency' => 'INR', 'description' => 'Handmade lamp', 'transfers' => self::PLAN]);

        self::assertSame(['POST /v1/payments', 'POST /v1/checkout/sessions', 'POST /v1/payment_links'], $this->lines());
        $plan = '"transfers":[{"recipient_id":"trcp_1","percent":87.5,"description":"Seller share"},'
            . '{"recipient_id":"trcp_2","amount":2000,"on_hold":true,"hold_days":7}]';
        self::assertSame('{"amount":100000,"currency":"INR","order_id":"o",' . $plan . '}', $this->body(0));
        self::assertSame('{"amount":100000,"currency":"INR","order_id":"o","return_url":"https://m/r","transfers":['
            . '{"recipient_id":"trcp_1","percent":12.25},{"recipient_id":"trcp_2","amount":60000,"on_hold":true}]}', $this->body(1));
        self::assertSame('{"amount":50000,"currency":"INR","description":"Handmade lamp",' . $plan . '}', $this->body(2));

        self::assertSame(12.25, $session->transfers[0]->percent);
        self::assertNull($session->transfers[0]->amount);
        self::assertSame(87.5, $link->transfers[0]->percent);
        self::assertSame(2000, $link->transfers[1]->amount);
        self::assertTrue($link->transfers[1]->on_hold);
        self::assertSame(7, $link->transfers[1]->hold_days);
    }

    public function testRetrievePlan(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, self::plan());
        $this->http->queueJson(200, ['status' => 'failed', 'transfer_ids' => [], 'failure_message' => 'The recipient trcp_2 is disabled'] + self::plan());

        $plan = $client->transfers->retrievePlan('pay_1');
        foreach (self::plan() as $field => $value) {
            if ($field !== 'transfers') {
                self::assertSame($value, $plan->{$field}, $field);
            }
        }
        self::assertNull($plan->failure_message);
        self::assertCount(2, $plan->transfers);
        foreach (self::PLAN as $i => $item) {
            self::assertSame($item, $plan->transfers[$i]->toArray());
        }
        self::assertSame(87.5, $plan->transfers[0]->percent);
        self::assertNull($plan->transfers[0]->hold_days);

        $failed = $client->transfers->retrievePlan('pay_1');
        self::assertSame('failed', $failed->status);
        self::assertSame([], $failed->transfer_ids);
        self::assertSame('The recipient trcp_2 is disabled', $failed->failure_message);

        self::assertSame(['GET /v1/payments/pay_1/transfer_plan', 'GET /v1/payments/pay_1/transfer_plan'], $this->lines());
        self::assertFalse($this->http->requests[0]->hasHeader('Idempotency-Key'));
    }

    public function testPlanFailedEvent(): void
    {
        $object = ['status' => 'failed', 'transfer_ids' => [], 'failure_message' => 'The recipient trcp_2 is disabled'] + self::plan();
        $payload = json_encode(['id' => 'evt_1', 'object' => 'event', 'type' => 'transfer_plan.failed', 'data' => ['object' => $object]], JSON_THROW_ON_ERROR);
        $headers = Webhook::generateTestHeaders($payload, 'whsec_x', 1764399600);
        $event = Webhook::constructEvent($payload, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], 'whsec_x', 300, 1764399600);
        self::assertSame('transfer_plan.failed', $event->getType());
        $plan = $event->getDataObject();
        self::assertSame('transfer_plan', $plan->object);
        self::assertSame('failed', $plan->status);
        self::assertSame('The recipient trcp_2 is disabled', $plan->failure_message);
        self::assertSame(87.5, $plan->transfers[0]->percent);
    }

    private static function refundReversal(): array
    {
        return ['object' => 'refund_transfer_reversal', 'refund_id' => 'rfd_1', 'payment_id' => 'pay_1', 'status' => 'done',
            'reversal_ids' => ['xfrv_1', 'xfrv_2'], 'livemode' => false, 'created_at' => '2026-12-14T00:00:00.000Z',
            'updated_at' => '2026-12-14T00:01:00.000Z'];
    }

    public function testRefundsThatReverseTransfers(): void
    {
        $client = $this->client();
        $refund = ['id' => 'rfd_1', 'object' => 'refund', 'payment_id' => 'pay_1', 'amount' => 25000, 'currency' => 'INR', 'status' => 'pending'];
        $this->http->queueJson(201, $refund);
        $this->http->queueJson(201, $refund);
        $this->http->queueJson(200, self::refundReversal());
        $this->http->queueJson(200, ['status' => 'failed', 'reversal_ids' => ['xfrv_1'], 'failure_message' => 'Insufficient balance at the recipient']
            + self::refundReversal());
        $this->http->queueJson(200, ['object' => 'list', 'data' => [['refund_id' => 'rfd_1'] + self::reversal()], 'has_more' => false, 'next_cursor' => null]);

        $client->refunds->create(['payment_id' => 'pay_1', 'amount' => 25000, 'reverse_transfers' => true]);
        $client->payments->createRefund('pay_1', ['amount' => 25000, 'reverse_transfers' => true]);
        $rev = $client->refunds->transferReversal('rfd_1');
        foreach (self::refundReversal() as $field => $value) {
            self::assertSame($value, $rev->{$field}, $field);
        }
        self::assertNull($rev->failure_message);
        $failed = $client->refunds->transferReversal('rfd_1');
        self::assertSame('failed', $failed->status);
        self::assertSame(['xfrv_1'], $failed->reversal_ids);
        self::assertSame('Insufficient balance at the recipient', $failed->failure_message);
        $reversals = $client->transfers->listReversals('xfr_1');
        self::assertSame('rfd_1', $reversals->getData()[0]->refund_id);

        self::assertSame([
            'POST /v1/refunds',
            'POST /v1/payments/pay_1/refunds',
            'GET /v1/refunds/rfd_1/transfer_reversal',
            'GET /v1/refunds/rfd_1/transfer_reversal',
            'GET /v1/transfers/xfr_1/reversals',
        ], $this->lines());
        self::assertSame('{"payment_id":"pay_1","amount":25000,"reverse_transfers":true}', $this->body(0));
        self::assertSame('{"amount":25000,"reverse_transfers":true}', $this->body(1));
        self::assertFalse($this->http->requests[2]->hasHeader('Idempotency-Key'));
    }

    public function testRefundTransferReversalFailedEvent(): void
    {
        $object = ['status' => 'failed', 'reversal_ids' => ['xfrv_1'], 'failure_message' => 'Insufficient balance at the recipient'] + self::refundReversal();
        $payload = json_encode(['id' => 'evt_1', 'object' => 'event', 'type' => 'refund_transfer_reversal.failed', 'data' => ['object' => $object]], JSON_THROW_ON_ERROR);
        $headers = Webhook::generateTestHeaders($payload, 'whsec_x', 1764399600);
        $event = Webhook::constructEvent($payload, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], 'whsec_x', 300, 1764399600);
        self::assertSame('refund_transfer_reversal.failed', $event->getType());
        $rev = $event->getDataObject();
        self::assertSame('refund_transfer_reversal', $rev->object);
        self::assertSame('rfd_1', $rev->refund_id);
        self::assertSame('failed', $rev->status);
        self::assertSame(['xfrv_1'], $rev->reversal_ids);
        self::assertSame('Insufficient balance at the recipient', $rev->failure_message);
    }

    public function testStatements(): void
    {
        $entry = json_decode('{"id":"xfe_1","object":"transfer_entry","type":"reversal","recipient_id":"trcp_1","transfer_id":"xfr_1","payment_id":"pay_1","order_id":"ORDER-1","reversal_id":"xfrv_1","refund_id":"rfd_1","amount":-15000,"currency":"INR","description":"Lamp","livemode":false,"created_at":"2026-12-14T00:01:00.000Z"}', true);
        $total = json_decode('{"id":"trcp_1:INR","object":"transfer_total","recipient_id":"trcp_1","recipient_name":"Seller A","recipient_reference":"seller-a","currency":"INR","transferred":60000,"transfer_count":2,"reversed":15000,"reversal_count":1,"net":45000,"livemode":false}', true);
        $client = $this->client();
        $this->http->queueJson(200, self::oneOf($entry));
        $this->http->queueJson(200, self::oneOf($total));
        $entries = $client->transfers->listEntries(['from' => '2026-12-01T00:00:00Z', 'recipient_id' => 'trcp_1'])->getData();
        self::assertSame(-15000, $entries[0]->amount);
        self::assertSame('rfd_1', $entries[0]->refund_id);
        $totals = $client->transfers->listTotals(['from' => '2026-12-01T00:00:00Z', 'to' => '2027-01-01T00:00:00Z'])->getData();
        self::assertSame(45000, $totals[0]->net);
        self::assertSame('GET', $this->http->requests[0]->getMethod());
        self::assertSame('/v1/transfer_entries', $this->http->requests[0]->getUri()->getPath());
        self::assertSame('/v1/transfer_totals', $this->http->requests[1]->getUri()->getPath());
    }

    public function testRecurringAndPageSplitPlans(): void
    {
        $client = $this->client();
        $split = [['recipient_id' => 'trcp_1', 'percent' => 87.5]];
        $this->http->queueJson(201, ['id' => 'sub_1', 'object' => 'subscription', 'transfers' => $split]);
        $this->http->queueJson(200, ['id' => 'sub_1', 'object' => 'subscription']);
        $this->http->queueJson(201, ['id' => 'pay_1', 'object' => 'payment']);
        $this->http->queueJson(201, ['id' => 'ppage_1', 'object' => 'payment_page', 'transfers' => $split]);
        $this->http->queueJson(200, ['id' => 'ppage_1', 'object' => 'payment_page']);

        self::assertSame(87.5, $client->subscriptions->create(['customer_id' => 'cus_1', 'plan_id' => 'plan_1', 'transfers' => $split])->transfers[0]->percent);
        self::assertNull($client->subscriptions->update('sub_1', ['transfers' => null])->transfers);
        $client->mandates->createExecution('mdt_1', ['amount' => 50000, 'order_id' => 'o', 'transfers' => [['recipient_id' => 'trcp_1', 'amount' => 2000]]]);
        self::assertSame('trcp_1', $client->paymentPages->create(['title' => 'T', 'transfers' => $split])->transfers[0]->recipient_id);
        self::assertNull($client->paymentPages->update('ppage_1', ['transfers' => null])->transfers);

        self::assertSame(['POST /v1/subscriptions', 'PATCH /v1/subscriptions/sub_1', 'POST /v1/mandates/mdt_1/executions',
            'POST /v1/payment_pages', 'PATCH /v1/payment_pages/ppage_1'], $this->lines());
        $plan = '"transfers":[{"recipient_id":"trcp_1","percent":87.5}]';
        self::assertSame('{"customer_id":"cus_1","plan_id":"plan_1",' . $plan . '}', $this->body(0));
        self::assertSame('{"transfers":null}', $this->body(1));
        self::assertSame('{"amount":50000,"order_id":"o","transfers":[{"recipient_id":"trcp_1","amount":2000}]}', $this->body(2));
        self::assertSame('{"title":"T",' . $plan . '}', $this->body(3));
        self::assertSame('{"transfers":null}', $this->body(4));
    }

    public function testSplitPlansOfLinksItemsAndBatchRefunds(): void
    {
        $client = $this->client();
        $item = ['id' => 'ppi_1', 'name' => 'Pot', 'amount' => 100, 'transfers' => [['recipient_id' => 'trcp_1', 'percent' => 87.5]]];
        $this->http->queueJson(200, ['id' => 'plink_1', 'object' => 'payment_link']);
        $this->http->queueJson(200, ['id' => 'ppage_1', 'object' => 'payment_page', 'items' => [$item]]);
        $this->http->queueJson(201, ['id' => 'batch_1', 'object' => 'batch']);

        self::assertNull($client->paymentLinks->update('plink_1', ['transfers' => null])->transfers);
        self::assertSame(87.5, $client->paymentPages->update('ppage_1', ['items' => [$item]])->items[0]->transfers[0]->percent);
        $client->batches->create(['type' => 'refunds', 'rows' => [['payment_id' => 'pay_1', 'reverse_transfers' => true]]]);

        self::assertSame('{"transfers":null}', $this->body(0));
        self::assertSame('{"items":[{"id":"ppi_1","name":"Pot","amount":100,"transfers":[{"recipient_id":"trcp_1","percent":87.5}]}]}', $this->body(1));
        self::assertSame('{"type":"refunds","rows":[{"payment_id":"pay_1","reverse_transfers":true}]}', $this->body(2));
    }
}
