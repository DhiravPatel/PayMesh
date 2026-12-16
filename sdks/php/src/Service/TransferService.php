<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Transfers (split payments): parts of a captured payment sent on to recipient accounts of the connection that captured it.
 *
 * A transfer has id, payment_id, recipient_id, amount, currency, status (creating, pending, processed, failed, reversed or
 * partially_reversed), amount_reversed, on_hold, hold_until (null when not held until a time), settlement_status (the
 * provider's, e.g. pending, on_hold, settled), failure_code, failure_message, description, metadata, livemode, created_at and
 * processed_at. A reversal has id, transfer_id, amount, status (creating, succeeded or failed), failure_message, livemode and
 * created_at.
 */
final class TransferService extends AbstractService
{
    /**
     * POST /v1/payments/{id}/transfers with ['transfers' => [['recipient_id' => 'trcp_...', 'amount' => 60000, 'on_hold' => true,
     * 'hold_until' => ..., 'description' => ..., 'metadata' => [...]], ...]] (1 to 10; recipient_id and amount are required).
     * Returns the list of transfers made, each pending or processed, failed if the provider refused it, or creating when the
     * provider did not answer (PayMesh then looks for it and never sends it again).
     */
    public function create(string $paymentId, array $params, array $opts = []): Collection
    {
        [$body, $response] = $this->requestor->request('POST', self::path('/v1/payments/%s/transfers', $paymentId), $params, $opts);

        return Collection::constructFrom($body, $response);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/transfers/%s', $id), null, $opts);
    }

    /** Newest first. Filters: payment_id, recipient_id and status. */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/transfers', $params, $opts);
    }

    /**
     * Takes money back from the recipient: all that is left by default, or ['amount' => ...]. Only a processed (or
     * partially_reversed) transfer. Returns the reversal: succeeded, failed (e.g. the recipient's balance is too low) or creating.
     */
    public function reverse(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/transfers/%s/reversals', $id), $params, $opts);
    }

    /** The reversals of a transfer, oldest first (one list, no pages). */
    public function listReversals(string $id, array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/transfers/%s/reversals', $id), null, $opts);
    }

    /**
     * The recipient's provider holds the money until you release it, or until ['hold_until' => ...] (at most a year ahead).
     * Returns the transfer.
     */
    public function hold(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/transfers/%s/hold', $id), $params, $opts);
    }

    /** Releases a held transfer; the provider's settlement schedule still applies. Returns the transfer. */
    public function release(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/transfers/%s/release', $id), [], $opts);
    }
}
