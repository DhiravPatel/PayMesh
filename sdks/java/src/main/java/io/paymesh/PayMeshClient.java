package io.paymesh;

import io.paymesh.model.PayMeshObject;
import io.paymesh.net.ApiRequestor;
import io.paymesh.net.ApiResponse;
import io.paymesh.net.Sleeper;
import io.paymesh.service.AdminService;
import io.paymesh.service.BatchService;
import io.paymesh.service.CheckoutSessionService;
import io.paymesh.service.CustomerPortalSessionService;
import io.paymesh.service.CustomerService;
import io.paymesh.service.DisputeService;
import io.paymesh.service.EventService;
import io.paymesh.service.InvoiceService;
import io.paymesh.service.MandateService;
import io.paymesh.service.CouponService;
import io.paymesh.service.PlanService;
import io.paymesh.service.SubscriptionService;
import io.paymesh.service.PaymentLinkService;
import io.paymesh.service.PaymentMethodService;
import io.paymesh.service.PaymentPageOrderService;
import io.paymesh.service.PaymentPageService;
import io.paymesh.service.PaymentService;
import io.paymesh.service.QRCodeService;
import io.paymesh.service.RefundService;
import io.paymesh.service.TransferRecipientService;
import io.paymesh.service.TransferService;
import io.paymesh.service.VirtualAccountService;
import java.net.URI;
import java.net.URISyntaxException;
import java.net.http.HttpClient;
import java.time.Duration;
import java.util.LinkedHashMap;
import java.util.Map;

/**
 * PayMesh API client. Thread-safe; create one and reuse it.
 *
 * <pre>{@code
 * PayMeshClient client = PayMeshClient.builder()
 *     .apiKey(System.getenv("PAYMESH_SECRET_KEY"))
 *     .baseUrl("http://localhost:8080")
 *     .build();
 * Payment payment = client.payments().create(PaymentCreateParams.builder()
 *     .amount(250000L).currency("INR").orderId("order_12345")
 *     .paymentMethod(PaymentMethod.upi(UpiFlow.INTENT))
 *     .returnUrl("https://merchant.example/payment-result")
 *     .build());
 * }</pre>
 *
 * <p>Defaults (spec 13.1): {@code PayMesh-Version} {@value #DEFAULT_API_VERSION}, up to 2 retries
 * of connection errors, 409 {@code idempotency_request_in_progress}, 429 and 5xx with the same
 * {@code Idempotency-Key}, and timeouts of 10 s for reads and 30 s for writes.
 *
 * <p>No telemetry is collected; only {@code User-Agent: paymesh-java/<version>} and
 * {@code PayMesh-Client: java/<version>} identify the SDK.
 */
public final class PayMeshClient {
  public static final String VERSION = "0.1.0";
  public static final String DEFAULT_API_VERSION = "2026-12-01";
  public static final String DEFAULT_BASE_URL = "http://localhost:8080";

  private final ApiRequestor requestor;
  private final PaymentService payments;
  private final CheckoutSessionService checkoutSessions;
  private final RefundService refunds;
  private final CustomerService customers;
  private final CustomerPortalSessionService customerPortalSessions;
  private final MandateService mandates;
  private final PlanService plans;
  private final CouponService coupons;
  private final SubscriptionService subscriptions;
  private final InvoiceService invoices;
  private final DisputeService disputes;
  private final EventService events;
  private final PaymentLinkService paymentLinks;
  private final PaymentPageService paymentPages;
  private final PaymentPageOrderService paymentPageOrders;
  private final BatchService batches;
  private final QRCodeService qrCodes;
  private final VirtualAccountService virtualAccounts;
  private final TransferRecipientService transferRecipients;
  private final TransferService transfers;
  private final PaymentMethodService paymentMethods;
  private final AdminService admin;

  private PayMeshClient(Builder b) {
    HttpClient http = b.httpClient;
    if (http == null) {
      HttpClient.Builder hb = HttpClient.newBuilder()
          .connectTimeout(b.connectTimeout)
          .followRedirects(HttpClient.Redirect.NEVER);
      // HTTP/2 via ALPN for https; plain HTTP/1.1 otherwise (no h2c upgrade dance).
      hb.version(b.baseUrl.startsWith("https://") ? HttpClient.Version.HTTP_2 : HttpClient.Version.HTTP_1_1);
      http = hb.build();
    }
    this.requestor = new ApiRequestor(
        b.apiKey,
        b.baseUrl,
        b.apiVersion,
        b.tenant,
        b.maxRetries,
        b.readTimeout,
        b.writeTimeout,
        http,
        b.sleeper,
        b.headers,
        "paymesh-java/" + VERSION,
        "java/" + VERSION);
    this.payments = new PaymentService(requestor);
    this.checkoutSessions = new CheckoutSessionService(requestor);
    this.refunds = new RefundService(requestor);
    this.customers = new CustomerService(requestor);
    this.customerPortalSessions = new CustomerPortalSessionService(requestor);
    this.mandates = new MandateService(requestor);
    this.plans = new PlanService(requestor);
    this.coupons = new CouponService(requestor);
    this.subscriptions = new SubscriptionService(requestor);
    this.invoices = new InvoiceService(requestor);
    this.disputes = new DisputeService(requestor);
    this.events = new EventService(requestor);
    this.paymentLinks = new PaymentLinkService(requestor);
    this.paymentPages = new PaymentPageService(requestor);
    this.paymentPageOrders = new PaymentPageOrderService(requestor);
    this.batches = new BatchService(requestor);
    this.qrCodes = new QRCodeService(requestor);
    this.virtualAccounts = new VirtualAccountService(requestor);
    this.transferRecipients = new TransferRecipientService(requestor);
    this.transfers = new TransferService(requestor);
    this.paymentMethods = new PaymentMethodService(requestor);
    this.admin = new AdminService(requestor);
  }

  public static Builder builder() {
    return new Builder();
  }

  public PaymentService payments() {
    return payments;
  }

  public CheckoutSessionService checkoutSessions() {
    return checkoutSessions;
  }

  public RefundService refunds() {
    return refunds;
  }

  public CustomerService customers() {
    return customers;
  }

  /** Customer portal links ({@code /v1/customer_portal/sessions}). */
  public CustomerPortalSessionService customerPortalSessions() {
    return customerPortalSessions;
  }

  public PlanService plans() {
    return plans;
  }

  public CouponService coupons() {
    return coupons;
  }

  public SubscriptionService subscriptions() {
    return subscriptions;
  }

  public InvoiceService invoices() {
    return invoices;
  }

  public MandateService mandates() {
    return mandates;
  }

  public DisputeService disputes() {
    return disputes;
  }

  public EventService events() {
    return events;
  }

  public PaymentLinkService paymentLinks() {
    return paymentLinks;
  }

  public PaymentPageService paymentPages() {
    return paymentPages;
  }

  public PaymentPageOrderService paymentPageOrders() {
    return paymentPageOrders;
  }

  /** Many payment links or refunds at once ({@code /v1/batches}). */
  public BatchService batches() {
    return batches;
  }

  /** UPI QR codes customers scan to pay ({@code /v1/qr_codes}). */
  public QRCodeService qrCodes() {
    return qrCodes;
  }

  /** Bank account numbers (with IFSC) and UPI IDs customers pay into ({@code /v1/virtual_accounts}). */
  public VirtualAccountService virtualAccounts() {
    return virtualAccounts;
  }

  /** Accounts at the provider that payments can be transferred to ({@code /v1/transfer_recipients}). */
  public TransferRecipientService transferRecipients() {
    return transferRecipients;
  }

  /** Parts of captured payments sent on to recipients: split payments ({@code /v1/transfers}). */
  public TransferService transfers() {
    return transfers;
  }

  public PaymentMethodService paymentMethods() {
    return paymentMethods;
  }

  /** Administration API ({@code /v1/admin}). */
  public AdminService admin() {
    return admin;
  }

  /**
   * Escape hatch for endpoints not wrapped yet, with the same auth, idempotency and retry
   * handling. {@code params} is the query (GET/DELETE) or JSON body.
   */
  public PayMeshObject request(String method, String path, Map<String, Object> params, RequestOptions opts) {
    ApiResponse r = requestor.request(method, path, params, opts == null ? RequestOptions.NONE : opts);
    return PayMeshObject.of(r.jsonBodyOrEmpty(), r);
  }

  /** Builder for {@link PayMeshClient}. */
  public static final class Builder {
    private String apiKey;
    private String baseUrl = DEFAULT_BASE_URL;
    private String apiVersion = DEFAULT_API_VERSION;
    private String tenant;
    private int maxRetries = 2;
    private Duration connectTimeout = Duration.ofSeconds(10);
    private Duration readTimeout = Duration.ofSeconds(10);
    private Duration writeTimeout = Duration.ofSeconds(30);
    private HttpClient httpClient;
    private Sleeper sleeper = Sleeper.DEFAULT;
    private final Map<String, String> headers = new LinkedHashMap<>();
    private boolean allowInsecureHttp;

    /** Secret ({@code sk_...}) or restricted ({@code rk_...}) key. */
    public Builder apiKey(String apiKey) {
      this.apiKey = apiKey;
      return this;
    }

    /**
     * PayMesh host, e.g. {@code https://pay.example.com} (default {@value PayMeshClient#DEFAULT_BASE_URL});
     * routes add {@code /v1}, and a trailing {@code /v1} here is accepted.
     */
    public Builder baseUrl(String baseUrl) {
      this.baseUrl = baseUrl;
      return this;
    }

    /**
     * Allows a plain {@code http://} base URL for a host other than localhost, 127.0.0.1 or ::1 (default false: the secret key
     * would travel in the clear). Only for a trusted network.
     */
    public Builder allowInsecureHttp(boolean allowInsecureHttp) {
      this.allowInsecureHttp = allowInsecureHttp;
      return this;
    }

    /** Pinned {@code PayMesh-Version} (default {@value PayMeshClient#DEFAULT_API_VERSION}). */
    public Builder apiVersion(String apiVersion) {
      this.apiVersion = apiVersion;
      return this;
    }

    /**
     * Default {@code PayMesh-Tenant} for platform keys acting on a sub-tenant (needs the
     * {@code platform:act_as} scope). Overridable per request.
     */
    public Builder tenant(String tenant) {
      this.tenant = tenant;
      return this;
    }

    /** Network retries per call (default 2). */
    public Builder maxRetries(int maxRetries) {
      if (maxRetries < 0) {
        throw new IllegalArgumentException("maxRetries must be >= 0");
      }
      this.maxRetries = maxRetries;
      return this;
    }

    /** TCP connect timeout of the default {@link HttpClient} (default 10 s). */
    public Builder connectTimeout(Duration d) {
      this.connectTimeout = positive(d, "connectTimeout");
      return this;
    }

    /** Timeout for GET requests, response body included (default 10 s). */
    public Builder readTimeout(Duration d) {
      this.readTimeout = positive(d, "readTimeout");
      return this;
    }

    /** Timeout for POST/PATCH/PUT/DELETE requests, response body included (default 30 s). */
    public Builder writeTimeout(Duration d) {
      this.writeTimeout = positive(d, "writeTimeout");
      return this;
    }

    /** Refuses plain http:// for a remote host unless {@code allowInsecureHttp} is set. */
    static void checkInsecureHttp(String baseUrl, boolean allowInsecureHttp) {
      String host;
      try {
        host = new URI(baseUrl.trim()).getHost();
      } catch (URISyntaxException e) {
        throw new IllegalArgumentException("baseUrl must be an http(s) URL", e);
      }
      if (host == null || host.isEmpty()) {
        throw new IllegalArgumentException("baseUrl must be an http(s) URL");
      }
      if (allowInsecureHttp || !baseUrl.startsWith("http://")) {
        return;
      }
      if (!(host.equals("localhost") || host.equals("127.0.0.1") || host.equals("[::1]") || host.equals("::1"))) {
        throw new IllegalArgumentException(
            "baseUrl " + baseUrl + " uses plain http for a remote host; use https (or allowInsecureHttp(true))");
      }
    }

    static Duration positive(Duration d, String name) {
      if (d == null || d.isZero() || d.isNegative()) {
        throw new IllegalArgumentException(name + " must be a positive duration");
      }
      return d;
    }

    /** Custom {@link HttpClient} (proxy, TLS settings…). */
    public Builder httpClient(HttpClient httpClient) {
      this.httpClient = httpClient;
      return this;
    }

    /** Replaces the retry backoff sleeper (tests). */
    public Builder sleeper(Sleeper sleeper) {
      this.sleeper = sleeper;
      return this;
    }

    /** Extra header on every request. */
    public Builder header(String name, String value) {
      this.headers.put(name, value);
      return this;
    }

    public PayMeshClient build() {
      if (apiKey == null || apiKey.isBlank() || apiKey.chars().anyMatch(Character::isWhitespace)) {
        throw new IllegalArgumentException("A PayMesh API key (sk_... or rk_...) is required");
      }
      if (apiKey.startsWith("pk_")) {
        throw new IllegalArgumentException("Publishable keys (pk_...) are for checkout.js only; use a secret or restricted key");
      }
      if (baseUrl == null || !(baseUrl.startsWith("http://") || baseUrl.startsWith("https://"))) {
        throw new IllegalArgumentException("baseUrl must be an http(s) URL");
      }
      checkInsecureHttp(baseUrl, allowInsecureHttp);
      return new PayMeshClient(this);
    }
  }
}
