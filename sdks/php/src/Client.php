<?php

declare(strict_types=1);

namespace PayMesh;

use Http\Discovery\Psr17FactoryDiscovery;
use Http\Discovery\Psr18ClientDiscovery;
use PayMesh\HttpClient\ApiRequestor;
use Psr\Http\Client\ClientInterface;
use Psr\Http\Message\RequestFactoryInterface;
use Psr\Http\Message\StreamFactoryInterface;

/**
 * PayMesh API client.
 *
 *     $paymesh = new \PayMesh\Client(getenv('PAYMESH_SECRET_KEY'), ['base_url' => 'http://localhost:8080']);
 *     $payment = $paymesh->payments->create([...]);
 *
 * Config:
 *  - base_url        string  PayMesh host (default http://localhost:8080). "/v1" is added per route.
 *  - api_version     string  PayMesh-Version header (default 2026-12-01)
 *  - max_retries     int     network retries per call (default 2)
 *  - timeout         float   seconds; applied only when the SDK builds a Guzzle client itself
 *                            (default 30). With your own PSR-18 client, configure timeouts on it.
 *  - http_client     Psr\Http\Client\ClientInterface (default: Guzzle if installed, else discovery)
 *  - request_factory Psr\Http\Message\RequestFactoryInterface
 *  - stream_factory  Psr\Http\Message\StreamFactoryInterface
 *  - headers         array<string,string> extra headers on every request
 *  - sleeper         callable(float $seconds): void  (backoff sleep; for tests)
 *
 * No telemetry is collected; only User-Agent and PayMesh-Client headers identify the SDK.
 */
final class Client
{
    public const VERSION = '0.1.0';
    public const DEFAULT_API_VERSION = '2026-12-01';
    public const DEFAULT_BASE_URL = 'http://localhost:8080';

    public readonly Service\PaymentService $payments;
    public readonly Service\CheckoutSessionService $checkoutSessions;
    public readonly Service\RefundService $refunds;
    public readonly Service\CustomerService $customers;
    public readonly Service\MandateService $mandates;
    public readonly Service\DisputeService $disputes;
    public readonly Service\EventService $events;
    public readonly Service\PaymentLinkService $paymentLinks;
    public readonly Service\PaymentMethodService $paymentMethods;
    public readonly Service\AdminService $admin;

    private ApiRequestor $requestor;

    /** @param array<string, mixed> $config */
    public function __construct(string $apiKey, array $config = [])
    {
        if ($apiKey === '' || preg_match('/\s/', $apiKey)) {
            throw new \InvalidArgumentException('A PayMesh API key (sk_… or rk_…) is required');
        }
        if (str_starts_with($apiKey, 'pk_')) {
            throw new \InvalidArgumentException('Publishable keys (pk_…) are for checkout.js only; use a secret or restricted key');
        }
        $unknown = array_diff(array_keys($config), ['base_url', 'api_version', 'max_retries', 'timeout', 'http_client', 'request_factory', 'stream_factory', 'headers', 'sleeper']);
        if ($unknown !== []) {
            throw new \InvalidArgumentException('Unknown PayMesh client option(s): ' . implode(', ', $unknown));
        }

        $timeout = (float) ($config['timeout'] ?? 30.0);
        $httpClient = $config['http_client'] ?? self::defaultHttpClient($timeout);
        $requestFactory = $config['request_factory'] ?? self::defaultFactory(RequestFactoryInterface::class);
        $streamFactory = $config['stream_factory'] ?? self::defaultFactory(StreamFactoryInterface::class);
        if (!$httpClient instanceof ClientInterface) {
            throw new \InvalidArgumentException('http_client must implement Psr\Http\Client\ClientInterface');
        }

        $this->requestor = new ApiRequestor(
            apiKey: $apiKey,
            baseUrl: (string) ($config['base_url'] ?? self::DEFAULT_BASE_URL),
            apiVersion: (string) ($config['api_version'] ?? self::DEFAULT_API_VERSION),
            maxRetries: max(0, (int) ($config['max_retries'] ?? 2)),
            httpClient: $httpClient,
            requestFactory: $requestFactory,
            streamFactory: $streamFactory,
            userAgent: sprintf('paymesh-php/%s PHP/%s', self::VERSION, PHP_VERSION),
            clientHeader: 'paymesh-php/' . self::VERSION,
            defaultHeaders: $config['headers'] ?? [],
            sleeper: $config['sleeper'] ?? null,
        );

        $this->payments = new Service\PaymentService($this->requestor);
        $this->checkoutSessions = new Service\CheckoutSessionService($this->requestor);
        $this->refunds = new Service\RefundService($this->requestor);
        $this->customers = new Service\CustomerService($this->requestor);
        $this->mandates = new Service\MandateService($this->requestor);
        $this->disputes = new Service\DisputeService($this->requestor);
        $this->events = new Service\EventService($this->requestor);
        $this->paymentLinks = new Service\PaymentLinkService($this->requestor);
        $this->paymentMethods = new Service\PaymentMethodService($this->requestor);
        $this->admin = new Service\AdminService($this->requestor);
    }

    /**
     * Escape hatch for endpoints not yet wrapped: same auth, idempotency and retry handling.
     *
     * @param array<string, mixed>|null $params
     * @param array<string, mixed> $opts
     */
    public function request(string $method, string $path, ?array $params = null, array $opts = []): PayMeshObject
    {
        [$body, $response] = $this->requestor->request($method, $path, $params, $opts);

        return PayMeshObject::constructFrom($body, $response);
    }

    private static function defaultHttpClient(float $timeout): ClientInterface
    {
        if (class_exists(\GuzzleHttp\Client::class)) {
            // Explicit timeouts (spec 13.1 §5); Guzzle's client implements PSR-18.
            return new \GuzzleHttp\Client(['timeout' => $timeout, 'connect_timeout' => min(10.0, $timeout), 'http_errors' => false]);
        }
        if (!class_exists(Psr18ClientDiscovery::class)) {
            throw new \LogicException('No PSR-18 client: install guzzlehttp/guzzle or pass the http_client option');
        }

        return Psr18ClientDiscovery::find();
    }

    /**
     * @template T of object
     * @param class-string<T> $interface
     * @return T
     */
    private static function defaultFactory(string $interface): object
    {
        if (class_exists(\GuzzleHttp\Psr7\HttpFactory::class)) {
            /** @var T */
            return new \GuzzleHttp\Psr7\HttpFactory();
        }
        if (!class_exists(Psr17FactoryDiscovery::class)) {
            throw new \LogicException('No PSR-17 factory: install guzzlehttp/psr7 or nyholm/psr7, or pass request_factory/stream_factory');
        }

        /** @var T */
        return $interface === RequestFactoryInterface::class
            ? Psr17FactoryDiscovery::findRequestFactory()
            : Psr17FactoryDiscovery::findStreamFactory();
    }
}
