<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/** Analytics (04 §4.11.6). */
final class AnalyticsService extends AbstractService
{
    /** GET /v1/admin/analytics/overview */
    public function overview(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/overview', $params, $opts);
    }

    /** GET /v1/admin/analytics/summary — e.g. ['from' => …, 'to' => …, 'group_by' => 'connection,method'] */
    public function summary(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/summary', $params, $opts);
    }

    /** GET /v1/admin/analytics/timeseries */
    public function timeseries(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/timeseries', $params, $opts);
    }

    /**
     * GET /v1/admin/analytics/subscriptions — monthly recurring revenue now and its movements per
     * period, e.g. ['interval' => 'month', 'currency' => 'INR', 'from' => …, 'to' => …].
     * interval: day, week or month (default); currency: the account's when omitted.
     *
     * Returns a `subscription_metrics` object: currency, timezone, interval, from, to,
     * current {mrr, arr, subscriptions, customers, arpu} and periods[] {start, end, mrr_start,
     * mrr_end, new, expansion, reactivation, contraction, churn, net_new, subscriptions_start,
     * subscriptions_end, new_subscriptions, churned_subscriptions, subscription_churn_rate,
     * revenue_churn_rate}. Amounts are integers in minor units; contraction and churn are
     * negative; the rates are fractions (0.05 is 5 %) or null when a period started with nothing
     * to lose.
     */
    public function subscriptionMetrics(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/subscriptions', $params, $opts);
    }

    /**
     * GET /v1/admin/analytics/subscriptions/movements — every change of a subscription's MRR,
     * newest first. Filters: limit, starting_after, currency, kind (new, expansion, contraction,
     * churn, reactivation), subscription_id, from, to.
     *
     * Items are `mrr_movement` objects: id, subscription_id, customer_id, plan_id, currency, kind,
     * mrr_delta (never 0, negative for contraction and churn), mrr_after, subscriber_delta (1, 0
     * or -1), status (the subscription's, after the change), occurred_at, livemode.
     */
    public function listMrrMovements(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/analytics/subscriptions/movements', $params, $opts);
    }
}
