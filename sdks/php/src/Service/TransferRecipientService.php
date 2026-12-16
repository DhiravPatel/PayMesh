<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Transfer recipients (/v1/transfer_recipients): accounts at the provider that payments can be transferred to, such as a
 * Razorpay Route linked account (acc_...) you opened and verified at Razorpay, or any id on the sandbox. PayMesh keeps only
 * the provider's id and your label.
 *
 * A recipient has id, connection_id, provider_account_id, name, reference, status (active or disabled), metadata, livemode,
 * created_at and updated_at.
 */
final class TransferRecipientService extends AbstractService
{
    /**
     * ['provider_account_id' => 'acc_...', 'name' => 'Seller A', 'reference' => ..., 'connection_id' => ..., 'metadata' => [...]];
     * provider_account_id and name are required. connection_id is by default the first active connection, in routing order,
     * whose provider makes transfers. Needs connections:write; a dashboard user in live mode confirms the password.
     */
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/transfer_recipients', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/transfer_recipients/%s', $id), null, $opts);
    }

    /** Newest first. Filters: status (active or disabled) and reference. */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/transfer_recipients', $params, $opts);
    }

    /**
     * ['name' => ..., 'status' => 'active'|'disabled', 'metadata' => [...]]: renames it, changes its metadata, or disables it
     * (no new transfers) and enables it again; enabling in live mode asks a dashboard user for the password.
     */
    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/transfer_recipients/%s', $id), $params, $opts);
    }
}
