<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/**
 * Message endpoints: your https URL per channel (sms or whatsapp) that receives customer messages,
 * signed like webhooks, and sends them with your own SMS or WhatsApp provider. The signing secret
 * (whsec_…) is returned only on create; verify deliveries with Webhook::constructCustomerMessage().
 *
 * Kinds: payment_link, payment_link_reminder, subscription_approval, subscription_started,
 * subscription_payment_failed, subscription_cancelled, subscription_continues,
 * subscription_price_change, receipt.
 */
final class MessageEndpointService extends AbstractService
{
    /** GET /v1/admin/message_endpoints */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/message_endpoints', $params, $opts);
    }

    /** POST /v1/admin/message_endpoints — ['url' => 'https://...', 'channel' => 'sms', 'kinds' => ['payment_link', 'receipt']] */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/message_endpoints', $params, $opts);
    }

    /** PATCH /v1/admin/message_endpoints/{id} — ['kinds' => [...], 'status' => 'paused'] */
    public function update(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/admin/message_endpoints/%s', $id), $params, $opts);
    }

    /** DELETE /v1/admin/message_endpoints/{id} */
    public function delete(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/admin/message_endpoints/%s', $id), null, $opts);
    }

    /**
     * POST /v1/admin/message_endpoints/{id}/test — sends a test message to $to (international
     * format, e.g. +919800000000) now; returns {object: message_endpoint_test, message_id,
     * delivered, error}.
     */
    public function test(string $id, string $to, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/message_endpoints/%s/test', $id), ['to' => $to], $opts);
    }
}
