<?php

declare(strict_types=1);

namespace PayMesh;

use Http\Discovery\Psr17FactoryDiscovery;
use Http\Discovery\Psr18ClientDiscovery;
use PayMesh\HttpClient\ApiRequestor;
use PayMesh\HttpClient\GuzzleClient;
use PayMesh\HttpClient\TimeoutAwareClientInterface;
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
 *  - base_url        string  PayMesh host (default http://localhost:8080). "/v1" is added per route;
 *                            a trailing "/v1" here is accepted.
 *  - api_version     string  PayMesh-Version header (default 2026-12-01)
 *  - tenant          string  default PayMesh-Tenant (platform keys acting on a sub-tenant)
 *  - max_retries     int     network retries per call (default 2)
 *  - read_timeout    float   seconds per attempt for GET requests (default 10)
 *  - write_timeout   float   seconds per attempt for POST/PUT/PATCH/DELETE (default 30)
 *  - timeout         float   sets read_timeout and write_timeout to one value
 *  - http_client     Psr\Http\Client\ClientInterface (default: Guzzle 7 if installed, else discovery)
 *  - request_factory Psr\Http\Message\RequestFactoryInterface
 *  - stream_factory  Psr\Http\Message\StreamFactoryInterface
 *  - headers         array<string,string> extra headers on every request
 *  - sleeper         callable(float $seconds): void  (backoff sleep; for tests)
 *  - allow_insecure_http bool  allow a plain http:// base_url for a host other than localhost,
 *                            127.0.0.1 or ::1 (default false: the secret key would travel in the clear)
 *
 * Timeouts are applied per request when the HTTP client is Guzzle 7 (the default when installed,
 * or your own Guzzle client) or implements PayMesh\HttpClient\TimeoutAwareClientInterface. PSR-18
 * itself has no timeout API, so any other client must be configured with its own timeouts.
 *
 * No telemetry is collected; only `User-Agent: paymesh-php/<version>` and
 * `PayMesh-Client: php/<version>` identify the SDK.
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
    public readonly Service\CustomerPortalSessionService $customerPortalSessions;
    public readonly Service\MandateService $mandates;
    public readonly Service\PlanService $plans;
    public readonly Service\CouponService $coupons;
    public readonly Service\SubscriptionService $subscriptions;
    public readonly Service\InvoiceService $invoices;
    public readonly Service\DisputeService $disputes;
    public readonly Service\EventService $events;
    public readonly Service\PaymentLinkService $paymentLinks;
    public readonly Service\PaymentPageService $paymentPages;
    public readonly Service\PaymentPageOrderService $paymentPageOrders;
    public readonly Service\BatchService $batches;
    /** UPI QR codes customers scan to pay. */
    public readonly Service\QRCodeService $qrCodes;
    /** Bank account numbers (with IFSC) and UPI IDs customers pay into. */
    public readonly Service\VirtualAccountService $virtualAccounts;
    /** Accounts at the provider that payments can be transferred to (Razorpay Route linked accounts). */
    public readonly Service\TransferRecipientService $transferRecipients;
    /** Parts of captured payments sent on to recipient accounts (split payments). */
    public readonly Service\TransferService $transfers;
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
        $unknown = array_diff(array_keys($config), ['base_url', 'api_version', 'tenant', 'max_retries', 'timeout', 'read_timeout', 'write_timeout', 'http_client', 'request_factory', 'stream_factory', 'headers', 'sleeper', 'allow_insecure_http']);
        if ($unknown !== []) {
            throw new \InvalidArgumentException('Unknown PayMesh client option(s): ' . implode(', ', $unknown));
        }

        $baseUrl = (string) ($config['base_url'] ?? self::DEFAULT_BASE_URL);
        self::checkBaseUrl($baseUrl, (bool) ($config['allow_insecure_http'] ?? false));
        $timeout = isset($config['timeout']) ? self::seconds($config['timeout'], 'timeout') : null;
        $readTimeout = self::seconds($config['read_timeout'] ?? $timeout ?? 10.0, 'read_timeout');
        $writeTimeout = self::seconds($config['write_timeout'] ?? $timeout ?? 30.0, 'write_timeout');
        $httpClient = $config['http_client'] ?? self::defaultHttpClient();
        $requestFactory = $config['request_factory'] ?? self::defaultFactory(RequestFactoryInterface::class);
        $streamFactory = $config['stream_factory'] ?? self::defaultFactory(StreamFactoryInterface::class);
        if ($httpClient instanceof \GuzzleHttp\ClientInterface && $httpClient instanceof ClientInterface
            && !$httpClient instanceof TimeoutAwareClientInterface) {
            $httpClient = new GuzzleClient($httpClient); // Guzzle 7: so per-request timeouts apply
        }
        if (!$httpClient instanceof ClientInterface) {
            throw new \InvalidArgumentException('http_client must implement Psr\Http\Client\ClientInterface');
        }

        $this->requestor = new ApiRequestor(
            apiKey: $apiKey,
            baseUrl: $baseUrl,
            apiVersion: (string) ($config['api_version'] ?? self::DEFAULT_API_VERSION),
            maxRetries: max(0, (int) ($config['max_retries'] ?? 2)),
            httpClient: $httpClient,
            requestFactory: $requestFactory,
            streamFactory: $streamFactory,
            userAgent: 'paymesh-php/' . self::VERSION,
            clientHeader: 'php/' . self::VERSION,
            defaultHeaders: $config['headers'] ?? [],
            sleeper: $config['sleeper'] ?? null,
            readTimeout: $readTimeout,
            writeTimeout: $writeTimeout,
            tenant: isset($config['tenant']) ? (string) $config['tenant'] : null,
        );

        $this->payments = new Service\PaymentService($this->requestor);
        $this->checkoutSessions = new Service\CheckoutSessionService($this->requestor);
        $this->refunds = new Service\RefundService($this->requestor);
        $this->customers = new Service\CustomerService($this->requestor);
        $this->customerPortalSessions = new Service\CustomerPortalSessionService($this->requestor);
        $this->mandates = new Service\MandateService($this->requestor);
        $this->plans = new Service\PlanService($this->requestor);
        $this->coupons = new Service\CouponService($this->requestor);
        $this->subscriptions = new Service\SubscriptionService($this->requestor);
        $this->invoices = new Service\InvoiceService($this->requestor);
        $this->disputes = new Service\DisputeService($this->requestor);
        $this->events = new Service\EventService($this->requestor);
        $this->paymentLinks = new Service\PaymentLinkService($this->requestor);
        $this->paymentPages = new Service\PaymentPageService($this->requestor);
        $this->paymentPageOrders = new Service\PaymentPageOrderService($this->requestor);
        $this->batches = new Service\BatchService($this->requestor);
        $this->qrCodes = new Service\QRCodeService($this->requestor);
        $this->virtualAccounts = new Service\VirtualAccountService($this->requestor);
        $this->transferRecipients = new Service\TransferRecipientService($this->requestor);
        $this->transfers = new Service\TransferService($this->requestor);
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

    /** Refuses plain http:// for a remote host unless allow_insecure_http is set. */
    private static function checkBaseUrl(string $url, bool $allowInsecureHttp): void
    {
        $parts = parse_url(trim($url));
        $scheme = is_array($parts) ? strtolower((string) ($parts['scheme'] ?? '')) : '';
        $host = is_array($parts) ? strtolower((string) ($parts['host'] ?? '')) : '';
        if (!in_array($scheme, ['http', 'https'], true) || $host === '') {
            throw new \InvalidArgumentException("Invalid PayMesh base_url: {$url}");
        }
        if ($scheme === 'http' && !$allowInsecureHttp && !in_array($host, ['localhost', '127.0.0.1', '[::1]', '::1'], true)) {
            throw new \InvalidArgumentException(
                "PayMesh base_url {$url} uses plain http for a remote host; use https (or allow_insecure_http)"
            );
        }
    }

    private static function seconds(mixed $value, string $option): float
    {
        if (!is_numeric($value) || !((float) $value > 0)) {
            throw new \InvalidArgumentException("{$option} must be a positive number of seconds");
        }

        return (float) $value;
    }

    private static function defaultHttpClient(): ClientInterface
    {
        // Guzzle 7 implements PSR-18; the GuzzleClient wrapper applies the SDK's per-request timeouts.
        if (class_exists(\GuzzleHttp\Client::class) && is_subclass_of(\GuzzleHttp\Client::class, ClientInterface::class)) {
            return new GuzzleClient(new \GuzzleHttp\Client());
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
