<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/** Tax invoices of payments and credit notes. Prices include tax. */
final class InvoiceService extends AbstractService
{
    /** Issues the invoice of a succeeded payment now (buyer, lines, place_of_supply, note are optional). */
    public function create(string $paymentId, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payments/%s/invoice', $paymentId), $params, $opts);
    }

    /** $opts['expand'] = ['customer_pii'] unmasks the buyer (scope customers:read_pii). */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/invoices/%s', $id), null, $opts);
    }

    /** Filters: payment_id, customer_id, invoice_id (its credit notes), kind, status, created. */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/invoices', $params, $opts);
    }

    /** ['amount' => ..., 'reason' => ...] for money returned outside PayMesh; refunds get theirs automatically. */
    public function createCreditNote(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/invoices/%s/credit_notes', $id), $params, $opts);
    }
}
