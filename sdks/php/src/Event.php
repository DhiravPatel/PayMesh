<?php

declare(strict_types=1);

namespace PayMesh;

/**
 * Event envelope (07 §7.2.1). Deduplicate on $event->id; compare $event->sequence per object.
 */
final class Event extends PayMeshObject
{
    public function getId(): ?string
    {
        return $this->values['id'] ?? null;
    }

    /** e.g. "payment.succeeded". Unknown types may appear in newer API versions. */
    public function getType(): ?string
    {
        return $this->values['type'] ?? null;
    }

    /** The object the event is about (payment, refund, …). */
    public function getDataObject(): ?PayMeshObject
    {
        $obj = $this->values['data']['object'] ?? null;

        return is_array($obj) ? new PayMeshObject($obj) : null;
    }
}
