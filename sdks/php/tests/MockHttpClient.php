<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use Nyholm\Psr7\Response;
use Psr\Http\Client\ClientInterface;
use Psr\Http\Client\NetworkExceptionInterface;
use Psr\Http\Message\RequestInterface;
use Psr\Http\Message\ResponseInterface;

/** Scripted PSR-18 client: returns queued responses (or throws queued exceptions) and records requests. */
final class MockHttpClient implements ClientInterface
{
    /** @var list<RequestInterface> */
    public array $requests = [];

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
