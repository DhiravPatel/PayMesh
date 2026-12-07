<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/**
 * payment_error (HTTP 402): for example risk_blocked, or a decline when decline_as_error is
 * enabled. Never retried automatically. Extends ApiException, so existing
 * `catch (ApiException $e)` blocks still see it.
 */
class PaymentException extends ApiException
{
}
