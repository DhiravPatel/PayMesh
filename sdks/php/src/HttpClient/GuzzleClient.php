<?php

declare(strict_types=1);

namespace PayMesh\HttpClient;

use Psr\Http\Message\RequestInterface;
use Psr\Http\Message\ResponseInterface;

/**
 * Lets the SDK apply per-request timeouts to a Guzzle 7 client.
 *
 * Requests go through Guzzle's send() with the same options its PSR-18 sendRequest() uses (no
 * redirects, HTTP error statuses returned as responses) plus `timeout` and `connect_timeout`.
 * Guzzle reports transport failures, timeouts included, as PSR-18 ClientExceptionInterface.
 */
final class GuzzleClient implements TimeoutAwareClientInterface
{
    private const OPTIONS = ['synchronous' => true, 'allow_redirects' => false, 'http_errors' => false];

    public function __construct(private \GuzzleHttp\ClientInterface $guzzle)
    {
    }

    public function sendRequest(RequestInterface $request): ResponseInterface
    {
        return $this->guzzle->send($request, self::OPTIONS);
    }

    public function sendWithTimeout(RequestInterface $request, float $timeout, float $connectTimeout): ResponseInterface
    {
        return $this->guzzle->send($request, ['timeout' => $timeout, 'connect_timeout' => $connectTimeout] + self::OPTIONS);
    }
}
