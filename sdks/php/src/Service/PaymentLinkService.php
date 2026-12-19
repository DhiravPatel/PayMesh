<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Payment links (04 §4.7). Besides amount and currency, create takes description, expires_at, max_uses,
 * customer_notify, allowed_methods, return_url, metadata, reference (your own, unique among your links),
 * accept_partial (the customer pays in parts until amount is paid; not with max_uses), min_partial_amount,
 * reminder_days (up to 3 days after creation, each 1-60; needs customer_notify.email),
 * remind_before_expiry (needs expires_at and customer_notify.email), amount_type ('fixed', the default, or
 * 'customer_choice': the customer chooses the amount and amount is the suggestion; not with accept_partial),
 * min_amount and max_amount (customer_choice bounds) and presets (up to four amounts within the bounds,
 * offered as buttons). Links carry amount_type, and min_amount, max_amount and presets when set. transfers is a split
 * plan (1 to 10 items: recipient_id, amount or percent as a float, on_hold, hold_days, description) passed to every payment
 * made with the link (links whose amount varies take percentages only); links carry it when set.
 */
final class PaymentLinkService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/payment_links', $params, $opts);
    }

    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/payment_links/%s', $id), null, $opts);
    }

    /**
     * Changes a link that is not completed (409 otherwise): description, expires_at, max_uses, metadata,
     * customer_notify, reference, min_partial_amount, reminder_days, remind_before_expiry, min_amount, max_amount,
     * presets, transfers (replaces the split plan for customers who continue to the payment from now on; null ends it).
     * Absent keys are kept; null clears expires_at, max_uses, customer_notify, reference,
     * min_partial_amount, reminder_days, min_amount, max_amount and presets, e.g.
     * ['expires_at' => null, 'presets' => null]. Amount, currency, methods and return_url never change.
     */
    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/payment_links/%s', $id), $params, $opts);
    }

    /**
     * Filters: status (active, inactive, expired or completed), reference, accept_partial (bool) and
     * created (['gte' => ..., 'lt' => ...]).
     */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/payment_links', $params, $opts);
    }

    /** Lets a deactivated link take payments again; 409 when it has expired or completed meanwhile. */
    public function activate(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payment_links/%s/activate', $id), [], $opts);
    }

    public function deactivate(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payment_links/%s/deactivate', $id), [], $opts);
    }

    /** E-mails an active live link to its customer_notify.email again (at most once an hour). */
    public function send(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payment_links/%s/send', $id), [], $opts);
    }
}
