<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/** permission_error (403): the key lacks a scope or the user lacks a role. */
class PermissionException extends PayMeshException
{
}
