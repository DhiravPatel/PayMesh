<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Payment links (04 §4.7). */
final class PaymentLinkService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/payment_links', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/payment_links/%s', $id), null, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/payment_links', $params, $opts);
    }

    public function deactivate(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payment_links/%s/deactivate', $id), [], $opts);
    }

    /** E-mails an active live link to its customer_notify.email again (at most once an hour). */
    public function send(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payment_links/%s/send', $id), [], $opts);
    }
}
