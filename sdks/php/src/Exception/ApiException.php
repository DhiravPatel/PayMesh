<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/** Generic API error: 5xx, api_error, provider_error, an invalid response or an unrecognised error. 402 payment_error is raised as the subclass PaymentException. */
class ApiException extends PayMeshException
{
}
