<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Alert channels: where alerts are sent. A webhook channel returns its secret only on create. */
final class AlertChannelService extends AbstractService
{
    /** POST /v1/admin/alert_channels — ['type' => 'slack', 'name' => 'On-call', 'url' => 'https://...'] */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/alert_channels', $params, $opts);
    }

    /** GET /v1/admin/alert_channels */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/alert_channels', $params, $opts);
    }

    /** PATCH /v1/admin/alert_channels/{id} — ['name' => ..., 'alerts' => ['*'], 'status' => 'paused'] */
    public function update(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/admin/alert_channels/%s', $id), $params, $opts);
    }

    /** DELETE /v1/admin/alert_channels/{id} */
    public function delete(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/admin/alert_channels/%s', $id), null, $opts);
    }

    /** POST /v1/admin/alert_channels/{id}/test */
    public function test(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/alert_channels/%s/test', $id), [], $opts);
    }
}
