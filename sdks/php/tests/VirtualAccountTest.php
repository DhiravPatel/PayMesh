<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use PayMesh\Webhook;

final class VirtualAccountTest extends TestCase
{
    private static function open(string $id = 'vacc_1'): array
    {
        return ['id' => $id, 'object' => 'virtual_account', 'status' => 'active', 'receivers' => ['bank_account'],
            'bank_account' => ['account_number' => '1112220061746877', 'ifsc' => 'RATN0VAAPIS'], 'currency' => 'INR', 'connection_id' => 'conn_1',
            'provider' => 'sandbox', 'expires_at' => null, 'payments_count' => 2, 'amount_received' => 50000, 'metadata' => [], 'livemode' => false,
            'created_at' => '2026-12-14T00:00:00.000Z', 'updated_at' => '2026-12-14T00:00:00.000Z'];
    }

    private static function closed(): array
    {
        return ['id' => 'vacc_2', 'object' => 'virtual_account', 'status' => 'closed', 'receivers' => ['bank_account', 'vpa'],
            'bank_account' => ['account_number' => '1112220061746877', 'ifsc' => 'RATN0VAAPIS', 'bank_name' => 'RBL Bank', 'beneficiary_name' => 'Acme Traders'],
            'vpa' => 'rpy.payto00000468657501@icici', 'currency' => 'INR', 'name' => 'Acme Traders', 'description' => 'Invoices',
            'reference' => 'ACME-2026', 'customer_id' => 'cus_1', 'connection_id' => 'conn_1', 'provider' => 'razorpay',
            'expires_at' => '2027-01-31T00:00:00.000Z', 'close_reason' => 'idle', 'closed_at' => '2026-12-15T00:00:00.000Z', 'payments_count' => 3,
            'amount_received' => 2600000, 'metadata' => ['region' => 'west'], 'livemode' => true, 'created_at' => '2026-12-14T00:00:00.000Z',
            'updated_at' => '2026-12-15T00:00:00.000Z'];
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

    public function testVirtualAccounts(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::closed());
        $this->http->queueJson(201, self::open());
        $this->http->queueJson(200, ['id' => 'vacc_3', 'object' => 'virtual_account', 'status' => 'failed', 'receivers' => ['vpa'], 'currency' => 'INR',
            'connection_id' => 'conn_1', 'expires_at' => null, 'failure_message' => 'Smart Collect is not enabled', 'payments_count' => 0,
            'amount_received' => 0, 'metadata' => [], 'livemode' => false]);
        $this->http->queueJson(200, self::oneOf(self::open('vacc_4'), true));
        $this->http->queueJson(200, self::oneOf(self::open()));
        $this->http->queueJson(200, self::closed());
        $this->http->queueJson(200, self::open());
        $this->http->queueJson(200, self::open());

        $a = $client->virtualAccounts->create(['receivers' => ['bank_account', 'vpa'], 'currency' => 'INR', 'name' => 'Acme Traders',
            'description' => 'Invoices', 'reference' => 'ACME-2026', 'customer_id' => 'cus_1', 'connection_id' => 'conn_1',
            'expires_at' => '2027-01-31T00:00:00.000Z', 'metadata' => ['region' => 'west']], ['idempotency_key' => 'va-1']);
        foreach (self::closed() as $field => $value) {
            if ($field !== 'metadata' && $field !== 'bank_account') {
                self::assertSame($value, $a->{$field}, $field);
            }
        }
        foreach (self::closed()['bank_account'] as $field => $value) {
            self::assertSame($value, $a->bank_account->{$field}, $field);
        }
        self::assertSame('west', $a->metadata->region);
        $open = $client->virtualAccounts->create();
        self::assertNull($open->expires_at);
        self::assertNull($open->vpa);
        self::assertSame('RATN0VAAPIS', $open->bank_account->ifsc);
        $failed = $client->virtualAccounts->retrieve('vacc_3');
        self::assertSame('Smart Collect is not enabled', $failed->failure_message);
        self::assertNull($failed->bank_account);
        $ids = [];
        foreach ($client->virtualAccounts->list(['status' => 'active', 'customer_id' => 'cus_1', 'reference' => 'ACME-2026', 'limit' => 1])->autoPagingIterator() as $each) {
            $ids[] = $each->id;
        }
        self::assertSame(['vacc_4', 'vacc_1'], $ids);
        self::assertSame('idle', $client->virtualAccounts->close('vacc_2')->close_reason);
        $client->virtualAccounts->testTransfer('vacc_1', ['amount' => 2500000, 'mode' => 'RTGS'], ['idempotency_key' => 'credit-1']);
        $client->virtualAccounts->testTransfer('vacc_1', ['amount' => 100]);

        self::assertSame([
            'POST /v1/virtual_accounts',
            'POST /v1/virtual_accounts',
            'GET /v1/virtual_accounts/vacc_3',
            'GET /v1/virtual_accounts?status=active&customer_id=cus_1&reference=ACME-2026&limit=1',
            'GET /v1/virtual_accounts?status=active&customer_id=cus_1&reference=ACME-2026&limit=1&starting_after=vacc_4',
            'POST /v1/virtual_accounts/vacc_2/close',
            'POST /v1/virtual_accounts/vacc_1/test_transfer',
            'POST /v1/virtual_accounts/vacc_1/test_transfer',
        ], $this->lines());
        self::assertSame('{"receivers":["bank_account","vpa"],"currency":"INR","name":"Acme Traders","description":"Invoices","reference":"ACME-2026",'
            . '"customer_id":"cus_1","connection_id":"conn_1","expires_at":"2027-01-31T00:00:00.000Z","metadata":{"region":"west"}}', $this->body(0));
        self::assertSame('va-1', $this->http->requests[0]->getHeaderLine('Idempotency-Key'));
        self::assertSame('{}', $this->body(1));
        self::assertTrue($this->http->requests[1]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[2]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[3]->hasHeader('Idempotency-Key'));
        self::assertSame('{}', $this->body(5));
        self::assertTrue($this->http->requests[5]->hasHeader('Idempotency-Key'));
        self::assertSame('{"amount":2500000,"mode":"RTGS"}', $this->body(6));
        self::assertSame('credit-1', $this->http->requests[6]->getHeaderLine('Idempotency-Key'));
        self::assertSame('{"amount":100}', $this->body(7));
        self::assertTrue($this->http->requests[7]->hasHeader('Idempotency-Key'));
    }

    public function testCreditsOfAnAccount(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, self::oneOf(['id' => 'pay_1', 'object' => 'payment', 'order_id' => 'ACME-2026/pay_x', 'amount' => 2500000,
            'currency' => 'INR', 'status' => 'succeeded', 'virtual_account_id' => 'vacc_1', 'payment_method' => ['type' => 'bank_transfer',
                'details' => ['bank_transfer' => ['mode' => 'IMPS', 'payer_account_last4' => '1234', 'payer_ifsc' => 'HDFC0000001'],
                    'transfer_mode' => 'IMPS', 'payer_account_last4' => '1234', 'payer_ifsc' => 'HDFC0000001']]]));
        $p = $client->payments->list(['virtual_account_id' => 'vacc_1'])->getData()[0];
        self::assertSame('vacc_1', $p->virtual_account_id);
        self::assertSame(['GET /v1/payments?virtual_account_id=vacc_1'], $this->lines());
        $details = $p->payment_method->details;
        self::assertSame('IMPS', $details->bank_transfer->mode);
        self::assertSame('1234', $details->bank_transfer->payer_account_last4);
        self::assertSame('HDFC0000001', $details->bank_transfer->payer_ifsc);
        self::assertSame(['IMPS', '1234', 'HDFC0000001'], [$details->transfer_mode, $details->payer_account_last4, $details->payer_ifsc]);
    }

    public function testEvents(): void
    {
        foreach (['virtual_account.created' => self::open(), 'virtual_account.closed' => self::closed()] as $type => $object) {
            $payload = json_encode(['id' => 'evt_1', 'object' => 'event', 'type' => $type, 'data' => ['object' => $object]], JSON_THROW_ON_ERROR);
            $headers = Webhook::generateTestHeaders($payload, 'whsec_x', 1764399600);
            $event = Webhook::constructEvent($payload, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], 'whsec_x', 300, 1764399600);
            self::assertSame($type, $event->getType());
            self::assertSame($object['id'], $event->getDataObject()->id);
            self::assertSame($object['bank_account']['ifsc'], $event->getDataObject()->bank_account->ifsc);
        }
    }
}
