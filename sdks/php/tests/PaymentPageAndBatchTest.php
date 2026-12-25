<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use PayMesh\Exception\InvalidRequestException;
use PayMesh\Webhook;

final class PaymentPageAndBatchTest extends TestCase
{
    private static function page(string $id = 'ppg_1'): array
    {
        return ['id' => $id, 'object' => 'payment_page', 'url' => 'https://pay.example/page/fair', 'slug' => 'fair', 'status' => 'active',
            'title' => 'Fair', 'currency' => 'INR', 'items' => [
                ['id' => 'ppi_1', 'name' => 'Ticket', 'amount_type' => 'fixed', 'amount' => 50000, 'required' => true, 'max_quantity' => 5, 'stock' => 100, 'sold' => 7],
                ['id' => 'ppi_2', 'name' => 'Donation', 'amount_type' => 'customer_choice', 'amount' => 10000, 'required' => false, 'max_quantity' => 1, 'stock' => null, 'sold' => 0],
            ], 'customer_fields' => ['name' => 'required', 'email' => 'required', 'phone' => 'off'],
            'fields' => [['key' => 'size', 'label' => 'Size', 'type' => 'select', 'required' => true, 'options' => ['S', 'M']]],
            'expires_at' => null, 'orders_paid' => 7, 'amount_paid' => 350000, 'livemode' => false];
    }

    private static function order(string $id): array
    {
        return ['id' => $id, 'object' => 'payment_page_order', 'payment_page_id' => 'ppg_1', 'checkout_session_id' => 'cs_1', 'payment_id' => 'pay_1',
            'status' => 'paid', 'amount' => 100000, 'currency' => 'INR',
            'lines' => [['item_id' => 'ppi_1', 'name' => 'Ticket', 'unit_amount' => 50000, 'quantity' => 2, 'amount' => 100000]],
            'customer' => ['name' => 'Asha', 'email' => 'asha@example.com'], 'answers' => [['key' => 'size', 'label' => 'Size', 'value' => 'M']]];
    }

    private static function batch(): array
    {
        return ['id' => 'bat_1', 'object' => 'batch', 'type' => 'refunds', 'status' => 'running', 'total' => 2, 'pending' => 1, 'created' => 0, 'failed' => 1,
            'skipped' => 0, 'livemode' => false, 'completed_at' => null];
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

    public function testPaymentPages(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::page());
        $this->http->queueJson(200, ['qr_code' => '<svg/>'] + self::page());
        $this->http->queueJson(200, self::oneOf(self::page('ppg_2'), true));
        $this->http->queueJson(200, self::oneOf(self::page('ppg_1')));
        $this->http->queueJson(200, self::page());
        $this->http->queueJson(200, self::page());

        $p = $client->paymentPages->create(['title' => 'Fair', 'currency' => 'INR', 'items' => [['name' => 'Ticket', 'amount' => 50000, 'stock' => null]],
            'customer_fields' => ['email' => 'required'], 'fields' => [['key' => 'size', 'label' => 'Size']]]);
        self::assertSame('https://pay.example/page/fair', $p->url);
        self::assertSame(7, $p->items[0]->sold);
        self::assertNull($p->items[1]->stock);
        self::assertSame('off', $p->customer_fields->phone);
        self::assertSame(['S', 'M'], $p->fields[0]->options);
        self::assertSame('<svg/>', $client->paymentPages->retrieve('ppg_1', ['expand' => ['qr_code']])->qr_code);
        $ids = [];
        foreach ($client->paymentPages->list(['status' => 'active'])->autoPagingIterator() as $each) {
            $ids[] = $each->id;
        }
        self::assertSame(['ppg_2', 'ppg_1'], $ids);
        $client->paymentPages->activate('ppg_1');
        $client->paymentPages->deactivate('ppg_1', ['idempotency_key' => 'off-1']);

        self::assertSame([
            'POST /v1/payment_pages',
            'GET /v1/payment_pages/ppg_1?expand%5B%5D=qr_code',
            'GET /v1/payment_pages?status=active',
            'GET /v1/payment_pages?status=active&starting_after=ppg_2',
            'POST /v1/payment_pages/ppg_1/activate',
            'POST /v1/payment_pages/ppg_1/deactivate',
        ], $this->lines());
        self::assertSame('{"title":"Fair","currency":"INR","items":[{"name":"Ticket","amount":50000,"stock":null}],"customer_fields":{"email":"required"},"fields":[{"key":"size","label":"Size"}]}', $this->body(0));
        self::assertTrue($this->http->requests[0]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[1]->hasHeader('Idempotency-Key'));
        self::assertSame('{}', $this->body(4));
        self::assertSame('off-1', $this->http->requests[5]->getHeaderLine('Idempotency-Key'));
    }

    public function testPaymentPageUpdateSendsNullEmptyListsAndEmptyTexts(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, self::page());
        $this->http->queueJson(200, self::page());
        $client->paymentPages->update('ppg_1', ['title' => 'Winter fair']);
        $client->paymentPages->update('ppg_1', ['items' => [['id' => 'ppi_1', 'name' => 'Ticket', 'amount' => 60000, 'stock' => null], ['name' => 'Poster', 'amount' => 100]],
            'fields' => [], 'allowed_methods' => [], 'metadata' => [], 'customer_fields' => [], 'description' => '', 'button_text' => '',
            'success_message' => '', 'theme_color' => '', 'return_url' => '', 'expires_at' => null]);

        self::assertSame(['PATCH /v1/payment_pages/ppg_1', 'PATCH /v1/payment_pages/ppg_1'], $this->lines());
        self::assertSame('{"title":"Winter fair"}', $this->body(0));
        self::assertSame('{"items":[{"id":"ppi_1","name":"Ticket","amount":60000,"stock":null},{"name":"Poster","amount":100}],"fields":[],"allowed_methods":[],"metadata":{},"customer_fields":{},"description":"","button_text":"","success_message":"","theme_color":"","return_url":"","expires_at":null}', $this->body(1));
        self::assertTrue($this->http->requests[1]->hasHeader('Idempotency-Key'));
    }

    public function testPaymentPageOrderRestock(): void
    {
        $client = $this->client();
        $order = self::order('ppo_1');
        $order['lines'][0]['restocked'] = 1;
        $this->http->queueJson(200, $order);
        $this->http->queueJson(200, $order);
        $o = $client->paymentPageOrders->restock('ppo_1', ['lines' => [['item_id' => 'ppi_1', 'quantity' => 1]]]);
        self::assertSame(1, $o->lines[0]->restocked);
        $client->paymentPageOrders->restock('ppo_1');
        self::assertSame(['POST /v1/payment_page_orders/ppo_1/restock', 'POST /v1/payment_page_orders/ppo_1/restock'], $this->lines());
        self::assertSame('{"lines":[{"item_id":"ppi_1","quantity":1}]}', $this->body(0));
        self::assertSame('{}', $this->body(1));
        self::assertTrue($this->http->requests[0]->hasHeader('Idempotency-Key'));
    }

    public function testPaymentPageOrders(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, self::oneOf(self::order('ppo_2'), true));
        $this->http->queueJson(200, self::oneOf(self::order('ppo_1')));
        $this->http->queueJson(200, self::order('ppo_1'));
        $this->http->queueJson(200, ['id' => 'ppo_3', 'object' => 'payment_page_order', 'status' => 'open', 'paid_at' => null]);

        $orders = iterator_to_array($client->paymentPageOrders->list(['payment_page_id' => 'ppg_1', 'payment_id' => 'pay_1', 'status' => 'paid',
            'created' => ['gte' => '2026-12-01T00:00:00.000Z', 'lt' => '2026-12-11T00:00:00.000Z']], ['expand' => ['customer_pii']])->autoPagingIterator(), false);
        self::assertCount(2, $orders);
        self::assertSame('ppo_1', $orders[1]->id);
        self::assertSame(2, $orders[1]->lines[0]->quantity);
        self::assertSame('asha@example.com', $orders[1]->customer->email);
        self::assertSame('M', $orders[1]->answers[0]->value);
        $client->paymentPageOrders->retrieve('ppo_1', ['expand' => ['customer_pii']]);
        self::assertNull($client->paymentPageOrders->retrieve('ppo_3')->answers);

        $filters = 'payment_page_id=ppg_1&payment_id=pay_1&status=paid&created%5Bgte%5D=2026-12-01T00%3A00%3A00.000Z&created%5Blt%5D=2026-12-11T00%3A00%3A00.000Z';
        self::assertSame([
            'GET /v1/payment_page_orders?' . $filters . '&expand%5B%5D=customer_pii',
            'GET /v1/payment_page_orders?' . $filters . '&starting_after=ppo_2&expand%5B%5D=customer_pii',
            'GET /v1/payment_page_orders/ppo_1?expand%5B%5D=customer_pii',
            'GET /v1/payment_page_orders/ppo_3',
        ], $this->lines());
    }

    public function testDiscountCodes(): void
    {
        $client = $this->client();
        $coupon = ['id' => 'cpn_1', 'object' => 'coupon', 'code' => 'FAIR10', 'name' => 'Fair', 'percent_off' => 1000, 'duration' => 'once',
            'times_redeemed' => 0, 'active' => true, 'applies_to' => ['subscriptions', 'payment_pages']];
        $this->http->queueJson(201, $coupon);
        $this->http->queueJson(200, $coupon);
        $this->http->queueJson(201, ['allow_coupons' => true] + self::page());
        $this->http->queueJson(200, ['allow_coupons' => false] + self::page());
        $this->http->queueJson(200, self::page());
        $this->http->queueJson(200, self::discounted());

        $c = $client->coupons->create(['code' => 'fair10', 'name' => 'Fair', 'percent_off' => 1000, 'duration' => 'once',
            'applies_to' => ['subscriptions', 'payment_pages']]);
        self::assertSame(['subscriptions', 'payment_pages'], $c->applies_to);
        $client->coupons->update('cpn_1', ['applies_to' => ['payment_pages']]);
        self::assertTrue($client->paymentPages->create(['title' => 'Fair', 'currency' => 'INR', 'items' => [['name' => 'Ticket', 'amount' => 50000]],
            'allow_coupons' => true])->allow_coupons);
        self::assertFalse($client->paymentPages->update('ppg_1', ['allow_coupons' => false])->allow_coupons);
        $client->paymentPages->update('ppg_1', ['title' => 'Fair']);
        $o = $client->paymentPageOrders->retrieve('ppo_1');
        self::assertSame('cpn_1', $o->discount->coupon_id);
        self::assertSame('FAIR10', $o->discount->code);
        self::assertSame(10000, $o->discount->amount);
        self::assertSame($o->lines[0]->amount, $o->amount + $o->discount->amount);

        self::assertSame([
            'POST /v1/coupons',
            'PATCH /v1/coupons/cpn_1',
            'POST /v1/payment_pages',
            'PATCH /v1/payment_pages/ppg_1',
            'PATCH /v1/payment_pages/ppg_1',
            'GET /v1/payment_page_orders/ppo_1',
        ], $this->lines());
        self::assertSame('{"code":"fair10","name":"Fair","percent_off":1000,"duration":"once","applies_to":["subscriptions","payment_pages"]}', $this->body(0));
        self::assertSame('{"applies_to":["payment_pages"]}', $this->body(1));
        self::assertSame('{"title":"Fair","currency":"INR","items":[{"name":"Ticket","amount":50000}],"allow_coupons":true}', $this->body(2));
        self::assertSame('{"allow_coupons":false}', $this->body(3));
        self::assertSame('{"title":"Fair"}', $this->body(4));

        $payload = json_encode(['id' => 'evt_1', 'object' => 'event', 'type' => 'payment_page_order.paid', 'data' => ['object' => self::discounted()]], JSON_THROW_ON_ERROR);
        $headers = Webhook::generateTestHeaders($payload, 'whsec_x', 1764399600);
        $paid = Webhook::constructEvent($payload, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], 'whsec_x', 300, 1764399600)->getDataObject();
        self::assertSame('FAIR10', $paid->discount->code);
        self::assertSame(90000, $paid->amount);
    }

    private static function discounted(): array
    {
        return ['id' => 'ppo_1', 'object' => 'payment_page_order', 'payment_page_id' => 'ppg_1', 'checkout_session_id' => 'cs_1', 'status' => 'paid',
            'amount' => 90000, 'currency' => 'INR',
            'lines' => [['item_id' => 'ppi_1', 'name' => 'Ticket', 'unit_amount' => 50000, 'quantity' => 2, 'amount' => 100000]],
            'discount' => ['coupon_id' => 'cpn_1', 'code' => 'FAIR10', 'amount' => 10000]];
    }

    public function testBatches(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::batch());
        $this->http->queueJson(201, self::batch());
        $this->http->queueJson(200, self::batch());
        $this->http->queueJson(200, self::oneOf(self::batch()));
        $this->http->queueJson(200, self::oneOf(['id' => 'batr_1', 'object' => 'batch_row', 'row_number' => 1, 'status' => 'created', 'object_id' => 'rfd_1'], true));
        $this->http->queueJson(200, self::oneOf(['id' => 'batr_2', 'object' => 'batch_row', 'row_number' => 2, 'status' => 'failed',
            'error' => ['code' => 'refund_amount_exceeds', 'param' => 'amount', 'message' => 'too much']]));
        $this->http->queueJson(200, ['object' => 'list', 'data' => [], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(200, self::batch());

        $b = $client->batches->create(['type' => 'payment_links', 'name' => 'December', 'rows' => [['amount' => 100, 'currency' => 'INR', 'reference' => 'INV-1']]]);
        self::assertSame('running', $b->status);
        self::assertSame(1, $b->failed);
        $client->batches->create(['type' => 'refunds', 'rows' => [['payment_id' => 'pay_1'], ['order_id' => 'order_2', 'amount' => 500]]], ['idempotency_key' => 'refunds-1']);
        $client->batches->retrieve('bat_1');
        self::assertSame('bat_1', $client->batches->list(['type' => 'refunds', 'status' => 'running'])->getData()[0]->id);
        $rows = iterator_to_array($client->batches->listRows('bat_1')->autoPagingIterator(), false);
        self::assertCount(2, $rows);
        self::assertSame('rfd_1', $rows[0]->object_id);
        self::assertSame('refund_amount_exceeds', $rows[1]->error->code);
        self::assertCount(0, $client->batches->listRows('bat_1', ['status' => 'failed', 'limit' => 100]));
        $client->batches->cancel('bat_1');

        self::assertSame([
            'POST /v1/batches',
            'POST /v1/batches',
            'GET /v1/batches/bat_1',
            'GET /v1/batches?type=refunds&status=running',
            'GET /v1/batches/bat_1/rows',
            'GET /v1/batches/bat_1/rows?starting_after=batr_1',
            'GET /v1/batches/bat_1/rows?status=failed&limit=100',
            'POST /v1/batches/bat_1/cancel',
        ], $this->lines());
        self::assertSame('{"type":"payment_links","name":"December","rows":[{"amount":100,"currency":"INR","reference":"INV-1"}]}', $this->body(0));
        self::assertSame('{"type":"refunds","rows":[{"payment_id":"pay_1"},{"order_id":"order_2","amount":500}]}', $this->body(1));
        self::assertTrue($this->http->requests[0]->hasHeader('Idempotency-Key'));
        self::assertSame('refunds-1', $this->http->requests[1]->getHeaderLine('Idempotency-Key'));
        self::assertSame('{}', $this->body(7));
    }

    public function testABatchWithAMistakeListsItsRows(): void
    {
        $client = $this->client();
        $this->http->queueError(400, 'invalid_request_error', 'invalid_request', ['param' => 'rows[1].amount',
            'details' => ['invalid_rows' => 1, 'rows' => [['row' => 2, 'param' => 'amount', 'message' => 'amount is required']]]]);
        try {
            $client->batches->create(['type' => 'refunds', 'rows' => [['payment_id' => 'pay_1']]]);
            self::fail('expected InvalidRequestException');
        } catch (InvalidRequestException $e) {
            self::assertSame(2, $e->getDetails()['rows'][0]['row']);
        }
    }

    public function testEvents(): void
    {
        foreach (['payment_page_order.paid' => self::order('ppo_1'), 'batch.completed' => self::batch()] as $type => $object) {
            $payload = json_encode(['id' => 'evt_1', 'object' => 'event', 'type' => $type, 'data' => ['object' => $object]], JSON_THROW_ON_ERROR);
            $headers = Webhook::generateTestHeaders($payload, 'whsec_x', 1764399600);
            $event = Webhook::constructEvent($payload, $headers['PayMesh-Signature'], $headers['PayMesh-Timestamp'], 'whsec_x', 300, 1764399600);
            self::assertSame($type, $event->getType());
            self::assertSame($object['id'], $event->getDataObject()->id);
        }
    }
}
