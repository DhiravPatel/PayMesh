<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\Service\AbstractService;

/** Customer messages: what was sent by SMS or WhatsApp, newest first, masked and without text. */
final class CustomerMessageService extends AbstractService
{
    /** GET /v1/admin/customer_messages — ['status' => 'queued'|'sent'|'failed', 'object_id' => ..., 'limit' => ...] */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/customer_messages', $params, $opts);
    }
}
