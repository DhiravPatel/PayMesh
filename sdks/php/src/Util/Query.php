<?php

declare(strict_types=1);

namespace PayMesh\Util;

/**
 * Query-string encoding used by the PayMesh API:
 *  - lists become repeated `key[]=v` (e.g. expand[]=attempts&expand[]=refunds)
 *  - maps become `key[sub]=v` (e.g. created[gte]=2026-12-01T00:00:00Z)
 *  - booleans become true/false; nulls are skipped.
 * Brackets are percent-encoded (expand%5B%5D=attempts), as PSR-7 URI implementations would do
 * anyway; servers decode them identically.
 *
 * @internal
 */
final class Query
{
    /** @param array<string, mixed> $params */
    public static function build(array $params): string
    {
        $pairs = [];
        foreach ($params as $key => $value) {
            self::encode((string) $key, $value, $pairs);
        }

        return implode('&', $pairs);
    }

    /** @param list<string> $pairs */
    private static function encode(string $key, mixed $value, array &$pairs): void
    {
        if ($value === null) {
            return;
        }
        if (is_array($value)) {
            $isList = array_is_list($value);
            foreach ($value as $k => $v) {
                self::encode($isList ? $key . '[]' : $key . '[' . $k . ']', $v, $pairs);
            }

            return;
        }
        if (is_bool($value)) {
            $value = $value ? 'true' : 'false';
        } elseif ($value instanceof \DateTimeInterface) {
            $value = $value->format('Y-m-d\TH:i:s.v\Z');
        }
        $pairs[] = self::encodeKey($key) . '=' . rawurlencode((string) $value);
    }

    private static function encodeKey(string $key): string
    {
        return rawurlencode($key);
    }
}
