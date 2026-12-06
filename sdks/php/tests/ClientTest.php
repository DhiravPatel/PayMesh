<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use PayMesh\Client;
use PayMesh\Exception\ApiException;
use PayMesh\Exception\AuthenticationException;
use PayMesh\Exception\ConnectionException;
use PayMesh\Exception\IdempotencyException;
use PayMesh\Exception\InvalidRequestException;
use PayMesh\Exception\PermissionException;
use PayMesh\Exception\RateLimitException;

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
        self::assertSame('paymesh-php/' . Client::VERSION, $req->getHeaderLine('PayMesh-Client'));
        self::assertStringStartsWith('paymesh-php/' . Client::VERSION . ' PHP/', $req->getHeaderLine('User-Agent'));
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
        self::assertGreaterThanOrEqual(0.25, $this->sleeps[0]);
        self::assertLessThanOrEqual(0.5, $this->sleeps[0]);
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
        self::assertLessThanOrEqual(1.0, $this->sleeps[1]);
        self::assertGreaterThanOrEqual(0.5, $this->sleeps[1]);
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
        yield 'risk' => [402, 'payment_error', 'risk_blocked', ApiException::class];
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
}
