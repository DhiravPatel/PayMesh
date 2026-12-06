<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/** Idempotency errors: idempotency_key_required, idempotency_key_reused, idempotency_request_in_progress. */
class IdempotencyException extends PayMeshException
{
}
