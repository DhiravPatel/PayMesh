<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use PayMesh\Client;
use PayMesh\Exception\ApiException;
use PayMesh\Exception\AuthenticationException;
use PayMesh\Exception\ConnectionException;
use PayMesh\Exception\IdempotencyException;
use PayMesh\Exception\InvalidRequestException;
use PayMesh\Exception\PayMeshException;
use PayMesh\Exception\PaymentException;
use PayMesh\Exception\PermissionException;
use PayMesh\Exception\RateLimitException;
use PayMesh\HttpClient\ApiRequestor;
use PHPUnit\Framework\Attributes\DataProvider;
use Psr\Http\Client\ClientInterface;
use Psr\Http\Message\RequestInterface;
use Psr\Http\Message\ResponseInterface;

final class ClientTest extends TestCase
{
    private const UUID_V4 = '/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/';

    public function testCreatePaymentSendsHeadersAndJsonBody(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::payment(), ['PayMesh-Idempotent-Replayed' => 'true']);

        $payment = $client->payments->create([
            'amount' => 250000,
            'currency' => 'INR',
            'order_id' => 'order_12345',
            'payment_method' => ['type' => 'upi', 'upi' => ['flow' => 'intent']],
            'return_url' => 'https://merchant.example/payment-result',
        ]);

        self::assertSame('requires_customer_action', $payment->status);
        self::assertSame('upi_intent', $payment->next_action->type);
        self::assertSame('upi://pay?pa=x', $payment['next_action']['upi_intent']['intent_url']);
        self::assertTrue($payment->getLastResponse()->idempotentReplayed());
        self::assertSame('req_hdr', $payment->getLastResponse()->requestId());

        $req = $this->http->requests[0];
        self::assertSame('POST', $req->getMethod());
        self::assertSame('https://paymesh.test/v1/payments', (string) $req->getUri());
        self::assertSame('Bearer sk_test_123', $req->getHeaderLine('Authorization'));
        self::assertSame('2026-12-01', $req->getHeaderLine('PayMesh-Version'));
        self::assertSame('php/' . Client::VERSION, $req->getHeaderLine('PayMesh-Client'));
        self::assertSame('paymesh-php/' . Client::VERSION, $req->getHeaderLine('User-Agent'));
        // No telemetry (spec 13.1 #8): only these headers leave the SDK.
        $sent = array_map('strtolower', array_keys($req->getHeaders()));
        $allowed = ['host', 'authorization', 'accept', 'paymesh-version', 'user-agent', 'paymesh-client', 'idempotency-key', 'content-type'];
        self::assertSame([], array_values(array_diff($sent, $allowed)));
        self::assertFalse($req->hasHeader('PayMesh-Tenant'));
        self::assertSame('application/json', $req->getHeaderLine('Content-Type'));
        self::assertMatchesRegularExpression(self::UUID_V4, $req->getHeaderLine('Idempotency-Key'));
        $body = json_decode((string) $req->getBody(), true);
        self::assertSame('order_12345', $body['order_id']);
        self::assertSame(['type' => 'upi', 'upi' => ['flow' => 'intent']], $body['payment_method']);
    }

    public function testCallerSuppliedIdempotencyKeyAndVersionOverride(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::payment());
        $client->payments->create(['amount' => 1], ['idempotency_key' => 'order_12345-attempt-1', 'api_version' => '2027-01-01']);
        self::assertSame('order_12345-attempt-1', $this->http->requests[0]->getHeaderLine('Idempotency-Key'));
        self::assertSame('2027-01-01', $this->http->requests[0]->getHeaderLine('PayMesh-Version'));
    }

    public function testGetRequestsHaveNoIdempotencyKeyAndEncodeExpandAndFilters(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, self::payment());
        $this->http->queueJson(200, ['object' => 'list', 'data' => [], 'has_more' => false, 'next_cursor' => null]);

        $client->payments->retrieve('pay_01/x', ['expand' => ['attempts', 'refunds']]);
        $client->payments->list(['status' => 'succeeded', 'created' => ['gte' => '2026-12-01T00:00:00Z'], 'outcome_uncertain' => false, 'limit' => 50]);

        $r0 = $this->http->requests[0];
        self::assertFalse($r0->hasHeader('Idempotency-Key'));
        self::assertSame('https://paymesh.test/v1/payments/pay_01%2Fx?expand%5B%5D=attempts&expand%5B%5D=refunds', (string) $r0->getUri());
        self::assertSame(
            'status=succeeded&created%5Bgte%5D=2026-12-01T00%3A00%3A00Z&outcome_uncertain=false&limit=50',
            $this->http->requests[1]->getUri()->getQuery(),
        );
        self::assertSame('', (string) $r0->getBody());
    }

    public function testRetriesOn503WithSameIdempotencyKey(): void
    {
        $client = $this->client();
        $this->http->queueError(503, 'api_error', 'service_unavailable');
        $this->http->queueJson(201, self::payment());

        $client->refunds->create(['payment_id' => 'pay_01']);

        self::assertCount(2, $this->http->requests);
        $k0 = $this->http->requests[0]->getHeaderLine('Idempotency-Key');
        self::assertMatchesRegularExpression(self::UUID_V4, $k0);
        self::assertSame($k0, $this->http->requests[1]->getHeaderLine('Idempotency-Key'));
        self::assertCount(1, $this->sleeps);
        // full jitter: [0, 0.5 s) before the first retry (exact formula: testBackoff…)
        self::assertGreaterThanOrEqual(0.0, $this->sleeps[0]);
        self::assertLessThan(0.5, $this->sleeps[0]);
    }

    public function testRetriesOnNetworkErrorWithSameIdempotencyKey(): void
    {
        $client = $this->client();
        $this->http->queueNetworkError();
        $this->http->queueNetworkError();
        $this->http->queueJson(201, self::payment());

        $client->payments->create(['amount' => 1]);

        self::assertCount(3, $this->http->requests);
        $keys = array_map(fn ($r) => $r->getHeaderLine('Idempotency-Key'), $this->http->requests);
        self::assertCount(1, array_unique($keys));
        self::assertCount(2, $this->sleeps);
        self::assertLessThan(0.5, $this->sleeps[0]);
        self::assertGreaterThanOrEqual(0.0, $this->sleeps[1]);
        self::assertLessThan(1.0, $this->sleeps[1]);
    }

    public function testEachCallGetsItsOwnKey(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::payment());
        $this->http->queueJson(201, self::payment());
        $client->payments->create(['amount' => 1]);
        $client->payments->create(['amount' => 1]);
        self::assertNotSame($this->http->requests[0]->getHeaderLine('Idempotency-Key'), $this->http->requests[1]->getHeaderLine('Idempotency-Key'));
    }

    public function testGivesUpAfterTwoRetries(): void
    {
        $client = $this->client();
        $this->http->queueNetworkError()->queueNetworkError()->queueNetworkError();
        try {
            $client->payments->create(['amount' => 1]);
            self::fail('expected ConnectionException');
        } catch (ConnectionException $e) {
            self::assertTrue($e->isRetryable());
            self::assertSame('connection_error', $e->getErrorCode());
        }
        self::assertCount(3, $this->http->requests);
    }

    public function testFiveHundredsExhaustRetriesIntoApiException(): void
    {
        $client = $this->client();
        for ($i = 0; $i < 3; $i++) {
            $this->http->queueError(500, 'api_error', 'internal_error', ['request_id' => 'req_body', 'retryable' => true]);
        }
        try {
            $client->payments->capture('pay_01');
            self::fail('expected ApiException');
        } catch (ApiException $e) {
            self::assertSame('internal_error', $e->getErrorCode());
            self::assertSame('req_body', $e->getRequestId());
            self::assertSame(500, $e->getHttpStatus());
            self::assertTrue($e->isRetryable());
        }
        self::assertCount(3, $this->http->requests);
    }

    public function testDoesNotRetryValidationErrors(): void
    {
        $client = $this->client();
        $this->http->queueError(400, 'invalid_request_error', 'amount_invalid', [
            'param' => 'amount',
            'request_id' => 'req_01',
            'retryable' => false,
            'doc_url' => 'https://docs.paymesh.example/errors#amount_invalid',
        ]);
        try {
            $client->payments->create(['amount' => -1]);
            self::fail('expected InvalidRequestException');
        } catch (InvalidRequestException $e) {
            self::assertSame('amount_invalid', $e->getErrorCode());
            self::assertSame('amount', $e->getParam());
            self::assertSame('req_01', $e->getRequestId());
            self::assertFalse($e->isRetryable());
            self::assertSame('invalid_request_error', $e->getErrorType());
            self::assertSame('https://docs.paymesh.example/errors#amount_invalid', $e->getDocUrl());
            self::assertSame('msg amount_invalid', $e->getMessage());
        }
        self::assertCount(1, $this->http->requests);
        self::assertSame([], $this->sleeps);
    }

    public function testHonoursRetryAfterOn429(): void
    {
        $client = $this->client();
        $this->http->queueError(429, 'rate_limit_error', 'rate_limited', [], ['Retry-After' => '3']);
        $this->http->queueJson(200, self::payment());
        $client->payments->retrieve('pay_01');
        self::assertSame([3.0], $this->sleeps);
        self::assertCount(2, $this->http->requests);
    }

    public function testRetriesIdempotencyInProgressConflict(): void
    {
        $client = $this->client();
        $this->http->queueError(409, 'invalid_request_error', 'idempotency_request_in_progress', [], ['Retry-After' => '1']);
        $this->http->queueJson(201, self::payment());
        $client->payments->create(['amount' => 1], ['idempotency_key' => 'k1']);
        self::assertSame([1.0], $this->sleeps);
        self::assertSame('k1', $this->http->requests[1]->getHeaderLine('Idempotency-Key'));
    }

    public function testDoesNotRetryOtherConflicts(): void
    {
        $client = $this->client();
        $this->http->queueError(409, 'invalid_request_error', 'state_transition_invalid');
        $this->expectException(InvalidRequestException::class);
        try {
            $client->payments->capture('pay_01');
        } finally {
            self::assertCount(1, $this->http->requests);
        }
    }

    /** @return iterable<string, array{int, string, string, class-string}> */
    public static function errorMapping(): iterable
    {
        yield 'auth' => [401, 'authentication_error', 'authentication_failed', AuthenticationException::class];
        yield 'permission' => [403, 'permission_error', 'permission_denied', PermissionException::class];
        yield 'reauth' => [403, 'permission_error', 'reauthentication_required', PermissionException::class];
        yield 'missing' => [404, 'invalid_request_error', 'resource_missing', InvalidRequestException::class];
        yield 'reused' => [422, 'invalid_request_error', 'idempotency_key_reused', IdempotencyException::class];
        yield 'required' => [400, 'invalid_request_error', 'idempotency_key_required', IdempotencyException::class];
        yield 'routing' => [422, 'invalid_request_error', 'routing_no_eligible_provider', InvalidRequestException::class];
        yield 'risk' => [402, 'payment_error', 'risk_blocked', PaymentException::class];
    }

    #[\PHPUnit\Framework\Attributes\DataProvider('errorMapping')]
    public function testErrorMapping(int $status, string $type, string $code, string $class): void
    {
        $client = $this->client(['max_retries' => 0]);
        $this->http->queueError($status, $type, $code, ['details' => ['exclusions' => []]]);
        try {
            $client->payments->create(['amount' => 1]);
            self::fail('expected exception');
        } catch (\PayMesh\Exception\PayMeshException $e) {
            self::assertInstanceOf($class, $e);
            self::assertSame((new \ReflectionClass($class))->getShortName(), (new \ReflectionClass($e))->getShortName());
            self::assertSame($code, $e->getErrorCode());
            self::assertSame($status, $e->getHttpStatus());
            self::assertSame('req_hdr', $e->getRequestId()); // falls back to the header
            self::assertSame(['exclusions' => []], $e->getDetails());
        }
    }

    public function testRateLimitExceptionAfterRetries(): void
    {
        $client = $this->client();
        for ($i = 0; $i < 3; $i++) {
            $this->http->queueError(429, 'rate_limit_error', 'rate_limited');
        }
        $this->expectException(RateLimitException::class);
        $client->events->list();
    }

    public function testAutoPaginationFollowsNextCursor(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, ['object' => 'list', 'data' => [['id' => 'pay_3'], ['id' => 'pay_2']], 'has_more' => true, 'next_cursor' => 'pay_2']);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [['id' => 'pay_1']], 'has_more' => false, 'next_cursor' => null]);

        $page = $client->payments->list(['limit' => 2, 'status' => 'succeeded']);
        self::assertCount(2, $page);
        self::assertTrue($page->hasMore());
        $ids = [];
        foreach ($page->autoPagingIterator() as $p) {
            $ids[] = $p->id;
        }
        self::assertSame(['pay_3', 'pay_2', 'pay_1'], $ids);
        self::assertSame('limit=2&status=succeeded&starting_after=pay_2', $this->http->requests[1]->getUri()->getQuery());
    }

    public function testInvoicesCreateListAndCreditNote(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, ['id' => 'inv_1', 'object' => 'invoice', 'status' => 'issued', 'taxes' => [['name' => 'IGST', 'rate' => '18', 'amount' => 18000]]]);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [['id' => 'inv_2']], 'has_more' => true, 'next_cursor' => 'inv_2']);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [['id' => 'inv_3']], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(201, ['id' => 'inv_4', 'kind' => 'credit_note']);
        $this->http->queueJson(200, ['id' => 'inv_1']);

        $invoice = $client->invoices->create('pay_01');
        self::assertSame(18000, $invoice->taxes[0]->amount);
        $ids = [];
        foreach ($client->invoices->list(['kind' => 'credit_note', 'invoice_id' => 'inv_1'])->autoPagingIterator() as $i) {
            $ids[] = $i->id;
        }
        self::assertSame(['inv_2', 'inv_3'], $ids);
        self::assertSame('credit_note', $client->invoices->createCreditNote('inv_1', ['amount' => 500, 'reason' => 'Discount'])->kind);
        $client->invoices->retrieve('inv_1', ['expand' => ['customer_pii']]);

        $r = $this->http->requests;
        self::assertSame('POST /v1/payments/pay_01/invoice', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('{}', (string) $r[0]->getBody());
        self::assertSame('kind=credit_note&invoice_id=inv_1&starting_after=inv_2', $r[2]->getUri()->getQuery());
        self::assertSame('/v1/invoices/inv_1/credit_notes', $r[3]->getUri()->getPath());
        self::assertSame('{"amount":500,"reason":"Discount"}', (string) $r[3]->getBody());
        self::assertSame('expand%5B%5D=customer_pii', $r[4]->getUri()->getQuery());
    }

    public function testSubscriptionProration(): void
    {
        $client = $this->client();
        $lines = [['description' => 'Unused time on Gold', 'amount' => -24145], ['description' => 'Remaining time on Platinum', 'amount' => 38710]];
        $this->http->queueJson(200, ['object' => 'plan_change_preview', 'plan_id' => 'plan_2', 'proration' => $lines, 'proration_amount' => 14565, 'next_payment_amount' => 94565, 'currency' => 'INR']);
        $this->http->queueJson(200, ['id' => 'sub_1', 'object' => 'subscription', 'pending_amount' => 14565, 'pending_lines' => $lines]);

        $p = $client->subscriptions->previewPlanChange('sub_1', 'plan_2');
        self::assertSame(-24145, $p->proration[0]->amount);
        self::assertSame(94565, $p->next_payment_amount);
        $s = $client->subscriptions->update('sub_1', ['plan_id' => 'plan_2', 'proration' => 'next_payment']);
        self::assertSame(14565, $s->pending_amount);
        self::assertSame('Remaining time on Platinum', $s->pending_lines[1]->description);

        $r = $this->http->requests;
        self::assertSame('GET /v1/subscriptions/sub_1/plan_change_preview', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('plan_id=plan_2', $r[0]->getUri()->getQuery());
        self::assertSame('{"plan_id":"plan_2","proration":"next_payment"}', (string) $r[1]->getBody());
    }

    public function testCoupons(): void
    {
        $client = $this->client();
        $coupon = ['id' => 'cpn_1', 'object' => 'coupon', 'code' => 'WELCOME10', 'name' => 'Welcome', 'percent_off' => 1000, 'duration' => 'once', 'times_redeemed' => 0, 'active' => true];
        $this->http->queueJson(201, $coupon);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [$coupon], 'has_more' => true, 'next_cursor' => 'cpn_1']);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [['id' => 'cpn_2', 'amount_off' => 5000, 'currency' => 'INR']], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(200, $coupon);
        $this->http->queueJson(200, ['id' => 'sub_1', 'object' => 'subscription', 'coupon_id' => 'cpn_1', 'coupon_periods_left' => 1]);
        $this->http->queueJson(200, ['id' => 'sub_1', 'object' => 'subscription']);

        self::assertSame(1000, $client->coupons->create(['code' => 'welcome10', 'name' => 'Welcome', 'percent_off' => 1000, 'duration' => 'once'])->percent_off);
        $ids = [];
        foreach ($client->coupons->list(['active' => true])->autoPagingIterator() as $c) {
            $ids[] = $c->id;
        }
        self::assertSame(['cpn_1', 'cpn_2'], $ids);
        $client->coupons->update('cpn_1', ['active' => false]);
        $s = $client->subscriptions->create(['customer_id' => 'cus_1', 'plan_id' => 'plan_1', 'mandate_id' => 'mdt_1', 'coupon' => 'WELCOME10']);
        self::assertSame('cpn_1', $s->coupon_id);
        self::assertSame(1, $s->coupon_periods_left);
        $client->subscriptions->update('sub_1', ['coupon' => null]);

        $r = $this->http->requests;
        self::assertSame('POST /v1/coupons', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('{"code":"welcome10","name":"Welcome","percent_off":1000,"duration":"once"}', (string) $r[0]->getBody());
        self::assertSame('GET /v1/coupons', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
        self::assertSame('active=true&starting_after=cpn_1', $r[2]->getUri()->getQuery());
        self::assertSame('PATCH /v1/coupons/cpn_1', $r[3]->getMethod() . ' ' . $r[3]->getUri()->getPath());
        self::assertSame('{"active":false}', (string) $r[3]->getBody());
        self::assertSame('{"customer_id":"cus_1","plan_id":"plan_1","mandate_id":"mdt_1","coupon":"WELCOME10"}', (string) $r[4]->getBody());
        self::assertSame('{"coupon":null}', (string) $r[5]->getBody());
    }

    public function testPaymentLinkFeatures(): void
    {
        $client = $this->client();
        $link = ['id' => 'plink_1', 'object' => 'payment_link', 'amount' => 100000, 'currency' => 'INR', 'status' => 'active', 'reference' => 'INV-42',
            'accept_partial' => true, 'min_partial_amount' => 10000, 'amount_paid' => 40000, 'amount_due' => 60000, 'reminder_days' => [3, 7],
            'remind_before_expiry' => true, 'next_reminder_at' => '2026-12-13T00:00:00.000Z', 'reminders_sent' => 0];
        $this->http->queueJson(201, $link);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [$link], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(200, $link);
        $this->http->queueJson(200, $link);
        $this->http->queueJson(200, $link);

        $l = $client->paymentLinks->create(['amount' => 100000, 'currency' => 'INR', 'expires_at' => '2027-01-10T00:00:00.000Z',
            'customer_notify' => ['email' => 'a@example.com'], 'reference' => 'INV-42', 'accept_partial' => true, 'min_partial_amount' => 10000,
            'reminder_days' => [3, 7], 'remind_before_expiry' => true]);
        self::assertSame(60000, $l->amount_due);
        self::assertSame([3, 7], $l->reminder_days);
        $client->paymentLinks->list(['status' => 'active', 'reference' => 'INV-42', 'accept_partial' => true, 'created' => ['gte' => '2026-12-01T00:00:00.000Z', 'lt' => '2027-01-01T00:00:00.000Z']]);
        $client->paymentLinks->update('plink_1', ['description' => 'Rent', 'reference' => 'INV-43', 'reminder_days' => [5], 'remind_before_expiry' => false]);
        $client->paymentLinks->update('plink_1', ['expires_at' => null, 'max_uses' => null, 'customer_notify' => null, 'reference' => null,
            'min_partial_amount' => null, 'reminder_days' => null]);
        self::assertSame('active', $client->paymentLinks->activate('plink_1')->status);

        $r = $this->http->requests;
        self::assertCount(5, $r);
        self::assertSame('POST /v1/payment_links', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('{"amount":100000,"currency":"INR","expires_at":"2027-01-10T00:00:00.000Z","customer_notify":{"email":"a@example.com"},"reference":"INV-42","accept_partial":true,"min_partial_amount":10000,"reminder_days":[3,7],"remind_before_expiry":true}', (string) $r[0]->getBody());
        self::assertSame('GET /v1/payment_links', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
        self::assertSame('status=active&reference=INV-42&accept_partial=true&created%5Bgte%5D=2026-12-01T00%3A00%3A00.000Z&created%5Blt%5D=2027-01-01T00%3A00%3A00.000Z', $r[1]->getUri()->getQuery());
        self::assertSame('PATCH /v1/payment_links/plink_1', $r[2]->getMethod() . ' ' . $r[2]->getUri()->getPath());
        self::assertSame('{"description":"Rent","reference":"INV-43","reminder_days":[5],"remind_before_expiry":false}', (string) $r[2]->getBody());
        self::assertSame('PATCH /v1/payment_links/plink_1', $r[3]->getMethod() . ' ' . $r[3]->getUri()->getPath());
        self::assertSame('{"expires_at":null,"max_uses":null,"customer_notify":null,"reference":null,"min_partial_amount":null,"reminder_days":null}', (string) $r[3]->getBody());
        self::assertSame('POST /v1/payment_links/plink_1/activate', $r[4]->getMethod() . ' ' . $r[4]->getUri()->getPath());
        self::assertSame('{}', (string) $r[4]->getBody());
    }

    public function testPaymentLinkCustomerChoice(): void
    {
        $client = $this->client();
        $link = ['id' => 'plink_2', 'object' => 'payment_link', 'amount' => 50000, 'currency' => 'INR', 'status' => 'active', 'accept_partial' => false,
            'amount_paid' => 0, 'amount_type' => 'customer_choice', 'min_amount' => 10000, 'max_amount' => 500000, 'presets' => [25000, 50000, 100000]];
        $this->http->queueJson(201, $link);
        $this->http->queueJson(200, $link);
        $this->http->queueJson(200, ['id' => 'plink_2', 'object' => 'payment_link', 'amount_type' => 'customer_choice']);

        $l = $client->paymentLinks->create(['amount' => 50000, 'currency' => 'INR', 'max_uses' => 100, 'amount_type' => 'customer_choice',
            'min_amount' => 10000, 'max_amount' => 500000, 'presets' => [100000, 25000, 50000]]);
        self::assertSame('customer_choice', $l->amount_type);
        self::assertSame(10000, $l->min_amount);
        self::assertSame(500000, $l->max_amount);
        self::assertSame([25000, 50000, 100000], $l->presets);
        $client->paymentLinks->update('plink_2', ['min_amount' => 20000, 'max_amount' => 400000, 'presets' => [30000]]);
        $cleared = $client->paymentLinks->update('plink_2', ['min_amount' => null, 'max_amount' => null, 'presets' => null]);
        self::assertNull($cleared->presets);

        $r = $this->http->requests;
        self::assertCount(3, $r);
        self::assertSame('{"amount":50000,"currency":"INR","max_uses":100,"amount_type":"customer_choice","min_amount":10000,"max_amount":500000,"presets":[100000,25000,50000]}', (string) $r[0]->getBody());
        self::assertSame('PATCH /v1/payment_links/plink_2', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
        self::assertSame('{"min_amount":20000,"max_amount":400000,"presets":[30000]}', (string) $r[1]->getBody());
        self::assertSame('{"min_amount":null,"max_amount":null,"presets":null}', (string) $r[2]->getBody());
    }

    public function testDisputeDefenseReasons(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, ['id' => 'dsp_1', 'object' => 'dispute', 'evidence' => ['file_ids' => ['file_1'], 'evidence' => [], 'defense_reason' => 'SupplyDefenseMaterial', 'document_types' => ['file_1' => 'DefenseMaterial']], 'answer' => ['evidence' => true, 'accept' => true, 'file_types' => [], 'one_file_per_type' => false, 'file_required' => true, 'max_text' => 0, 'max_file_bytes' => 2000000, 'defense_reasons' => true, 'no_text' => true, 'content_types' => ['application/pdf', 'image/jpeg', 'image/tiff']]]);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [
            ['object' => 'defense_reason', 'code' => 'SupplyDefenseMaterial', 'satisfied' => false, 'documents' => [['code' => 'GoodsOrServicesProvided', 'requirement' => 'required', 'available' => true], ['code' => 'DefenseMaterial', 'requirement' => 'one_or_more']]],
            ['object' => 'defense_reason', 'code' => 'WithdrawalOfTheDispute', 'satisfied' => true, 'documents' => []],
        ], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(200, ['id' => 'dsp_1', 'object' => 'dispute']);
        $this->http->queueJson(200, ['id' => 'rr_1', 'object' => 'reconciliation_run', 'origin' => 'provider_report']);

        $d = $client->disputes->retrieve('dsp_1');
        self::assertTrue($d->answer->defense_reasons);
        self::assertTrue($d->answer->no_text);
        self::assertSame(['application/pdf', 'image/jpeg', 'image/tiff'], $d->answer->content_types);
        self::assertSame('SupplyDefenseMaterial', $d->evidence->defense_reason);
        self::assertSame('DefenseMaterial', $d->evidence->document_types->file_1);
        $reasons = $client->disputes->listDefenseReasons('dsp_1');
        $codes = [];
        foreach ($reasons->autoPagingIterator() as $r) {
            $codes[] = $r->code;
        }
        self::assertSame(['SupplyDefenseMaterial', 'WithdrawalOfTheDispute'], $codes);
        self::assertSame('required', $reasons->data[0]->documents[0]->requirement);
        self::assertTrue($reasons->data[0]->documents[0]->available);
        self::assertTrue($reasons->data[1]->satisfied);
        $client->disputes->submitEvidence('dsp_1', ['file_ids' => ['file_1'], 'defense_reason' => 'SupplyDefenseMaterial', 'document_types' => ['file_1' => 'DefenseMaterial']]);
        self::assertSame('provider_report', $client->admin->reconciliation->retrieveRun('rr_1')->origin);

        $r = $this->http->requests;
        self::assertSame('GET /v1/disputes/dsp_1/defense_reasons', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
        self::assertSame('POST /v1/disputes/dsp_1/evidence', $r[2]->getMethod() . ' ' . $r[2]->getUri()->getPath());
        self::assertSame('{"file_ids":["file_1"],"defense_reason":"SupplyDefenseMaterial","document_types":{"file_1":"DefenseMaterial"}}', (string) $r[2]->getBody());
    }

    public function testSubscriptionMetricsAndMrrMovements(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, [
            'object' => 'subscription_metrics', 'currency' => 'INR', 'timezone' => 'Asia/Kolkata', 'interval' => 'month',
            'from' => '2026-10-31T18:30:00Z', 'to' => '2026-12-31T18:30:00Z',
            'current' => ['mrr' => 150000, 'arr' => 1800000, 'subscriptions' => 3, 'customers' => 2, 'arpu' => 75000],
            'periods' => [
                ['start' => '2026-10-31T18:30:00Z', 'end' => '2026-11-30T18:30:00Z', 'mrr_start' => 0, 'mrr_end' => 200000, 'new' => 200000,
                    'expansion' => 0, 'reactivation' => 0, 'contraction' => 0, 'churn' => 0, 'net_new' => 200000, 'subscriptions_start' => 0,
                    'subscriptions_end' => 4, 'new_subscriptions' => 4, 'churned_subscriptions' => 0, 'subscription_churn_rate' => null,
                    'revenue_churn_rate' => null],
                ['start' => '2026-11-30T18:30:00Z', 'end' => '2026-12-31T18:30:00Z', 'mrr_start' => 200000, 'mrr_end' => 150000, 'new' => 0,
                    'expansion' => 10000, 'reactivation' => 0, 'contraction' => -10000, 'churn' => -50000, 'net_new' => -50000,
                    'subscriptions_start' => 4, 'subscriptions_end' => 3, 'new_subscriptions' => 0, 'churned_subscriptions' => 1,
                    'subscription_churn_rate' => 0.25, 'revenue_churn_rate' => 0.3],
            ],
        ]);
        $movement = ['id' => 'mrrm_2', 'object' => 'mrr_movement', 'subscription_id' => 'sub_1', 'customer_id' => 'cus_1', 'plan_id' => 'plan_1',
            'currency' => 'INR', 'kind' => 'churn', 'mrr_delta' => -50000, 'mrr_after' => 0, 'subscriber_delta' => -1, 'status' => 'cancelled',
            'occurred_at' => '2026-12-05T10:00:00Z', 'livemode' => false];
        $this->http->queueJson(200, ['object' => 'list', 'data' => [$movement], 'has_more' => true, 'next_cursor' => 'mrrm_2']);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [['id' => 'mrrm_1', 'object' => 'mrr_movement', 'kind' => 'churn', 'mrr_delta' => -100]], 'has_more' => false, 'next_cursor' => null]);

        $m = $client->admin->analytics->subscriptionMetrics(['interval' => 'month', 'currency' => 'INR', 'from' => '2026-11-01T00:00:00Z', 'to' => '2026-12-31T00:00:00Z']);
        self::assertSame('subscription_metrics', $m->object);
        self::assertSame('Asia/Kolkata', $m->timezone);
        self::assertSame(150000, $m->current->mrr);
        self::assertSame(1800000, $m->current->arr);
        self::assertSame(75000, $m->current->arpu);
        self::assertNull($m->periods[0]->subscription_churn_rate);
        self::assertNull($m->periods[0]->revenue_churn_rate);
        self::assertSame(200000, $m->periods[0]->new);
        self::assertSame(-50000, $m->periods[1]->churn);
        self::assertSame(-10000, $m->periods[1]->contraction);
        self::assertSame(-50000, $m->periods[1]->net_new);
        self::assertSame(0.25, $m->periods[1]->subscription_churn_rate);
        self::assertSame(0.3, $m->periods[1]->revenue_churn_rate);

        $page = $client->admin->analytics->listMrrMovements(['limit' => 1, 'kind' => 'churn', 'subscription_id' => 'sub_1']);
        self::assertSame(-50000, $page->data[0]->mrr_delta);
        self::assertSame(-1, $page->data[0]->subscriber_delta);
        $ids = [];
        foreach ($page->autoPagingIterator() as $mv) {
            $ids[] = $mv->id;
        }
        self::assertSame(['mrrm_2', 'mrrm_1'], $ids);

        $r = $this->http->requests;
        self::assertSame('GET /v1/admin/analytics/subscriptions', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('interval=month&currency=INR&from=2026-11-01T00%3A00%3A00Z&to=2026-12-31T00%3A00%3A00Z', $r[0]->getUri()->getQuery());
        self::assertSame('GET /v1/admin/analytics/subscriptions/movements', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
        self::assertSame('limit=1&kind=churn&subscription_id=sub_1', $r[1]->getUri()->getQuery());
        self::assertSame('limit=1&kind=churn&subscription_id=sub_1&starting_after=mrrm_2', $r[2]->getUri()->getQuery());
    }

    public function testBusinessAnalytics(): void
    {
        $client = $this->client();
        $kpis = ['payments' => 10, 'succeeded' => 8, 'failed' => 2, 'success_rate' => 0.8, 'gross_volume' => 800000, 'average_order_value' => 100000,
            'refunds' => 1, 'refunded_amount' => 50000, 'refund_rate' => 0.0625, 'disputes' => 1, 'disputed_amount' => 100000,
            'disputes_lost_amount' => 100000, 'dispute_rate' => 0.125, 'net_volume' => 650000, 'fees_reported' => 16000, 'estimated_fees' => 18000,
            'customers' => 5];
        $this->http->queueJson(200, [
            'object' => 'analytics_revenue', 'currency' => 'INR', 'timezone' => 'Asia/Kolkata', 'interval' => 'week',
            'from' => '2026-11-30T18:30:00.000Z', 'to' => '2026-12-07T18:30:00.000Z', 'current' => $kpis, 'previous' => $kpis,
            'change' => ['gross_volume' => null, 'net_volume' => 0.25, 'succeeded' => null, 'average_order_value' => null, 'customers' => null,
                'success_rate' => 0.8, 'refund_rate' => 0.0625, 'dispute_rate' => 0.125],
            'periods' => [['start' => '2026-11-30T18:30:00.000Z', 'end' => '2026-12-07T18:30:00.000Z', 'payments' => 10, 'succeeded' => 8,
                'success_rate' => 0.8, 'gross_volume' => 800000, 'refunded_amount' => 50000, 'disputes_lost_amount' => 100000,
                'net_volume' => 650000, 'average_order_value' => 100000]],
            'label' => 'PayMesh records',
        ]);
        $row = ['payments' => 4, 'succeeded' => 3, 'failed' => 1, 'success_rate' => 0.75, 'gross_volume' => 300000, 'failed_amount' => 100000,
            'average_order_value' => 100000, 'payment_share' => 0.4, 'volume_share' => 0.5];
        $this->http->queueJson(200, [
            'object' => 'analytics_breakdown', 'dimension' => 'connection', 'currency' => 'INR', 'timezone' => 'Asia/Kolkata',
            'from' => '2026-11-10T00:00:00.000Z', 'to' => '2026-12-10T00:00:00.000Z',
            'rows' => [['key' => 'conn_1', 'label' => 'Razorpay live', 'provider' => 'razorpay'] + $row], 'other' => ['key' => ''] + $row,
            'label' => 'PayMesh records',
        ]);
        $this->http->queueJson(200, [
            'object' => 'analytics_customers', 'currency' => 'INR', 'timezone' => 'Asia/Kolkata', 'from' => '2026-11-10T00:00:00.000Z',
            'to' => '2026-12-10T00:00:00.000Z', 'paying_customers' => 3, 'new_customers' => 2, 'returning_customers' => 1, 'repeat_customers' => 1,
            'repeat_rate' => 0.3333, 'customers_created' => 4, 'revenue_per_customer' => 150000, 'payments_per_customer' => 1.5,
            'average_lifetime_value' => 200000, 'guest_payments' => 2, 'guest_volume' => 40000, 'customer_volume' => 450000,
            'top_customers' => [
                ['customer_id' => 'cus_1', 'reference' => 'USR-1', 'payments' => 2, 'gross_volume' => 300000, 'lifetime_value' => 400000,
                    'first_paid_at' => '2026-10-01T00:00:00.000Z', 'last_paid_at' => '2026-12-09T00:00:00.000Z'],
                ['customer_id' => 'cus_2', 'payments' => 1, 'gross_volume' => 100000, 'lifetime_value' => 100000,
                    'first_paid_at' => '2026-12-01T00:00:00.000Z', 'last_paid_at' => '2026-12-01T00:00:00.000Z'],
            ],
            'label' => 'PayMesh records',
        ]);
        $step = static fn (string $s, int $n, float $rate): array => ['step' => $s, 'count' => $n, 'rate' => $rate];
        $this->http->queueJson(200, [
            'object' => 'analytics_funnel', 'from' => '2026-11-10T00:00:00.000Z', 'to' => '2026-12-10T00:00:00.000Z',
            'checkout' => [$step('created', 10, 1.0), $step('payment_started', 6, 0.6), $step('completed', 5, 0.5)], 'checkout_closed' => 3,
            'payments' => [$step('created', 20, 1.0), $step('reached_provider', 18, 0.9), $step('succeeded', 15, 0.75)],
            'failed' => 2, 'abandoned' => 1, 'pending' => 0, 'recovered_by_retry' => 2,
            'payment_links' => [$step('created', 4, 1.0), $step('paid', 2, 0.5), $step('completed', 1, 0.25)],
            'label' => 'PayMesh records',
        ]);

        $rev = $client->admin->analytics->revenue(['interval' => 'week', 'currency' => 'INR', 'from' => '2026-12-01T00:00:00Z', 'to' => '2026-12-08T00:00:00Z']);
        self::assertSame('analytics_revenue', $rev->object);
        self::assertSame(650000, $rev->current->net_volume);
        self::assertSame(18000, $rev->previous->estimated_fees);
        self::assertNull($rev->change->gross_volume);
        self::assertSame(0.25, $rev->change->net_volume);
        self::assertSame(100000, $rev->periods[0]->disputes_lost_amount);
        self::assertSame('PayMesh records', $rev->label);

        $b = $client->admin->analytics->breakdown(['dimension' => 'connection', 'currency' => 'INR', 'limit' => 1]);
        self::assertSame('connection', $b->dimension);
        self::assertSame('Razorpay live', $b->rows[0]->label);
        self::assertSame('razorpay', $b->rows[0]->provider);
        self::assertSame('', $b->other->key);
        self::assertSame(0.4, $b->other->payment_share);

        $c = $client->admin->analytics->customers(['limit' => 2]);
        self::assertSame(3, $c->paying_customers);
        self::assertSame(1.5, $c->payments_per_customer);
        self::assertSame('USR-1', $c->top_customers[0]->reference);
        self::assertNull($c->top_customers[1]->reference);

        $f = $client->admin->analytics->funnel();
        self::assertSame('succeeded', $f->payments[2]->step);
        self::assertSame(0.75, $f->payments[2]->rate);
        self::assertSame(2, $f->recovered_by_retry);
        self::assertSame(3, $f->checkout_closed);

        $r = $this->http->requests;
        self::assertSame('GET /v1/admin/analytics/revenue', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('interval=week&currency=INR&from=2026-12-01T00%3A00%3A00Z&to=2026-12-08T00%3A00%3A00Z', $r[0]->getUri()->getQuery());
        self::assertSame('GET /v1/admin/analytics/breakdown', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
        self::assertSame('dimension=connection&currency=INR&limit=1', $r[1]->getUri()->getQuery());
        self::assertSame('GET /v1/admin/analytics/customers', $r[2]->getMethod() . ' ' . $r[2]->getUri()->getPath());
        self::assertSame('limit=2', $r[2]->getUri()->getQuery());
        self::assertSame('GET /v1/admin/analytics/funnel', $r[3]->getMethod() . ' ' . $r[3]->getUri()->getPath());
        self::assertSame('', $r[3]->getUri()->getQuery());
        self::assertFalse($r[3]->hasHeader('Idempotency-Key'));
    }

    public function testCustomerPortalSessions(): void
    {
        $client = $this->client();
        $session = ['id' => 'cps_1', 'object' => 'customer_portal_session', 'customer_id' => 'cus_1', 'url' => 'https://pay.example/portal/cps_1?token=tok',
            'return_url' => 'https://shop.example/account', 'expires_at' => '2026-12-10T01:00:00.000Z', 'revoked_at' => null, 'livemode' => false,
            'created_at' => '2026-12-10T00:00:00.000Z'];
        $expired = $session;
        unset($expired['url']);
        $expired['revoked_at'] = '2026-12-10T00:05:00.000Z';
        $this->http->queueJson(201, $session);
        $this->http->queueJson(200, $expired);

        $s = $client->customerPortalSessions->create(['customer' => 'cus_1', 'return_url' => 'https://shop.example/account', 'expires_in' => 86400]);
        self::assertSame('cps_1', $s->id);
        self::assertSame('https://pay.example/portal/cps_1?token=tok', $s->url);
        self::assertNull($s->revoked_at);
        $e = $client->customerPortalSessions->expire('cps_1');
        self::assertSame('2026-12-10T00:05:00.000Z', $e->revoked_at);

        $r = $this->http->requests;
        self::assertSame('POST /v1/customer_portal/sessions', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('{"customer":"cus_1","return_url":"https://shop.example/account","expires_in":86400}', (string) $r[0]->getBody());
        self::assertTrue($r[0]->hasHeader('Idempotency-Key'));
        self::assertSame('POST /v1/customer_portal/sessions/cps_1/expire', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
        self::assertSame('{}', (string) $r[1]->getBody());
    }

    public function testCustomerPortalSessionList(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, ['object' => 'list', 'has_more' => false, 'data' => [
            ['id' => 'cps_2', 'object' => 'customer_portal_session', 'customer_id' => 'cus_1', 'status' => 'open',
                'allow_details_update' => true, 'last_used_at' => null, 'livemode' => false],
        ]]);

        $page = $client->customerPortalSessions->list(['customer' => 'cus_1', 'status' => 'open', 'limit' => 5]);
        self::assertSame('cps_2', $page->data[0]->id);
        self::assertSame('open', $page->data[0]->status);
        self::assertTrue($page->data[0]->allow_details_update);

        $r = $this->http->requests[0];
        self::assertSame('GET /v1/customer_portal/sessions', $r->getMethod() . ' ' . $r->getUri()->getPath());
        parse_str($r->getUri()->getQuery(), $q);
        self::assertSame(['customer' => 'cus_1', 'status' => 'open', 'limit' => '5'], $q);
    }

    public function testCustomerDataExport(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, ['id' => 'exp_1', 'object' => 'export', 'objects' => ['customer_data'], 'format' => 'json',
            'from' => '1970-01-01T00:00:00.000Z', 'to' => '2026-12-10T00:00:00.000Z', 'status' => 'queued', 'pii_included' => true,
            'filters' => ['customer_id' => 'cus_1'], 'livemode' => false, 'created_at' => '2026-12-10T00:00:00.000Z']);

        $e = $client->customers->exportData('cus_1');
        self::assertSame('exp_1', $e->id);
        self::assertSame(['customer_data'], $e->objects);
        self::assertSame('json', $e->format);
        self::assertSame('queued', $e->status);
        self::assertSame('cus_1', $e->filters->customer_id);

        $r = $this->http->requests[0];
        self::assertSame('POST /v1/customers/cus_1/data_export', $r->getMethod() . ' ' . $r->getUri()->getPath());
        self::assertSame('{}', (string) $r->getBody());
        self::assertTrue($r->hasHeader('Idempotency-Key'));
    }

    public function testMessageEndpointsAndCustomerMessages(): void
    {
        $client = $this->client();
        $endpoint = ['id' => 'mep_1', 'object' => 'message_endpoint', 'channel' => 'sms', 'target' => 'sms.shop.example',
            'kinds' => ['payment_link', 'receipt'], 'status' => 'active', 'last_sent_at' => null, 'last_error' => null, 'last_error_at' => null,
            'livemode' => false, 'created_at' => '2026-12-10T00:00:00.000Z'];
        $this->http->queueJson(201, $endpoint + ['secret' => 'whsec_abc']);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [$endpoint], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(200, ['status' => 'paused'] + $endpoint);
        $this->http->queueJson(200, ['object' => 'message_endpoint_test', 'message_id' => 'msg_9', 'delivered' => false, 'error' => 'HTTP 500']);
        $this->http->queueJson(200, $endpoint + ['deleted' => true]);
        $message = ['id' => 'msg_2', 'object' => 'customer_message', 'endpoint_id' => 'mep_1', 'channel' => 'sms', 'kind' => 'receipt',
            'object_type' => 'payment', 'object_id' => 'pay_1', 'to' => '+91******0000', 'status' => 'failed', 'attempts' => 12,
            'last_error' => 'HTTP 500', 'livemode' => false, 'created_at' => '2026-12-10T00:00:00.000Z', 'sent_at' => null];
        $this->http->queueJson(200, ['object' => 'list', 'data' => [$message], 'has_more' => true, 'next_cursor' => 'msg_2']);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [['id' => 'msg_1', 'object' => 'customer_message', 'status' => 'failed']], 'has_more' => false, 'next_cursor' => null]);

        $e = $client->admin->messageEndpoints->create(['url' => 'https://sms.shop.example/paymesh', 'channel' => 'sms', 'kinds' => ['payment_link', 'receipt']]);
        self::assertSame('whsec_abc', $e->secret);
        self::assertSame(['payment_link', 'receipt'], $e->kinds);
        self::assertFalse(isset($client->admin->messageEndpoints->list()->data[0]->secret));
        self::assertSame('paused', $client->admin->messageEndpoints->update('mep_1', ['status' => 'paused'])->status);
        $t = $client->admin->messageEndpoints->test('mep_1', '+919800000000');
        self::assertSame('msg_9', $t->message_id);
        self::assertFalse($t->delivered);
        self::assertSame('HTTP 500', $t->error);
        self::assertTrue($client->admin->messageEndpoints->delete('mep_1')->deleted);

        $page = $client->admin->customerMessages->list(['status' => 'failed', 'limit' => 1]);
        self::assertSame('+91******0000', $page->data[0]->to);
        self::assertSame(12, $page->data[0]->attempts);
        $ids = [];
        foreach ($page->autoPagingIterator() as $m) {
            $ids[] = $m->id;
        }
        self::assertSame(['msg_2', 'msg_1'], $ids);

        $r = $this->http->requests;
        self::assertSame('POST /v1/admin/message_endpoints', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('{"url":"https://sms.shop.example/paymesh","channel":"sms","kinds":["payment_link","receipt"]}', (string) $r[0]->getBody());
        self::assertSame('GET /v1/admin/message_endpoints', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
        self::assertSame('PATCH /v1/admin/message_endpoints/mep_1', $r[2]->getMethod() . ' ' . $r[2]->getUri()->getPath());
        self::assertSame('{"status":"paused"}', (string) $r[2]->getBody());
        self::assertSame('POST /v1/admin/message_endpoints/mep_1/test', $r[3]->getMethod() . ' ' . $r[3]->getUri()->getPath());
        self::assertSame('{"to":"+919800000000"}', (string) $r[3]->getBody());
        self::assertSame('DELETE /v1/admin/message_endpoints/mep_1', $r[4]->getMethod() . ' ' . $r[4]->getUri()->getPath());
        self::assertSame('GET /v1/admin/customer_messages', $r[5]->getMethod() . ' ' . $r[5]->getUri()->getPath());
        self::assertSame('status=failed&limit=1', $r[5]->getUri()->getQuery());
        self::assertSame('status=failed&limit=1&starting_after=msg_2', $r[6]->getUri()->getQuery());
    }

    public function testPathsForSubresourcesAndAdmin(): void
    {
        $client = $this->client();
        for ($i = 0; $i < 6; $i++) {
            $this->http->queueJson(200, ['id' => 'x']);
        }
        $client->payments->createRefund('pay_01', ['amount' => 100]);
        $client->customers->deletePaymentMethod('cus_1', 'pmt_1');
        $client->admin->connections->overrideHealth('conn_1', ['method' => 'upi', 'state' => 'forced_open']);
        $client->admin->routingPolicies->rollback('rtp_1', ['version' => 3]);
        $client->admin->sandbox->advanceClock(['duration' => '10m']);
        $client->checkoutSessions->expire('cs_1');

        $paths = array_map(fn ($r) => $r->getMethod() . ' ' . $r->getUri()->getPath(), $this->http->requests);
        self::assertSame([
            'POST /v1/payments/pay_01/refunds',
            'DELETE /v1/customers/cus_1/payment_methods/pmt_1',
            'POST /v1/admin/connections/conn_1/health/override',
            'POST /v1/admin/routing_policies/rtp_1/rollback',
            'POST /v1/admin/sandbox/clock/advance',
            'POST /v1/checkout/sessions/cs_1/expire',
        ], $paths);
        self::assertSame('{}', (string) $this->http->requests[5]->getBody());
        self::assertTrue($this->http->requests[1]->hasHeader('Idempotency-Key'));
    }

    public function testMultipartFileUpload(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, ['id' => 'file_1', 'object' => 'file']);
        $file = $client->admin->files->create("a,b\n1,2\n", 'settlement.csv', 'reconciliation', 'text/csv');
        self::assertSame('file_1', $file->id);
        $req = $this->http->requests[0];
        self::assertStringStartsWith('multipart/form-data; boundary=', $req->getHeaderLine('Content-Type'));
        $body = (string) $req->getBody();
        self::assertStringContainsString('name="purpose"', $body);
        self::assertStringContainsString('filename="settlement.csv"', $body);
        self::assertStringContainsString("a,b\n1,2\n", $body);
    }

    public function testRejectsPublishableKeysAndUnknownOptions(): void
    {
        $this->expectException(\InvalidArgumentException::class);
        new Client('pk_test_123', ['http_client' => new MockHttpClient()]);
    }

    public function testRejectsUnknownOptions(): void
    {
        $this->expectException(\InvalidArgumentException::class);
        new Client('sk_test_123', ['baseUrl' => 'x', 'http_client' => new MockHttpClient()]);
    }

    public function testRefusesPlainHttpForRemoteHosts(): void
    {
        foreach (['http://payments.example.com', 'http://10.0.0.5:8080/v1', 'ftp://x', 'payments.example.com'] as $url) {
            try {
                $this->client(['base_url' => $url]);
                self::fail('accepted ' . $url);
            } catch (\InvalidArgumentException) {
            }
        }
        foreach (['http://localhost:8080', 'http://127.0.0.1:9', 'http://[::1]:8080', 'https://payments.example.com'] as $url) {
            self::assertInstanceOf(Client::class, $this->client(['base_url' => $url]));
        }
        self::assertInstanceOf(Client::class, $this->client(['base_url' => 'http://payments.internal', 'allow_insecure_http' => true]));
    }

    public function testRejectsDotAndEmptyIdsInPaths(): void
    {
        $client = $this->client();
        foreach (['', '.', '..'] as $id) {
            foreach ([fn () => $client->payments->retrieve($id), fn () => $client->subscriptions->retryCharge('sub_1', $id)] as $call) {
                try {
                    $call();
                    self::fail('accepted ' . json_encode($id));
                } catch (\InvalidArgumentException) {
                }
            }
        }
        self::assertSame([], $this->http->requests);
    }

    public function testSubscriptionMandateChange(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, ['id' => 'sub_1', 'object' => 'subscription', 'mandate_id' => 'mdt_1', 'pending_mandate' => ['id' => 'mdt_2', 'approve_by' => '2027-01-07T00:00:00Z', 'checkout_url' => 'https://checkout.example/cs_2']]);
        $this->http->queueJson(200, ['id' => 'sub_1', 'object' => 'subscription', 'mandate_id' => 'mdt_1']);

        $s = $client->subscriptions->changeMandate('sub_1', ['method' => ['type' => 'upi'], 'max_amount' => 50000]);
        self::assertSame('mdt_2', $s->pending_mandate->id);
        self::assertSame('https://checkout.example/cs_2', $s->pending_mandate->checkout_url);
        self::assertNull($client->subscriptions->cancelMandateChange('sub_1')->pending_mandate);

        $r = $this->http->requests;
        self::assertSame('POST /v1/subscriptions/sub_1/mandate_change', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('{"method":{"type":"upi"},"max_amount":50000}', (string) $r[0]->getBody());
        self::assertNotSame('', $r[0]->getHeaderLine('Idempotency-Key'));
        self::assertSame('POST /v1/subscriptions/sub_1/mandate_change/cancel', $r[1]->getMethod() . ' ' . $r[1]->getUri()->getPath());
    }

    public function testSubscriptionRefundCredit(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, ['object' => 'subscription_credit_refund', 'subscription_id' => 'sub_1', 'amount' => 1000, 'currency' => 'INR', 'refunds' => [], 'refundable_credit' => 0]);

        self::assertSame(0, $client->subscriptions->refundCredit('sub_1', ['amount' => 1000])->refundable_credit);

        $r = $this->http->requests;
        self::assertSame('POST /v1/subscriptions/sub_1/refund_credit', $r[0]->getMethod() . ' ' . $r[0]->getUri()->getPath());
        self::assertSame('{"amount":1000}', (string) $r[0]->getBody());
    }

    public function testObjectsAreReadOnlyAndKeepUnknownFields(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, self::payment(['status' => 'some_future_status', 'brand_new_field' => ['a' => 1]]));
        $p = $client->payments->retrieve('pay_01');
        self::assertSame('some_future_status', $p->status);
        self::assertSame(1, $p->brand_new_field->a);
        self::assertNull($p->does_not_exist);
        $this->expectException(\LogicException::class);
        $p->status = 'succeeded';
    }

    // ---------------------------------------------------------------- retry policy (spec 13.1 #3, #4)

    /** @return iterable<string, array{int, string, string, int, class-string}> */
    public static function retryMatrix(): iterable
    {
        yield '500' => [500, 'api_error', 'internal_error', 3, ApiException::class];
        yield '502' => [502, 'provider_error', 'provider_unavailable', 3, ApiException::class];
        yield '503' => [503, 'api_error', 'service_unavailable', 3, ApiException::class];
        yield '504' => [504, 'provider_error', 'provider_timeout', 3, ApiException::class];
        yield '429' => [429, 'rate_limit_error', 'rate_limited', 3, RateLimitException::class];
        yield '409 in progress' => [409, 'invalid_request_error', 'idempotency_request_in_progress', 3, IdempotencyException::class];
        yield '400' => [400, 'invalid_request_error', 'amount_invalid', 1, InvalidRequestException::class];
        yield '400 key required' => [400, 'invalid_request_error', 'idempotency_key_required', 1, IdempotencyException::class];
        yield '401' => [401, 'authentication_error', 'authentication_failed', 1, AuthenticationException::class];
        yield '402' => [402, 'payment_error', 'risk_blocked', 1, PaymentException::class];
        yield '403' => [403, 'permission_error', 'permission_denied', 1, PermissionException::class];
        yield '404' => [404, 'invalid_request_error', 'resource_missing', 1, InvalidRequestException::class];
        yield '409 state' => [409, 'invalid_request_error', 'state_transition_invalid', 1, InvalidRequestException::class];
        yield '409 duplicate' => [409, 'invalid_request_error', 'order_id_duplicate', 1, InvalidRequestException::class];
        yield '413' => [413, 'invalid_request_error', 'payload_too_large', 1, InvalidRequestException::class];
        yield '422 reused' => [422, 'invalid_request_error', 'idempotency_key_reused', 1, IdempotencyException::class];
        yield '422 routing' => [422, 'invalid_request_error', 'routing_no_eligible_provider', 1, InvalidRequestException::class];
    }

    /** @param class-string $class */
    #[DataProvider('retryMatrix')]
    public function testRetriesOnlyConnectionErrorsInProgress429And5xx(int $status, string $type, string $code, int $attempts, string $class): void
    {
        $client = $this->client();
        for ($i = 0; $i < 3; $i++) {
            $this->http->queueError($status, $type, $code);
        }
        try {
            $client->payments->create(['amount' => 1, 'currency' => 'INR', 'order_id' => 'o']);
            self::fail('expected exception');
        } catch (PayMeshException $e) {
            self::assertSame((new \ReflectionClass($class))->getShortName(), (new \ReflectionClass($e))->getShortName());
            self::assertSame($code, $e->getErrorCode());
            self::assertSame($status, $e->getHttpStatus());
        }
        self::assertCount($attempts, $this->http->requests, 'max 2 retries; 4xx validation never retried');
        self::assertCount($attempts - 1, $this->sleeps);
        $keys = array_unique(array_map(fn ($r) => $r->getHeaderLine('Idempotency-Key'), $this->http->requests));
        self::assertCount(1, $keys);
        self::assertMatchesRegularExpression(self::UUID_V4, $keys[0]);
        $bodies = array_unique(array_map(fn ($r) => (string) $r->getBody(), $this->http->requests));
        self::assertCount(1, $bodies, 'byte-identical body on every attempt');
    }

    public function testGetRequestsAreRetriedWithoutAnIdempotencyKey(): void
    {
        $client = $this->client();
        $this->http->queueError(503, 'api_error', 'service_unavailable');
        $this->http->queueJson(200, self::payment());
        $client->payments->retrieve('pay_01');
        self::assertCount(2, $this->http->requests);
        self::assertFalse($this->http->requests[0]->hasHeader('Idempotency-Key'));
        self::assertFalse($this->http->requests[1]->hasHeader('Idempotency-Key'));
    }

    public function testPerRequestMaxRetriesOverridesTheClient(): void
    {
        $client = $this->client();
        for ($i = 0; $i < 4; $i++) {
            $this->http->queueError(503, 'api_error', 'service_unavailable');
        }
        try {
            $client->payments->retrieve('pay_01', ['max_retries' => 1]);
            self::fail('expected ApiException');
        } catch (ApiException) {
        }
        self::assertCount(2, $this->http->requests);
        try {
            $client->payments->retrieve('pay_01', ['max_retries' => 0]);
            self::fail('expected ApiException');
        } catch (ApiException) {
        }
        self::assertCount(3, $this->http->requests);
    }

    public function testAnyPsr18ClientExceptionIsARetriedConnectionError(): void
    {
        $client = $this->client();
        $this->http->queueClientError()->queueClientError()->queueClientError();
        try {
            $client->refunds->create(['payment_id' => 'pay_01']);
            self::fail('expected ConnectionException');
        } catch (ConnectionException $e) {
            self::assertTrue($e->isRetryable());
            self::assertStringContainsString('Connection reset', $e->getMessage());
        }
        self::assertCount(3, $this->http->requests);
        self::assertCount(1, array_unique(array_map(fn ($r) => $r->getHeaderLine('Idempotency-Key'), $this->http->requests)));
    }

    public function testIgnoresRetryAfterAboveSixtySecondsAndFallsBackToBackoff(): void
    {
        $client = $this->client();
        $this->http->queueError(503, 'api_error', 'service_unavailable', [], ['Retry-After' => '3600']);
        $this->http->queueJson(200, self::payment());
        $client->payments->retrieve('pay_01');
        self::assertCount(1, $this->sleeps);
        self::assertLessThan(0.5, $this->sleeps[0]);
    }

    public function testRetryAfterIsHonouredUpToSixtySeconds(): void
    {
        $now = (new \DateTimeImmutable('2026-12-04T00:00:00Z'))->getTimestamp();
        self::assertSame(3.0, ApiRequestor::parseRetryAfter('3', $now));
        self::assertSame(1.5, ApiRequestor::parseRetryAfter(' 1.5 ', $now));
        self::assertSame(0.0, ApiRequestor::parseRetryAfter('0', $now));
        self::assertSame(60.0, ApiRequestor::parseRetryAfter('60', $now));
        self::assertSame(5.0, ApiRequestor::parseRetryAfter('Fri, 04 Dec 2026 00:00:05 GMT', $now));
        self::assertSame(0.0, ApiRequestor::parseRetryAfter('Thu, 03 Dec 2026 23:59:00 GMT', $now));
        foreach (['61', '3600', 'Fri, 04 Dec 2026 02:00:00 GMT', '-5', 'NaN', '1e3', 'tomorrow', 'garbage', ''] as $ignored) {
            self::assertNull(ApiRequestor::parseRetryAfter($ignored, $now), $ignored);
        }
    }

    public function testBackoffIsExponentialWithFullJitterCappedAtEightSeconds(): void
    {
        self::assertSame(0.0, ApiRequestor::backoffDelay(0, 0.0));
        self::assertSame(0.25, ApiRequestor::backoffDelay(1, 0.25)); // 0.25 × 1 s
        self::assertSame(2.0, ApiRequestor::backoffDelay(2, 1.0)); // ceiling 0.5 s × 2^2
        self::assertSame(8.0, ApiRequestor::backoffDelay(10, 1.0)); // capped
        self::assertSame(8.0, ApiRequestor::backoffDelay(1000, 1.0)); // no overflow
        for ($i = 0; $i < 1000; $i++) {
            $r = mt_rand() / (mt_getrandmax() + 1);
            self::assertLessThan(0.5, ApiRequestor::backoffDelay(0, $r));
            self::assertLessThan(1.0, ApiRequestor::backoffDelay(1, $r));
            self::assertLessThan(8.0, ApiRequestor::backoffDelay(5, $r));
        }
    }

    public function testNonJsonErrorBodiesAreRetriedAndRaisedAsApiException(): void
    {
        $client = $this->client();
        for ($i = 0; $i < 3; $i++) {
            $this->http->queueResponse(502, '<html>Bad gateway</html>', ['Content-Type' => 'text/html']);
        }
        try {
            $client->payments->retrieve('pay_01');
            self::fail('expected ApiException');
        } catch (ApiException $e) {
            self::assertSame(502, $e->getHttpStatus());
            self::assertNull($e->getErrorCode());
            self::assertTrue($e->isRetryable());
            self::assertStringContainsString('502', $e->getMessage());
            self::assertSame('req_hdr', $e->getRequestId());
        }
        self::assertCount(3, $this->http->requests);
    }

    public function testNonJsonSuccessBodyIsAnErrorNotAnEmptyObject(): void
    {
        $client = $this->client();
        $this->http->queueResponse(200, '<html>captive portal</html>', ['Content-Type' => 'text/html']);
        try {
            $client->payments->retrieve('pay_01');
            self::fail('expected ApiException');
        } catch (ApiException $e) {
            self::assertSame('invalid_response', $e->getErrorCode());
            self::assertSame(200, $e->getHttpStatus());
            self::assertSame('req_hdr', $e->getRequestId());
        }
        self::assertCount(1, $this->http->requests);
    }

    // ---------------------------------------------------------------- timeouts (spec 13.1 #5)

    public function testDefaultTimeoutsAreTenSecondsForReadsAndThirtyForWrites(): void
    {
        $client = $this->client();
        for ($i = 0; $i < 4; $i++) {
            $this->http->queueJson(200, self::payment());
        }
        $client->payments->retrieve('pay_01');
        $client->payments->create(['amount' => 1]);
        $client->customers->deletePaymentMethod('cus_1', 'pmt_1');
        $client->payments->retrieve('pay_01', ['timeout' => 5]);
        self::assertSame([[10.0, 10.0], [30.0, 10.0], [30.0, 10.0], [5.0, 5.0]], $this->http->timeouts);
    }

    public function testClientTimeoutOptions(): void
    {
        $client = $this->client(['read_timeout' => 2, 'write_timeout' => 3.5]);
        $this->http->queueJson(200, self::payment())->queueJson(201, self::payment());
        $client->payments->retrieve('pay_01');
        $client->payments->create(['amount' => 1]);
        self::assertSame([[2.0, 2.0], [3.5, 3.5]], $this->http->timeouts);

        $client = $this->client(['timeout' => 20]);
        $this->http->queueJson(200, self::payment())->queueJson(201, self::payment());
        $client->payments->retrieve('pay_01');
        $client->payments->create(['amount' => 1]);
        self::assertSame([[20.0, 10.0], [20.0, 10.0]], $this->http->timeouts);

        foreach ([['timeout' => 0], ['read_timeout' => -1], ['write_timeout' => 'soon']] as $bad) {
            try {
                $this->client($bad);
                self::fail('expected InvalidArgumentException for ' . json_encode($bad));
            } catch (\InvalidArgumentException) {
            }
        }
        $client = $this->client();
        $this->expectException(\InvalidArgumentException::class);
        $client->payments->retrieve('pay_01', ['timeout' => 0]);
    }

    public function testPlainPsr18ClientsWorkWithoutTimeoutSupport(): void
    {
        $mock = new MockHttpClient();
        $mock->queueJson(200, self::payment());
        $plain = new class ($mock) implements ClientInterface {
            public function __construct(private MockHttpClient $inner)
            {
            }

            public function sendRequest(RequestInterface $request): ResponseInterface
            {
                return $this->inner->sendRequest($request);
            }
        };
        $factory = new \Nyholm\Psr7\Factory\Psr17Factory();
        $client = new Client('sk_test_123', ['http_client' => $plain, 'request_factory' => $factory, 'stream_factory' => $factory]);
        self::assertSame('pay_01', $client->payments->retrieve('pay_01')->id);
        self::assertCount(1, $mock->requests);
        self::assertSame([], $mock->timeouts);
        self::assertSame('http://localhost:8080/v1/payments/pay_01', (string) $mock->requests[0]->getUri());
    }

    // ---------------------------------------------------------------- base URL, tenant, bodies, errors

    public function testAcceptsATrailingV1InTheBaseUrl(): void
    {
        $client = $this->client(['base_url' => 'https://paymesh.test/v1/']);
        $this->http->queueJson(200, self::payment());
        $client->payments->retrieve('pay_01');
        self::assertSame('https://paymesh.test/v1/payments/pay_01', (string) $this->http->requests[0]->getUri());
        $cases = [
            'http://h:8080' => 'http://h:8080',
            'http://h:8080/' => 'http://h:8080',
            'http://h:8080/v1' => 'http://h:8080',
            'http://h:8080/v1/' => 'http://h:8080',
            'https://x.com/pm/' => 'https://x.com/pm',
            'https://x.com/pm/v1' => 'https://x.com/pm',
        ];
        foreach ($cases as $in => $want) {
            self::assertSame($want, ApiRequestor::normaliseBaseUrl($in), $in);
        }
    }

    public function testSendsPayMeshTenantFromTheClientOrTheRequest(): void
    {
        $client = $this->client(['tenant' => 'ten_default']);
        $this->http->queueJson(200, self::payment())->queueJson(200, self::payment());
        $client->payments->retrieve('pay_01');
        $client->payments->retrieve('pay_01', ['tenant' => 'ten_other']);
        self::assertSame('ten_default', $this->http->requests[0]->getHeaderLine('PayMesh-Tenant'));
        self::assertSame('ten_other', $this->http->requests[1]->getHeaderLine('PayMesh-Tenant'));
    }

    public function testPostPutAndPatchWithoutParamsSendAnEmptyObjectAndDeleteSendsNoBody(): void
    {
        $client = $this->client();
        for ($i = 0; $i < 4; $i++) {
            $this->http->queueJson(200, ['id' => 'x']);
        }
        $client->request('POST', '/v1/payments/pay_01/sync');
        $client->request('PUT', '/v1/admin/risk_rules');
        $client->request('PATCH', '/v1/admin/tenant');
        $client->request('DELETE', '/v1/customers/cus_1');
        foreach ([0, 1, 2] as $i) {
            self::assertSame('{}', (string) $this->http->requests[$i]->getBody());
            self::assertSame('application/json', $this->http->requests[$i]->getHeaderLine('Content-Type'));
            self::assertTrue($this->http->requests[$i]->hasHeader('Idempotency-Key'));
        }
        self::assertSame('', (string) $this->http->requests[3]->getBody());
        self::assertTrue($this->http->requests[3]->hasHeader('Idempotency-Key'));
    }

    public function testErrorsExposeEnvelopeFieldsAndDeriveRetryable(): void
    {
        $client = $this->client(['max_retries' => 0]);
        $this->http->queueError(422, 'invalid_request_error', 'routing_no_eligible_provider', [
            'param' => 'payment_method',
            'request_id' => 'req_body',
            'provider' => ['code' => 'x', 'connection_id' => 'conn_1', 'provider_code' => 'razorpay'],
            'details' => ['exclusions' => [['connection_id' => 'conn_1']]],
        ]);
        try {
            $client->payments->create(['amount' => 1]);
            self::fail('expected InvalidRequestException');
        } catch (InvalidRequestException $e) {
            self::assertSame('payment_method', $e->getParam());
            self::assertSame('req_body', $e->getRequestId(), 'the body request_id wins over the header');
            self::assertFalse($e->isRetryable());
            self::assertSame('razorpay', $e->getProvider()['provider_code']);
            self::assertSame('conn_1', $e->getDetails()['exclusions'][0]['connection_id']);
            self::assertSame('routing_no_eligible_provider', $e->getJsonBody()['error']['code']);
        }
        $this->http->queueError(503, 'api_error', 'service_unavailable');
        try {
            $client->payments->retrieve('pay_01');
            self::fail('expected ApiException');
        } catch (ApiException $e) {
            self::assertTrue($e->isRetryable());
        }
        $this->http->queueError(500, 'api_error', 'internal_error', ['retryable' => false]);
        try {
            $client->payments->retrieve('pay_01');
            self::fail('expected ApiException');
        } catch (ApiException $e) {
            self::assertFalse($e->isRetryable());
        }
    }
}
