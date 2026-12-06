<?php

declare(strict_types=1);

namespace PayMesh\Tests;

use Nyholm\Psr7\Factory\Psr17Factory;
use PayMesh\Client;

abstract class TestCase extends \PHPUnit\Framework\TestCase
{
    protected MockHttpClient $http;

    /** @var list<float> */
    protected array $sleeps = [];

    protected function client(array $config = []): Client
    {
        $this->http = new MockHttpClient();
        $this->sleeps = [];
        $factory = new Psr17Factory();

        return new Client('sk_test_123', $config + [
            'base_url' => 'https://paymesh.test/',
            'http_client' => $this->http,
            'request_factory' => $factory,
            'stream_factory' => $factory,
            'sleeper' => function (float $s): void {
                $this->sleeps[] = $s;
            },
        ]);
    }

    protected static function payment(array $over = []): array
    {
        return $over + [
            'id' => 'pay_01',
            'object' => 'payment',
            'status' => 'requires_customer_action',
            'amount' => 250000,
            'currency' => 'INR',
            'next_action' => ['type' => 'upi_intent', 'upi_intent' => ['intent_url' => 'upi://pay?pa=x']],
        ];
    }
}
