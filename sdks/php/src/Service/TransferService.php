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
 *
 * A split plan ('transfers' on payments, checkout sessions and payment links: a list of ['recipient_id' => 'trcp_...',
 * 'amount' => 2000 or 'percent' => 87.5 (a float, at most two decimals), 'on_hold' => true, 'hold_days' => 7, 'description' =>
 * ...]) is carried out once the payment is captured; retrievePlan() shows what became of it.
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

    /** The reversals of a transfer, oldest first (one list, no pages); refund_id names the refund that made one, if any. */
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

    /**
     * GET /v1/payments/{id}/transfer_plan: the split plan a payment was created with (directly, or through its checkout session
     * or payment link) and what became of it. The plan (object transfer_plan) has payment_id, status (pending until the payment
     * is captured, done once its transfers were made, failed when they could not be, skipped when the payment was not captured),
     * transfers (the plan's items), transfer_ids, failure_message, livemode, created_at and updated_at.
     */
    public function retrievePlan(string $paymentId, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/payments/%s/transfer_plan', $paymentId), null, $opts);
    }

    /**
     * GET /v1/transfer_entries: what reached recipients and what was taken back, newest first (the lines of their statements).
     * Filters: from (included), to (not included), recipient_id, transfer_id and currency. An entry has id, type (transfer or
     * reversal), recipient_id, transfer_id, payment_id, order_id, reversal_id (missing for one made in the provider's dashboard),
     * refund_id, amount (negative when taken back), currency, description, livemode and created_at.
     */
    public function listEntries(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/transfer_entries', $params, $opts);
    }

    /**
     * GET /v1/transfer_totals: what each recipient received in a period, a row per currency. from (included) and to (not
     * included) are required, at most 366 days apart; 'group_by' => 'currency' gives what all of them did. A row has
     * recipient_id, recipient_name, recipient_reference, currency, transferred, transfer_count, reversed, reversal_count and net.
     */
    public function listTotals(array $params, array $opts = []): Collection
    {
        return $this->requestCollection('/v1/transfer_totals', $params, $opts);
    }
}
