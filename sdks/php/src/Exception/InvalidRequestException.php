<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/** invalid_request_error (400, 404, 409, 422): fix the request; never retried. */
class InvalidRequestException extends PayMeshException
{
}
