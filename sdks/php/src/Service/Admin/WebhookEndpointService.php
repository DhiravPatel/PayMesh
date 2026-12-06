<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Webhook endpoints (04 §4.11.4). The secret is returned only on create/rotate. */
final class WebhookEndpointService extends AbstractService
{
    /** POST /v1/admin/webhook_endpoints */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/webhook_endpoints', $params, $opts);
    }

    /** GET /v1/admin/webhook_endpoints */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/webhook_endpoints', $params, $opts);
    }

    /** GET /v1/admin/webhook_endpoints/{id} */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/webhook_endpoints/%s', $id), null, $opts);
    }

    /** PATCH /v1/admin/webhook_endpoints/{id} */
    public function update(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/admin/webhook_endpoints/%s', $id), $params, $opts);
    }

    /** DELETE /v1/admin/webhook_endpoints/{id} */
    public function delete(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/admin/webhook_endpoints/%s', $id), null, $opts);
    }

    /** POST /v1/admin/webhook_endpoints/{id}/rotate_secret — ['overlap_hours' => 24] */
    public function rotateSecret(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/webhook_endpoints/%s/rotate_secret', $id), $params, $opts);
    }

    /** POST /v1/admin/webhook_endpoints/{id}/test — ['event_type' => 'payment.succeeded'] */
    public function test(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/webhook_endpoints/%s/test', $id), $params, $opts);
    }

    /** POST /v1/admin/webhook_endpoints/{id}/pause */
    public function pause(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/webhook_endpoints/%s/pause', $id), [], $opts);
    }

    /** POST /v1/admin/webhook_endpoints/{id}/resume */
    public function resume(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/webhook_endpoints/%s/resume', $id), [], $opts);
    }

    /** GET /v1/admin/webhook_endpoints/{id}/deliveries */
    public function listDeliveries(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/admin/webhook_endpoints/%s/deliveries', $id), $params, $opts);
    }
}
