<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** File uploads (multipart/form-data) for reconciliation and dispute evidence. */
final class FileService extends AbstractService
{
    /**
     * POST /v1/admin/files. Returns the file object (id is the file_id).
     *
     * @param array<string, mixed> $opts
     */
    public function create(string $contents, string $fileName, string $purpose, string $contentType = 'application/octet-stream', array $opts = []): PayMeshObject
    {
        [$body, $response] = $this->requestor->requestMultipart('/v1/admin/files', ['purpose' => $purpose], 'file', $fileName, $contents, $contentType, $opts);

        return PayMeshObject::constructFrom($body, $response);
    }
}
