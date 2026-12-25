<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Payment page orders (/v1/payment_page_orders): what customers ordered on payment pages. The customer is masked and
 * answers are left out unless $opts['expand'] = ['customer_pii'] (scope customers:read_pii; the read is audited).
 * When the customer used a discount code, discount has its coupon_id, code and amount; the order's amount is after it.
 */
final class PaymentPageOrderService extends AbstractService
{
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/payment_page_orders/%s', $id), null, $opts);
    }

    /**
     * Newest first. Filters: payment_page_id, payment_id (the order it paid), status (open or paid) and
     * created (['gte' => ..., 'lt' => ...]). Unpaid orders are kept.
     */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/payment_page_orders', $params, $opts);
    }

    /**
     * Puts items of a paid order back into their stock, for example after a refund: each item's sold count
     * goes down and the order's lines count what went back (restocked), so nothing goes back twice.
     * Params: lines ([['item_id' => 'ppi_…', 'quantity' => 1], …]); without it, everything not back yet.
     */
    public function restock(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payment_page_orders/%s/restock', $id), $params, $opts);
    }
}
