<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/** Webhook signature, timestamp or payload could not be verified. Respond with HTTP 400. */
class SignatureVerificationException extends \UnexpectedValueException implements ExceptionInterface
{
}
