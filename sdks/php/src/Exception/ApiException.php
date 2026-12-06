<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/** Generic API error: 5xx, api_error, provider_error, payment_error or an unrecognised error. */
class ApiException extends PayMeshException
{
}
