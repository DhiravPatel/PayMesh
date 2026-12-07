<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use Nyholm\Psr7\Response;
use PayMesh\HttpClient\TimeoutAwareClientInterface;
use Psr\Http\Client\ClientExceptionInterface;
use Psr\Http\Client\NetworkExceptionInterface;
use Psr\Http\Message\RequestInterface;
use Psr\Http\Message\ResponseInterface;

/**
 * Scripted PSR-18 client: returns queued responses (or throws queued exceptions) and records
 * requests and the per-request timeouts the SDK asked for.
 */
final class MockHttpClient implements TimeoutAwareClientInterface
{
    /** @var list<RequestInterface> */
    public array $requests = [];

    /** @var list<array{float, float}> [timeout, connectTimeout] of each sendWithTimeout() call */
    public array $timeouts = [];

    /** @var list<ResponseInterface|\Throwable> */
    private array $queue = [];

    public function queueJson(int $status, mixed $body, array $headers = []): self
    {
        $this->queue[] = new Response($status, ['Content-Type' => 'application/json', 'PayMesh-Request-Id' => 'req_hdr'] + $headers, json_encode($body));

        return $this;
    }

    public function queueError(int $status, string $type, string $code, array $extra = [], array $headers = []): self
    {
        return $this->queueJson($status, ['error' => ['type' => $type, 'code' => $code, 'message' => "msg {$code}"] + $extra], $headers);
    }

    public function queueNetworkError(): self
    {
        $this->queue[] = new class ('connection refused') extends \RuntimeException implements NetworkExceptionInterface {
            public function getRequest(): RequestInterface
            {
                throw new \LogicException('not needed');
            }
        };

        return $this;
    }

    /** A PSR-18 client exception that is not a NetworkExceptionInterface (Guzzle's RequestException on a reset). */
    public function queueClientError(): self
    {
        $this->queue[] = new class ('cURL error 56: Recv failure: Connection reset by peer') extends \RuntimeException implements ClientExceptionInterface {
        };

        return $this;
    }

    public function queueResponse(int $status, string $body, array $headers = []): self
    {
        $this->queue[] = new Response($status, ['PayMesh-Request-Id' => 'req_hdr'] + $headers, $body);

        return $this;
    }

    public function sendWithTimeout(RequestInterface $request, float $timeout, float $connectTimeout): ResponseInterface
    {
        $this->timeouts[] = [$timeout, $connectTimeout];

        return $this->sendRequest($request);
    }

    public function sendRequest(RequestInterface $request): ResponseInterface
    {
        $this->requests[] = $request;
        $next = array_shift($this->queue);
        if ($next === null) {
            throw new \LogicException('No response queued for ' . $request->getMethod() . ' ' . $request->getUri());
        }
        if ($next instanceof \Throwable) {
            throw $next;
        }

        return $next;
    }
}
