<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Refunds (04 §4.5). */
final class RefundService extends AbstractService
{
    /**
     * ['payment_id' => …, 'amount' => …, 'reason' => …, 'speed' => 'normal'|'instant', …]. 'reverse_transfers' => true takes the
     * payment's transfers back in proportion to the refund once it has succeeded (needs payments:write as well as refunds:write);
     * follow it with transferReversal().
     */
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/refunds', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/refunds/%s', $id), null, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/refunds', $params, $opts);
    }

    public function sync(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/refunds/%s/sync', $id), [], $opts);
    }

    public function cancel(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/refunds/%s/cancel', $id), [], $opts);
    }

    /**
     * GET /v1/refunds/{id}/transfer_reversal: how a refund created with reverse_transfers took the payment's transfers back.
     * The object (refund_transfer_reversal) has refund_id, payment_id, status (pending until the refund succeeds, reversing while
     * its reversals are being made, done once every one succeeded, failed when one could not be made, skipped when the refund did
     * not succeed), reversal_ids, failure_message, livemode, created_at and updated_at. 404 for a refund without reverse_transfers.
     */
    public function transferReversal(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/refunds/%s/transfer_reversal', $id), null, $opts);
    }
}
