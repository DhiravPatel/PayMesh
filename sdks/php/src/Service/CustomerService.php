<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Customers and saved payment methods (04 §4.6). */
final class CustomerService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/customers', $params, $opts);
    }

    /** $opts['expand'] = ['customer_pii'] requires scope customers:read_pii. */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/customers/%s', $id), null, $opts);
    }

    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/customers/%s', $id), $params, $opts);
    }

    /** Deletion anonymises the customer; payments are retained. */
    public function delete(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/customers/%s', $id), null, $opts);
    }

    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/customers', $params, $opts);
    }

    public function listPaymentMethods(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/customers/%s/payment_methods', $id), $params, $opts);
    }

    public function deletePaymentMethod(string $id, string $paymentMethodId, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/customers/%s/payment_methods/%s', $id, $paymentMethodId), null, $opts);
    }
}
