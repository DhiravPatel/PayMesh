<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Payments (04 §4.3). */
final class PaymentService extends AbstractService
{
    /**
     * POST /v1/payments. A decline is a payment result (status "failed"), not an exception. 'transfers' is a split plan (1 to 10
     * items: recipient_id, amount or percent as a float, on_hold, hold_days, description) carried out once the payment is
     * captured; see TransferService::retrievePlan().
     */
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/payments', $params, $opts);
    }

    /** GET /v1/payments/{id}. Use $opts['expand'] = ['attempts', 'refunds'] to expand. */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/payments/%s', $id), null, $opts);
    }

    /** GET /v1/payments with filters (status, order_id, payment_link_id, qr_code_id, virtual_account_id, created => ['gte' => …], …). */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/payments', $params, $opts);
    }

    public function confirm(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payments/%s/confirm', $id), $params, $opts);
    }

    /** Optional ['amount' => …] for partial capture. */
    public function capture(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payments/%s/capture', $id), $params, $opts);
    }

    /** ['reason' => 'requested_by_customer'|'duplicate'|'fraudulent'|'abandoned'] */
    public function cancel(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payments/%s/cancel', $id), $params, $opts);
    }

    /** Forces a provider status inquiry (rate limited to 1 per payment per 10 s). */
    public function sync(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payments/%s/sync', $id), [], $opts);
    }

    /** ['decision' => 'approve'|'reject'] for payments in requires_review. */
    public function review(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payments/%s/review', $id), $params, $opts);
    }

    /** POST /v1/payments/{id}/refunds ('reverse_transfers' => true takes the payment's transfers back, see RefundService::create). */
    public function createRefund(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payments/%s/refunds', $id), $params, $opts);
    }

    /** GET /v1/payments/{id}/timeline */
    public function timeline(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/payments/%s/timeline', $id), null, $opts);
    }
}
