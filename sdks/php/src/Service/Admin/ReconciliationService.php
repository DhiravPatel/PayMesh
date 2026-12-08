<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Reconciliation (04 §4.11.5). */
final class ReconciliationService extends AbstractService
{
    /** POST /v1/admin/reconciliation/runs */
    public function createRun(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/reconciliation/runs', $params, $opts);
    }

    /** GET /v1/admin/reconciliation/runs */
    public function listRuns(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/reconciliation/runs', $params, $opts);
    }

    /** GET /v1/admin/reconciliation/runs/{id} */
    public function retrieveRun(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/reconciliation/runs/%s', $id), null, $opts);
    }

    /** GET /v1/admin/reconciliation/runs/{id}/items — e.g. ['outcome' => 'amount_mismatch'] */
    public function listItems(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/admin/reconciliation/runs/%s/items', $id), $params, $opts);
    }

    /** POST /v1/admin/reconciliation/items/{id}/resolve — ['resolution' => …, 'note' => …] */
    public function resolveItem(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/reconciliation/items/%s/resolve', $id), $params, $opts);
    }

    /** GET /v1/admin/settlements — provider payouts, newest first */
    public function listSettlements(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/settlements', $params, $opts);
    }

    /** GET /v1/admin/settlements/{id} */
    public function retrieveSettlement(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/settlements/%s', $id), null, $opts);
    }

    /** GET /v1/admin/settlements/{id}/transactions */
    public function listSettlementTransactions(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/admin/settlements/%s/transactions', $id), $params, $opts);
    }

    /** POST /v1/admin/settlements/{id}/bank_check — ['status' => 'received'|'missing'|'unconfirmed', 'note' => …] */
    public function checkSettlementBank(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/settlements/%s/bank_check', $id), $params, $opts);
    }

    /** GET /v1/admin/settlements/summary */
    public function settlementSummary(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/settlements/summary', $params, $opts);
    }

    /** GET /v1/admin/reconciliation/fee_audit */
    public function feeAudit(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/reconciliation/fee_audit', $params, $opts);
    }
}
