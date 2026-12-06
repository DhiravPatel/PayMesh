<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Method availability: GET /v1/payment_methods?currency=&amount=&type= */
final class PaymentMethodService extends AbstractService
{
    public function list(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/payment_methods', $params, $opts);
    }
}
