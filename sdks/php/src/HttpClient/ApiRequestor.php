<?php

declare(strict_types=1);

namespace PayMesh\HttpClient;

use PayMesh\ApiResponse;
use PayMesh\Exception\ApiException;
use PayMesh\Exception\AuthenticationException;
use PayMesh\Exception\ConnectionException;
use PayMesh\Exception\IdempotencyException;
use PayMesh\Exception\InvalidRequestException;
use PayMesh\Exception\PayMeshException;
use PayMesh\Exception\PaymentException;
use PayMesh\Exception\PermissionException;
use PayMesh\Exception\RateLimitException;
use PayMesh\Util\Query;
use PayMesh\Util\Uuid;
use Psr\Http\Client\ClientExceptionInterface;
use Psr\Http\Client\ClientInterface;
use Psr\Http\Message\RequestFactoryInterface;
use Psr\Http\Message\RequestInterface;
use Psr\Http\Message\ResponseInterface;
use Psr\Http\Message\StreamFactoryInterface;

/**
 * Sends requests with authentication, versioning, idempotency keys, timeouts and retries (spec 13.1).
 *
 * Retry policy: only connection errors (any PSR-18 ClientExceptionInterface: no HTTP response was
 * received, timeouts included), 409 idempotency_request_in_progress, 429 and 5xx are retried, at
 * most `max_retries` (default 2) times, with exponential backoff and full jitter (0.5 s base, 8 s
 * cap), honouring a Retry-After of up to 60 s. Every retry of a call reuses the same
 * Idempotency-Key and body. Other 4xx responses are never retried.
 *
 * Timeouts: 10 s for GET, 30 s for other methods, or the per-request `timeout` option, applied
 * per attempt when the HTTP client implements TimeoutAwareClientInterface (Guzzle is wrapped
 * automatically by Client).
 *
 * @internal
 */
final class ApiRequestor
{
    private const IDEMPOTENCY_CODES = [
        'idempotency_key_required',
        'idempotency_key_reused',
        'idempotency_request_in_progress',
    ];
    private const MUTATING = ['POST', 'PATCH', 'PUT', 'DELETE'];
    private const BASE_DELAY = 0.5;
    private const MAX_DELAY = 8.0;
    private const MAX_RETRY_AFTER = 60.0;
    private const MAX_CONNECT_TIMEOUT = 10.0;
    /** IMF-fixdate (RFC 9110 §5.6.7), e.g. "Fri, 04 Dec 2026 00:00:05 GMT". */
    private const HTTP_DATE = 'D, d M Y H:i:s \G\M\T';

    /** @var callable(float): void */
    private $sleeper;

    /**
     * @param array<string, string> $defaultHeaders
     * @param callable(float): void|null $sleeper receives seconds to wait (tests inject a recorder)
     */
    public function __construct(
        private string $apiKey,
        private string $baseUrl,
        private string $apiVersion,
        private int $maxRetries,
        private ClientInterface $httpClient,
        private RequestFactoryInterface $requestFactory,
        private StreamFactoryInterface $streamFactory,
        private string $userAgent,
        private string $clientHeader,
        private array $defaultHeaders = [],
        ?callable $sleeper = null,
        private float $readTimeout = 10.0,
        private float $writeTimeout = 30.0,
        private ?string $tenant = null,
    ) {
        $this->baseUrl = self::normaliseBaseUrl($baseUrl);
        $this->sleeper = $sleeper ?? static function (float $seconds): void {
            if ($seconds > 0) {
                usleep((int) round($seconds * 1_000_000));
            }
        };
    }

    /** Strips trailing slashes and a trailing "/v1": every route already starts with /v1. */
    public static function normaliseBaseUrl(string $url): string
    {
        $url = rtrim(trim($url), '/');

        return str_ends_with($url, '/v1') ? substr($url, 0, -3) : $url;
    }

    /**
     * @param array<string, mixed>|null $params query (GET/DELETE) or JSON body (POST/PATCH/PUT)
     * @param array<string, mixed> $opts idempotency_key, api_version, tenant, timeout, headers, expand, max_retries, raw
     * @return array{0: array<string, mixed>, 1: ApiResponse}
     */
    public function request(string $method, string $path, ?array $params = null, array $opts = []): array
    {
        $method = strtoupper($method);
        $query = [];
        $body = null;
        $params ??= [];
        if (isset($opts['expand'])) {
            $query['expand'] = array_values((array) $opts['expand']);
        }
        if ($method === 'GET' || $method === 'DELETE') {
            $query = $params + $query;
        } else {
            // POST/PUT/PATCH always carry a JSON object ("{}" when there are no params).
            $body = json_encode($params === [] ? new \stdClass() : $params, JSON_THROW_ON_ERROR | JSON_UNESCAPED_SLASHES | JSON_UNESCAPED_UNICODE);
        }

        return $this->send($method, $path, $query, $body, 'application/json', $opts);
    }

    /**
     * multipart/form-data upload (POST /v1/admin/files).
     *
     * @param array<string, string> $fields
     * @param array<string, mixed> $opts
     * @return array{0: array<string, mixed>, 1: ApiResponse}
     */
    public function requestMultipart(string $path, array $fields, string $fileField, string $fileName, string $contents, string $contentType, array $opts = []): array
    {
        $boundary = 'paymesh-' . bin2hex(random_bytes(12));
        $body = '';
        foreach ($fields as $name => $value) {
            $body .= "--{$boundary}\r\nContent-Disposition: form-data; name=\"" . self::quote($name) . "\"\r\n\r\n{$value}\r\n";
        }
        $body .= "--{$boundary}\r\nContent-Disposition: form-data; name=\"" . self::quote($fileField) . '"; filename="'
            . self::quote($fileName) . "\"\r\nContent-Type: {$contentType}\r\n\r\n{$contents}\r\n--{$boundary}--\r\n";

        return $this->send('POST', $path, [], $body, 'multipart/form-data; boundary=' . $boundary, $opts);
    }

    /**
     * @param array<string, mixed> $query
     * @param array<string, mixed> $opts
     * @return array{0: array<string, mixed>, 1: ApiResponse}
     */
    private function send(string $method, string $path, array $query, ?string $body, string $contentType, array $opts): array
    {
        $url = $this->baseUrl . $path;
        $qs = Query::build($query);
        if ($qs !== '') {
            $url .= (str_contains($url, '?') ? '&' : '?') . $qs;
        }
        $idempotencyKey = $opts['idempotency_key'] ?? (in_array($method, self::MUTATING, true) ? Uuid::v4() : null);
        $maxRetries = max(0, (int) ($opts['max_retries'] ?? $this->maxRetries));
        $timeout = isset($opts['timeout']) ? (float) $opts['timeout'] : ($method === 'GET' ? $this->readTimeout : $this->writeTimeout);
        if (!($timeout > 0)) {
            throw new \InvalidArgumentException('timeout must be a positive number of seconds');
        }

        for ($attempt = 0; ; $attempt++) {
            $request = $this->buildRequest($method, $url, $body, $contentType, $idempotencyKey, $opts);
            try {
                $response = $this->httpClient instanceof TimeoutAwareClientInterface
                    ? $this->httpClient->sendWithTimeout($request, $timeout, min(self::MAX_CONNECT_TIMEOUT, $timeout))
                    : $this->httpClient->sendRequest($request);
            } catch (ClientExceptionInterface $e) {
                // No HTTP response (refused, reset, DNS, timeout...). PSR-18 clients differ in how
                // they classify these (Guzzle reports a reset mid-response as a RequestException),
                // so every PSR-18 client exception is a connection error, retried with the same key.
                if ($attempt < $maxRetries) {
                    ($this->sleeper)($this->backoff($attempt));
                    continue;
                }
                throw new ConnectionException(
                    sprintf('Could not connect to PayMesh (%s %s): %s', $method, $path, $e->getMessage()),
                    errorCode: 'connection_error',
                    retryable: true,
                    previous: $e,
                );
            }

            $status = $response->getStatusCode();
            $raw = (string) $response->getBody();
            $apiResponse = new ApiResponse($status, $response->getHeaders(), $raw);
            $decoded = $raw === '' ? [] : json_decode($raw, true);

            if ($status >= 200 && $status < 300) {
                if (!empty($opts['raw'])) {
                    return [[], $apiResponse]; // binary download: caller reads $apiResponse->body
                }
                if (!is_array($decoded)) {
                    if ($raw === '') {
                        return [[], $apiResponse];
                    }
                    throw new ApiException('Invalid JSON in PayMesh response', errorCode: 'invalid_response', requestId: $apiResponse->requestId(), httpStatus: $status);
                }

                return [$decoded, $apiResponse];
            }

            $error = is_array($decoded) && isset($decoded['error']) && is_array($decoded['error']) ? $decoded['error'] : [];
            if ($attempt < $maxRetries && $this->shouldRetry($status, $error)) {
                ($this->sleeper)($this->retryAfter($response) ?? $this->backoff($attempt));
                continue;
            }

            throw self::errorFromResponse($status, is_array($decoded) ? $decoded : null, $error, $apiResponse);
        }
    }

    /** @param array<string, mixed> $opts */
    private function buildRequest(string $method, string $url, ?string $body, string $contentType, ?string $idempotencyKey, array $opts): RequestInterface
    {
        $request = $this->requestFactory->createRequest($method, $url)
            ->withHeader('Authorization', 'Bearer ' . $this->apiKey)
            ->withHeader('Accept', 'application/json')
            ->withHeader('PayMesh-Version', (string) ($opts['api_version'] ?? $this->apiVersion))
            ->withHeader('User-Agent', $this->userAgent)
            ->withHeader('PayMesh-Client', $this->clientHeader);
        $tenant = $opts['tenant'] ?? $this->tenant;
        if ($tenant !== null && $tenant !== '') {
            $request = $request->withHeader('PayMesh-Tenant', (string) $tenant);
        }
        foreach (($opts['headers'] ?? []) + $this->defaultHeaders as $name => $value) {
            $request = $request->withHeader((string) $name, (string) $value);
        }
        if ($idempotencyKey !== null) {
            $request = $request->withHeader('Idempotency-Key', (string) $idempotencyKey);
        }
        if ($body !== null) {
            $request = $request->withHeader('Content-Type', $contentType)
                ->withBody($this->streamFactory->createStream($body));
        }

        return $request;
    }

    /** @param array<string, mixed> $error */
    private function shouldRetry(int $status, array $error): bool
    {
        return $status === 429
            || $status >= 500
            || ($status === 409 && ($error['code'] ?? null) === 'idempotency_request_in_progress');
    }

    private function backoff(int $attempt): float
    {
        return self::backoffDelay($attempt, mt_rand() / (mt_getrandmax() + 1));
    }

    /** Exponential backoff with full jitter: $random (in [0, 1)) × min(8 s, 0.5 s × 2^attempt). */
    public static function backoffDelay(int $attempt, float $random): float
    {
        return $random * min(self::MAX_DELAY, self::BASE_DELAY * (2 ** min(max($attempt, 0), 20)));
    }

    private function retryAfter(ResponseInterface $response): ?float
    {
        return self::parseRetryAfter($response->getHeaderLine('Retry-After'), time());
    }

    /**
     * Retry-After (delta-seconds or HTTP-date) in seconds; null when absent, malformed or longer
     * than 60 s, in which case the jittered backoff is used instead.
     */
    public static function parseRetryAfter(string $value, int $now): ?float
    {
        $value = trim($value);
        if ($value === '') {
            return null;
        }
        if (preg_match('/^\d{1,9}(\.\d+)?$/', $value) === 1) {
            $seconds = (float) $value;
        } else {
            $at = \DateTimeImmutable::createFromFormat(self::HTTP_DATE, $value, new \DateTimeZone('UTC'));
            if ($at === false) {
                return null;
            }
            $seconds = max(0.0, (float) ($at->getTimestamp() - $now));
        }

        return $seconds > self::MAX_RETRY_AFTER ? null : $seconds;
    }

    /**
     * Maps the error envelope (04 §4.2) to a typed exception.
     *
     * @param array<string, mixed>|null $body
     * @param array<string, mixed> $error
     */
    public static function errorFromResponse(int $status, ?array $body, array $error, ApiResponse $response): PayMeshException
    {
        $code = isset($error['code']) ? (string) $error['code'] : null;
        $type = isset($error['type']) ? (string) $error['type'] : null;
        $retryable = isset($error['retryable'])
            ? (bool) $error['retryable']
            : ($status === 429 || $status >= 500 || $code === 'idempotency_request_in_progress');

        $class = match (true) {
            in_array($code, self::IDEMPOTENCY_CODES, true) => IdempotencyException::class,
            $status === 401 || $type === 'authentication_error' => AuthenticationException::class,
            $status === 403 || $type === 'permission_error' => PermissionException::class,
            $status === 429 || $type === 'rate_limit_error' => RateLimitException::class,
            $status === 402 || $type === 'payment_error' => PaymentException::class,
            $type === 'invalid_request_error' || in_array($status, [400, 404, 409, 413, 422], true) => InvalidRequestException::class,
            default => ApiException::class,
        };

        return new $class(
            isset($error['message']) ? (string) $error['message'] : "PayMesh API error (HTTP {$status})",
            errorCode: $code,
            param: isset($error['param']) ? (string) $error['param'] : null,
            requestId: isset($error['request_id']) ? (string) $error['request_id'] : $response->requestId(),
            retryable: $retryable,
            httpStatus: $status,
            errorType: $type,
            docUrl: isset($error['doc_url']) ? (string) $error['doc_url'] : null,
            provider: isset($error['provider']) && is_array($error['provider']) ? $error['provider'] : null,
            jsonBody: $body,
            details: isset($error['details']) && is_array($error['details']) ? $error['details'] : null,
        );
    }

    private static function quote(string $s): string
    {
        return str_replace(['"', "\r", "\n"], ['%22', '', ''], $s);
    }
}
