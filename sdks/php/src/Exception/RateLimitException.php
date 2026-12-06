<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/** rate_limit_error (429): retried automatically; thrown once retries are exhausted. */
class RateLimitException extends PayMeshException
{
}
