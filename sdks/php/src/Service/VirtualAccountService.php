<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Virtual accounts (/v1/virtual_accounts): bank account numbers (with IFSC) and UPI IDs customers pay into. Each credit is a
 * payment with virtual_account_id; a bank transfer has payment_method.details.bank_transfer (mode, payer_account_last4,
 * payer_ifsc) and the flat transfer_mode, payer_account_last4 and payer_ifsc.
 *
 * An account has id, status (creating, active, closed or failed), receivers (bank_account and/or vpa), bank_account
 * (account_number, ifsc, bank_name, beneficiary_name; for a bank_account receiver), vpa (the UPI ID, for a vpa receiver),
 * currency, name, description, reference, customer_id, connection_id, provider, expires_at (null for never), close_reason
 * (closed, expired or idle), closed_at, failure_message, payments_count, amount_received (before refunds), metadata, livemode,
 * created_at and updated_at.
 */
final class VirtualAccountService extends AbstractService
{
    /**
     * ['receivers' => ['bank_account', 'vpa'], 'currency' => 'INR', 'name' => ..., 'description' => ..., 'reference' => ...,
     * 'customer_id' => ..., 'connection_id' => ..., 'expires_at' => ..., 'metadata' => [...]]; all optional. receivers is
     * ['bank_account'] by default. The account is usually active in the answer, creating for a minute or two when the provider did
     * not answer, and failed when the provider refused it.
     */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/virtual_accounts', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/virtual_accounts/%s', $id), null, $opts);
    }

    /** Newest first. Filters: status (creating, active, closed or failed), customer_id and reference. */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/virtual_accounts', $params, $opts);
    }

    /**
     * The account takes no more money; the provider returns later transfers to the payer. Closing a closed or failed account changes
     * nothing; an account still creating cannot be closed (409).
     */
    public function close(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/virtual_accounts/%s/close', $id), [], $opts);
    }

    /**
     * Test mode only: sends money to a sandbox account as a customer's bank would. ['amount' => ..., 'mode' => 'NEFT']: amount
     * (minor units) is required; mode is NEFT (the default), RTGS, IMPS, or UPI for an account with a UPI ID. Returns the account;
     * the credit arrives as a payment through the sandbox's webhook.
     */
    public function testTransfer(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/virtual_accounts/%s/test_transfer', $id), $params, $opts);
    }
}
