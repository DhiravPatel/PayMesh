<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Customers billed for a plan on a schedule. */
final class SubscriptionService extends AbstractService
{
    /** 'transfers' (each with recipient_id and percent) splits every payment once it is captured. */
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/subscriptions', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/subscriptions/%s', $id), null, $opts);
    }

    /**
     * A new plan applies from the next billing date. With ['proration' => 'next_payment'] (only with plan_id),
     * the price difference for the rest of the period is added to the next payment. 'coupon' (id or code) replaces
     * the coupon from the next payment; ['coupon' => null] takes it away. 'transfers' replaces the split plan for
     * payments that start from now on; ['transfers' => null] ends it.
     */
    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/subscriptions/%s', $id), $params, $opts);
    }

    /** What a change to $planId with proration next_payment would add to the next payment. Changes nothing. */
    public function previewPlanChange(string $id, string $planId, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/subscriptions/%s/plan_change_preview', $id), ['plan_id' => $planId], $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/subscriptions', $params, $opts);
    }

    public function pause(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/pause', $id), [], $opts);
    }

    public function resume(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/resume', $id), [], $opts);
    }

    /** Bills the next period or retry now (test mode). */
    public function billNow(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/bill_now', $id), [], $opts);
    }

    /**
     * Moves the subscription to another mandate. Give either 'mandate_id' (an existing mandate of the customer)
     * or 'method' (asks the customer to approve a new one; with optional 'max_amount', 'connection_id' and
     * 'return_url'). It debits its current mandate until the new one is active; a waiting move is in
     * pending_mandate.
     */
    public function changeMandate(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/mandate_change', $id), $params, $opts);
    }

    /**
     * Refunds the credit a cancelled or completed subscription had left from its paid charges, newest
     * first. Params: optional 'amount' (default: all the credit left) and 'reason'. The refunds count
     * toward the key's refund limits.
     */
    public function refundCredit(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/refund_credit', $id), $params, $opts);
    }

    /** Drops a waiting mandate move; the subscription stays on its current mandate. */
    public function cancelMandateChange(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/mandate_change/cancel', $id), [], $opts);
    }

    /** ['at_period_end' => true] cancels on the next billing date instead of now. */
    public function cancel(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/cancel', $id), $params, $opts);
    }

    public function listCharges(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/subscriptions/%s/charges', $id), $params, $opts);
    }

    /** Debits an unpaid charge again. */
    public function retryCharge(string $id, string $chargeId, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/charges/%s/retry', $id, $chargeId), [], $opts);
    }

    /** Gives up an unpaid charge, or records that it was paid another way. */
    public function voidCharge(string $id, string $chargeId, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/subscriptions/%s/charges/%s/void', $id, $chargeId), [], $opts);
    }
}
