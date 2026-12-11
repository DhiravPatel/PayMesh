<?php

declare(strict_types=1);

namespace PayMesh;

/**
 * What a message endpoint receives: one message to send with your SMS or WhatsApp provider.
 * `text` is ready to send as SMS; for WhatsApp use `template` (the kind) and `variables` with an
 * approved template. Deduplicate on the id (also the PayMesh-Event-Id header).
 */
final class CustomerMessagePayload extends PayMeshObject
{
    public function getId(): ?string
    {
        return $this->values['id'] ?? null;
    }

    /** e.g. "payment_link", "receipt", "test". */
    public function getKind(): ?string
    {
        return $this->values['kind'] ?? null;
    }

    /** "sms" or "whatsapp". */
    public function getChannel(): ?string
    {
        return $this->values['channel'] ?? null;
    }

    /** The customer's phone number in international format. */
    public function getTo(): ?string
    {
        return $this->values['to'] ?? null;
    }

    public function getText(): ?string
    {
        return $this->values['text'] ?? null;
    }

    public function getTemplate(): ?string
    {
        return $this->values['template'] ?? null;
    }

    /** @return array<string, string> */
    public function getVariables(): array
    {
        $v = $this->values['variables'] ?? [];

        return is_array($v) ? $v : [];
    }
}
