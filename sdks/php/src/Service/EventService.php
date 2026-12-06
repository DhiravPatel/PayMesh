<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Events (04 §4.10): recover missed webhooks. */
final class EventService extends AbstractService
{
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/events/%s', $id), null, $opts);
    }

    /** e.g. ['type' => 'payment.succeeded', 'created' => ['gte' => '2026-12-01T00:00:00Z']] */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/events', $params, $opts);
    }
}
