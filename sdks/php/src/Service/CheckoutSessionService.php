<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Checkout sessions (04 §4.4). Pass client_secret to checkout.js; never expose your secret key. */
final class CheckoutSessionService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/checkout/sessions', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/checkout/sessions/%s', $id), null, $opts);
    }

    public function expire(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/checkout/sessions/%s/expire', $id), [], $opts);
    }
}
