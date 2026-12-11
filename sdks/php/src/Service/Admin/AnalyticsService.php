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

    /**
     * GET /v1/admin/analytics/revenue — revenue of a range compared with the period of the same
     * length before it, per period, e.g. ['interval' => 'week', 'currency' => 'INR', 'from' => …,
     * 'to' => …]. interval: day (default), week or month; currency: the account's when omitted;
     * default range: the last 30 days, at most 366.
     *
     * Returns an `analytics_revenue` object: currency, timezone, interval, from, to, current and
     * previous {payments, succeeded, failed, success_rate, gross_volume, average_order_value,
     * refunds, refunded_amount, refund_rate, disputes, disputed_amount, disputes_lost_amount,
     * dispute_rate, net_volume, fees_reported, estimated_fees, customers}, change {gross_volume,
     * net_volume, succeeded, average_order_value, customers — fractions, null when the period
     * before had none; success_rate, refund_rate, dispute_rate — differences}, periods[] {start,
     * end, payments, succeeded, success_rate, gross_volume, refunded_amount, disputes_lost_amount,
     * net_volume, average_order_value} and label. Amounts are integers in minor units.
     */
    public function revenue(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/revenue', $params, $opts);
    }

    /**
     * GET /v1/admin/analytics/breakdown — payments split by a dimension, e.g.
     * ['dimension' => 'card_network', 'currency' => 'INR', 'limit' => 10, 'from' => …, 'to' => …].
     * dimension (default method): method, provider, connection, source, channel, card_network,
     * card_type, card_country, upi_app, bank, wallet, failure_code, failure_category (failed
     * payments only), hour_of_day, day_of_week, weekday_hour (local time, every key in order);
     * limit: 1–100 (default 20).
     *
     * Returns an `analytics_breakdown` object: dimension, currency, timezone, from, to, rows[]
     * {key, label?, provider?, payments, succeeded, failed, success_rate, gross_volume,
     * failed_amount, average_order_value, payment_share, volume_share}, other (the rows past the
     * limit summed; absent when there are none) and label.
     */
    public function breakdown(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/breakdown', $params, $opts);
    }

    /**
     * GET /v1/admin/analytics/customers — who paid in a range, e.g. ['currency' => 'INR',
     * 'limit' => 10, 'from' => …, 'to' => …]. limit: top customers, 1–100 (default 10).
     *
     * Returns an `analytics_customers` object: currency, timezone, from, to, paying_customers,
     * new_customers, returning_customers, repeat_customers, repeat_rate, customers_created,
     * revenue_per_customer, payments_per_customer, average_lifetime_value, guest_payments,
     * guest_volume, customer_volume, top_customers[] {customer_id, reference?, payments,
     * gross_volume, lifetime_value, first_paid_at, last_paid_at} and label.
     */
    public function customers(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/customers', $params, $opts);
    }

    /**
     * GET /v1/admin/analytics/funnel — where payments are lost, e.g. ['from' => …, 'to' => …].
     *
     * Returns an `analytics_funnel` object: from, to, checkout[], payments[] and payment_links[]
     * steps {step, count, rate (over the first step's)}, checkout_closed, failed, abandoned,
     * pending, recovered_by_retry and label. Counts of every currency.
     */
    public function funnel(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('GET', '/v1/admin/analytics/funnel', $params, $opts);
    }
}
