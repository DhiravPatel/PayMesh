<?php

declare(strict_types=1);

namespace PayMesh\HttpClient;

use Psr\Http\Client\ClientExceptionInterface;
use Psr\Http\Client\ClientInterface;
use Psr\Http\Message\RequestInterface;
use Psr\Http\Message\ResponseInterface;

/**
 * A PSR-18 client that can apply a timeout to a single request.
 *
 * PSR-18 has no timeout parameter, so the SDK sends every request through sendWithTimeout() when
 * the configured client implements this interface. That is how the default timeouts (10 s for
 * reads, 30 s for writes, spec 13.1) and per-request overrides take effect. Guzzle 7 clients are
 * wrapped in {@see GuzzleClient} automatically. With any other PSR-18 client, configure timeouts
 * on that client yourself.
 */
interface TimeoutAwareClientInterface extends ClientInterface
{
    /**
     * Sends the request like sendRequest() (no redirects followed, error statuses returned as
     * responses), failing once the whole exchange takes longer than $timeout seconds.
     *
     * @param float $timeout seconds for the whole exchange, response body included
     * @param float $connectTimeout seconds to establish the connection
     * @throws ClientExceptionInterface on transport failures, including timeouts
     */
    public function sendWithTimeout(RequestInterface $request, float $timeout, float $connectTimeout): ResponseInterface;
}
