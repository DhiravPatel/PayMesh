<?php

declare(strict_types=1);

namespace PayMesh\Exception;

/**
 * Base class for errors returned by (or while talking to) the PayMesh API.
 *
 * PHP's Exception::getCode() is an int, so the PayMesh error code (for example
 * "amount_invalid") is exposed as getErrorCode().
 */
abstract class PayMeshException extends \RuntimeException implements ExceptionInterface
{
    /**
     * @param array<string, mixed>|null $provider
     * @param array<string, mixed>|null $jsonBody
     * @param array<string, mixed>|null $details
     */
    public function __construct(
        string $message,
        private ?string $errorCode = null,
        private ?string $param = null,
        private ?string $requestId = null,
        private bool $retryable = false,
        private ?int $httpStatus = null,
        private ?string $errorType = null,
        private ?string $docUrl = null,
        private ?array $provider = null,
        private ?array $jsonBody = null,
        private ?array $details = null,
        ?\Throwable $previous = null,
    ) {
        parent::__construct($message, 0, $previous);
    }

    /** PayMesh error code, e.g. "amount_invalid" (04 §4.12). */
    public function getErrorCode(): ?string
    {
        return $this->errorCode;
    }

    /** Request parameter the error refers to, if any. */
    public function getParam(): ?string
    {
        return $this->param;
    }

    /** PayMesh request ID (error body or PayMesh-Request-Id header). */
    public function getRequestId(): ?string
    {
        return $this->requestId;
    }

    /** Whether retrying the same request (same Idempotency-Key) may succeed. */
    public function isRetryable(): bool
    {
        return $this->retryable;
    }

    public function getHttpStatus(): ?int
    {
        return $this->httpStatus;
    }

    /** Error type, e.g. "invalid_request_error". */
    public function getErrorType(): ?string
    {
        return $this->errorType;
    }

    public function getDocUrl(): ?string
    {
        return $this->docUrl;
    }

    /** @return array<string, mixed>|null Provider details when the error originated at a provider. */
    public function getProvider(): ?array
    {
        return $this->provider;
    }

    /** @return array<string, mixed>|null error.details (e.g. routing exclusions) */
    public function getDetails(): ?array
    {
        return $this->details;
    }

    /** @return array<string, mixed>|null Decoded response body. */
    public function getJsonBody(): ?array
    {
        return $this->jsonBody;
    }
}
