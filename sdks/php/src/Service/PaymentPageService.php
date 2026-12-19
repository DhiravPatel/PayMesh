<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\Collection;
use PayMesh\PayMeshObject;

/**
 * Payment pages (/v1/payment_pages): public pages with one or more things to pay for. Besides title, currency and
 * items, create takes description, slug (the end of the page's address), customer_fields (name, email and phone, each
 * required, optional or off), fields (up to 10 of your own questions: key, label, type, required, options), button_text,
 * success_message, theme_color (#RRGGBB), allow_coupons (ask for a discount code: one of the account's coupons whose
 * applies_to lists 'payment_pages'), allowed_methods, return_url, metadata, expires_at and
 * transfers (each with recipient_id and percent: splits every order's payment once it is captured). An item has name,
 * amount, description, amount_type ('fixed', the default, or 'customer_choice': the customer types the amount and
 * amount is the suggestion), min_amount and max_amount (customer_choice bounds), required, max_quantity, stock (how
 * many can be sold in all; null for no limit) and transfers (by percent: splits what is paid for this item in place of
 * the page's; on an update, an item sent without them keeps its plan and null ends it).
 */
final class PaymentPageService extends AbstractService
{
    public function create(array $params, array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/payment_pages', self::objects($params), $opts);
    }

    /** $opts['expand'] = ['qr_code'] adds a QR code of the page's address as an SVG image. */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/payment_pages/%s', $id), null, $opts);
    }

    /** Filter: status (active, inactive or expired). */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/payment_pages', $params, $opts);
    }

    /**
     * Takes what create takes, except currency. Absent keys are kept, '' clears an optional text and null clears
     * expires_at. transfers replaces the split plan for orders that continue to the payment from now on; null ends it.
     * items and fields replace the whole list ('fields' => [] removes every question): an item sent with
     * its id keeps its sales, one without is new, and one left out is no longer offered. ['allow_coupons' => false]
     * stops asking for a discount code. Customers who already continued to the payment keep what they chose.
     */
    public function update(string $id, array $params, array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/payment_pages/%s', $id), self::objects($params), $opts);
    }

    /** Opens a deactivated page again. */
    public function activate(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payment_pages/%s/activate', $id), [], $opts);
    }

    /** Closes the page. A payment already waiting for the customer may still complete. */
    public function deactivate(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/payment_pages/%s/deactivate', $id), [], $opts);
    }

    /**
     * Sends these as {} when they are empty: PHP would write [].
     *
     * @param array<string, mixed> $params
     * @return array<string, mixed>
     */
    private static function objects(array $params): array
    {
        foreach (['metadata', 'customer_fields'] as $key) {
            if (($params[$key] ?? null) === []) {
                $params[$key] = new \stdClass();
            }
        }

        return $params;
    }
}
