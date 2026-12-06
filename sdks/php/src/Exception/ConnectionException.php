<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/** Network failure talking to PayMesh (no HTTP response was received). */
class ConnectionException extends PayMeshException
{
}
