<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Data exports (04 §4.11.8). */
final class ExportService extends AbstractService
{
    /** POST /v1/admin/exports */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/exports', $params, $opts);
    }

    /** GET /v1/admin/exports */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/exports', $params, $opts);
    }

    /** GET /v1/admin/exports/{id} */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/exports/%s', $id), null, $opts);
    }

    /**
     * GET /v1/admin/exports/{id}/download — returns the raw file contents (CSV or JSONL; one JSON
     * document for a customer data export, which needs the customers:read_pii scope).
     */
    public function download(string $id, array $opts = []): string
    {
        [, $response] = $this->requestor->request('GET', self::path('/v1/admin/exports/%s/download', $id), null, ['raw' => true] + $opts);

        return $response->body;
    }
}
