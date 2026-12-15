<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * UPI QR codes (/v1/qr_codes) customers scan to pay. Each payment is a payment with qr_code_id.
 *
 * A code has id, status (creating, active, closed or failed), usage (single_use or multiple_use), amount (minor units; null when
 * the customer types the amount), currency, name, description, reference, customer_id, connection_id, provider, image_url
 * (the provider's image), upi_uri, svg (drawn by PayMesh; not in lists), expires_at (null for never), close_reason (paid, closed
 * or expired), closed_at, failure_message, payments_count, amount_received (before refunds), metadata, livemode, created_at and
 * updated_at.
 */
final class QRCodeService extends AbstractService
{
    /**
     * ['currency' => 'INR', 'usage' => 'multiple_use', 'amount' => ..., 'name' => ..., 'description' => ..., 'reference' => ...,
     * 'customer_id' => ..., 'connection_id' => ..., 'expires_at' => ..., 'metadata' => [...]]; only currency is required. amount is
     * needed for single_use; without it a multiple_use code lets the customer type the amount. The code is usually active in the
     * answer, creating for a minute or two when the provider did not answer, and failed when the provider refused it.
     */
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/qr_codes', $params, $opts);
    }

    /** With the image of the code: svg when PayMesh can draw it, image_url when the provider hosts it. */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/qr_codes/%s', $id), null, $opts);
    }

    /** Newest first, without svg. Filters: status (creating, active, closed or failed), usage (single_use or multiple_use) and reference. */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/qr_codes', $params, $opts);
    }

    /** The code takes no more payments. Closing a closed or failed code changes nothing; a code still creating cannot be closed (409). */
    public function close(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/qr_codes/%s/close', $id), [], $opts);
    }

    /**
     * Test mode only: pays a sandbox code as a customer scanning it would. ['amount' => ...] (minor units) is needed for a code
     * without a fixed amount. Returns the code; the payment arrives through the sandbox's webhook.
     */
    public function testPayment(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/qr_codes/%s/test_payment', $id), $params, $opts);
    }
}
