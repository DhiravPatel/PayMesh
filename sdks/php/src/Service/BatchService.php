<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Batches (/v1/batches): many payment links or refunds at once. */
final class BatchService extends AbstractService
{
    /**
     * ['type' => 'payment_links', 'rows' => [...], 'name' => '...']: up to 1,000 rows in a request of at most 256 KiB,
     * made one after the other in the background. A payment_links row is what paymentLinks->create takes; a refunds row
     * has payment_id or order_id, and optionally amount, currency, reason, speed, refund_reference, metadata and
     * reverse_transfers. Every row is checked first: if any has a mistake, nothing is made and getDetails()['rows'] of the exception lists them.
     */
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/batches', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/batches/%s', $id), null, $opts);
    }

    /** Newest first. Filters: type (payment_links or refunds) and status (pending, running, completed or cancelled). */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/batches', $params, $opts);
    }

    /**
     * The rows in the order of the request, with what each made (object_id, url) or why it was not (error).
     * Filter: status (pending, created, failed or skipped).
     */
    public function listRows(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/batches/%s/rows', $id), $params, $opts);
    }

    /** Skips the rows not made yet. What was made stays. */
    public function cancel(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/batches/%s/cancel', $id), [], $opts);
    }
}
