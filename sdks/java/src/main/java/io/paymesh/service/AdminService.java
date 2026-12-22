package io.paymesh.service;

import com.fasterxml.jackson.databind.node.NullNode;
import io.paymesh.PagedList;
import io.paymesh.RequestOptions;
import io.paymesh.model.AnalyticsBreakdown;
import io.paymesh.model.AnalyticsBreakdownDimension;
import io.paymesh.model.AnalyticsCustomers;
import io.paymesh.model.AnalyticsFunnel;
import io.paymesh.model.AnalyticsRevenue;
import io.paymesh.model.CustomerMessage;
import io.paymesh.model.DeletedObject;
import io.paymesh.model.MessageEndpoint;
import io.paymesh.model.MessageEndpointTest;
import io.paymesh.model.MrrMovement;
import io.paymesh.model.MrrMovementKind;
import io.paymesh.model.PayMeshObject;
import io.paymesh.model.ReportRecipient;
import io.paymesh.model.ReportRun;
import io.paymesh.model.ReportSchedule;
import io.paymesh.model.SubscriptionMetrics;
import io.paymesh.net.ApiRequestor;
import io.paymesh.net.ApiResponse;
import java.util.LinkedHashMap;
import java.util.Map;

/**
 * Administration API ({@code /v1/admin}, spec 04 §4.11). Requires a key with the relevant scopes.
 * Admin objects are returned untyped as {@link PayMeshObject} (subscription metrics and MRR
 * movements are typed); request bodies are maps with snake_case keys, exactly as documented in
 * the API reference.
 */
public final class AdminService {
  private final Adapters adapters;
  private final Connections connections;
  private final RoutingPolicies routingPolicies;
  private final Routing routing;
  private final Risk risk;
  private final WebhookEndpoints webhookEndpoints;
  private final Alerts alerts;
  private final AlertChannels alertChannels;
  private final MessageEndpoints messageEndpoints;
  private final CustomerMessages customerMessages;
  private final ReportSchedules reportSchedules;
  private final Events events;
  private final Reconciliation reconciliation;
  private final Analytics analytics;
  private final ApiKeys apiKeys;
  private final Users users;
  private final Tenants tenants;
  private final Audit audit;
  private final Exports exports;
  private final RequestLogs requestLogs;
  private final Sandbox sandbox;
  private final License license;
  private final GoLive goLive;
  private final Files files;

  public AdminService(ApiRequestor requestor) {
    this.adapters = new Adapters(requestor);
    this.connections = new Connections(requestor);
    this.routingPolicies = new RoutingPolicies(requestor);
    this.routing = new Routing(requestor);
    this.risk = new Risk(requestor);
    this.webhookEndpoints = new WebhookEndpoints(requestor);
    this.alerts = new Alerts(requestor);
    this.alertChannels = new AlertChannels(requestor);
    this.messageEndpoints = new MessageEndpoints(requestor);
    this.customerMessages = new CustomerMessages(requestor);
    this.reportSchedules = new ReportSchedules(requestor);
    this.events = new Events(requestor);
    this.reconciliation = new Reconciliation(requestor);
    this.analytics = new Analytics(requestor);
    this.apiKeys = new ApiKeys(requestor);
    this.users = new Users(requestor);
    this.tenants = new Tenants(requestor);
    this.audit = new Audit(requestor);
    this.exports = new Exports(requestor);
    this.requestLogs = new RequestLogs(requestor);
    this.sandbox = new Sandbox(requestor);
    this.license = new License(requestor);
    this.goLive = new GoLive(requestor);
    this.files = new Files(requestor);
  }

  public Adapters adapters() {
    return adapters;
  }

  public Connections connections() {
    return connections;
  }

  public RoutingPolicies routingPolicies() {
    return routingPolicies;
  }

  public Routing routing() {
    return routing;
  }

  public Risk risk() {
    return risk;
  }

  public WebhookEndpoints webhookEndpoints() {
    return webhookEndpoints;
  }

  public Alerts alerts() {
    return alerts;
  }

  public AlertChannels alertChannels() {
    return alertChannels;
  }

  public MessageEndpoints messageEndpoints() {
    return messageEndpoints;
  }

  public CustomerMessages customerMessages() {
    return customerMessages;
  }

  public ReportSchedules reportSchedules() {
    return reportSchedules;
  }

  public Events events() {
    return events;
  }

  public Reconciliation reconciliation() {
    return reconciliation;
  }

  public Analytics analytics() {
    return analytics;
  }

  public ApiKeys apiKeys() {
    return apiKeys;
  }

  public Users users() {
    return users;
  }

  public Tenants tenants() {
    return tenants;
  }

  public Audit audit() {
    return audit;
  }

  public Exports exports() {
    return exports;
  }

  public RequestLogs requestLogs() {
    return requestLogs;
  }

  public Sandbox sandbox() {
    return sandbox;
  }

  public License license() {
    return license;
  }

  /** The go-live report. */
  public GoLive goLive() {
    return goLive;
  }

  public Files files() {
    return files;
  }

  /** File uploads (multipart/form-data) for reconciliation files and dispute evidence. */
  public static final class Files extends BaseService {
    Files(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/files}; returns the file object (its id is the file_id). */
    public PayMeshObject create(byte[] contents, String fileName, String purpose, String contentType) {
      return create(contents, fileName, purpose, contentType, RequestOptions.NONE);
    }

    public PayMeshObject create(byte[] contents, String fileName, String purpose, String contentType, RequestOptions opts) {
      Map<String, String> fields = new LinkedHashMap<>();
      fields.put("purpose", purpose);
      ApiResponse r = requestor.requestMultipart("/v1/admin/files", fields, "file", fileName, contents,
          contentType == null ? "application/octet-stream" : contentType, opts);
      return PayMeshObject.of(r.jsonBodyOrEmpty(), r);
    }
  }

  /** Installed adapters and their manifests. */
  public static final class Adapters extends BaseService {
    Adapters(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/adapters} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/adapters", params, opts, PayMeshObject.class);
    }
  }

  /** Provider connections (04 §4.11.1). Responses never include credential values. */
  public static final class Connections extends BaseService {
    Connections(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/connections} */
    public PayMeshObject create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public PayMeshObject create(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/connections", params, opts);
    }

    /** {@code GET /v1/admin/connections} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/connections", params, opts, PayMeshObject.class);
    }

    /** {@code GET /v1/admin/connections/{id}} */
    public PayMeshObject retrieve(String id) {
      return retrieve(id, RequestOptions.NONE);
    }

    public PayMeshObject retrieve(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/connections/%s", id), null, opts);
    }

    /** {@code PATCH /v1/admin/connections/{id}} */
    public PayMeshObject update(String id, Map<String, Object> params) {
      return update(id, params, RequestOptions.NONE);
    }

    public PayMeshObject update(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("PATCH", path("/v1/admin/connections/%s", id), params, opts);
    }

    /** {@code POST /v1/admin/connections/{id}/validate} */
    public PayMeshObject validate(String id) {
      return validate(id, RequestOptions.NONE);
    }

    public PayMeshObject validate(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/connections/%s/validate", id), null, opts);
    }

    /** {@code POST /v1/admin/connections/{id}/rotate_credentials} */
    public PayMeshObject rotateCredentials(String id, Map<String, Object> params) {
      return rotateCredentials(id, params, RequestOptions.NONE);
    }

    public PayMeshObject rotateCredentials(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/connections/%s/rotate_credentials", id), params, opts);
    }

    /** {@code POST /v1/admin/connections/{id}/disable} */
    public PayMeshObject disable(String id) {
      return disable(id, RequestOptions.NONE);
    }

    public PayMeshObject disable(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/connections/%s/disable", id), null, opts);
    }

    /** {@code POST /v1/admin/connections/{id}/enable} */
    public PayMeshObject enable(String id) {
      return enable(id, RequestOptions.NONE);
    }

    public PayMeshObject enable(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/connections/%s/enable", id), null, opts);
    }

    /**
     * Enables a live connection whose connection check has not passed. {@code reason} (10 to 500
     * characters) says why customers may use it now; the audit log keeps it.
     */
    public PayMeshObject enableSkippingCheck(String id, String reason) {
      return enableSkippingCheck(id, reason, RequestOptions.NONE);
    }

    public PayMeshObject enableSkippingCheck(String id, String reason, RequestOptions opts) {
      Map<String, Object> body = new LinkedHashMap<>();
      body.put("skip_check", true);
      body.put("skip_check_reason", reason);
      return requestObject("POST", path("/v1/admin/connections/%s/enable", id), body, opts);
    }

    /** {@code GET /v1/admin/connections/{id}/health} */
    public PayMeshObject health(String id) {
      return health(id, RequestOptions.NONE);
    }

    public PayMeshObject health(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/connections/%s/health", id), null, opts);
    }

    /** {@code GET /v1/admin/connections/{id}/verification}: what the connection has proved with real traffic. */
    public PayMeshObject verification(String id) {
      return verification(id, RequestOptions.NONE);
    }

    public PayMeshObject verification(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/connections/%s/verification", id), null, opts);
    }

    /**
     * {@code POST /v1/admin/connections/{id}/test_payment} {@code {amount, currency}}. Open the returned
     * {@code url} and pay. Live mode takes real money.
     */
    public PayMeshObject testPayment(String id, Map<String, Object> params) {
      return testPayment(id, params, RequestOptions.NONE);
    }

    public PayMeshObject testPayment(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/connections/%s/test_payment", id), params, opts);
    }

    /** {@code GET /v1/admin/connections/{id}/capabilities} */
    public PayMeshObject capabilities(String id) {
      return capabilities(id, RequestOptions.NONE);
    }

    public PayMeshObject capabilities(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/connections/%s/capabilities", id), null, opts);
    }

    /** {@code POST /v1/admin/connections/{id}/health/override} {@code {method, state: forced_open|forced_closed|auto}} */
    public PayMeshObject overrideHealth(String id, Map<String, Object> params) {
      return overrideHealth(id, params, RequestOptions.NONE);
    }

    public PayMeshObject overrideHealth(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/connections/%s/health/override", id), params, opts);
    }
  }

  /** Routing policies (04 §4.11.2). */
  public static final class RoutingPolicies extends BaseService {
    RoutingPolicies(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/routing_policies} */
    public PayMeshObject create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public PayMeshObject create(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/routing_policies", params, opts);
    }

    /** {@code GET /v1/admin/routing_policies} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/routing_policies", params, opts, PayMeshObject.class);
    }

    /** {@code GET /v1/admin/routing_policies/{id}} */
    public PayMeshObject retrieve(String id) {
      return retrieve(id, RequestOptions.NONE);
    }

    public PayMeshObject retrieve(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/routing_policies/%s", id), null, opts);
    }

    /** {@code PUT /v1/admin/routing_policies/{id}} */
    public PayMeshObject update(String id, Map<String, Object> params) {
      return update(id, params, RequestOptions.NONE);
    }

    public PayMeshObject update(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("PUT", path("/v1/admin/routing_policies/%s", id), params, opts);
    }

    /** {@code POST /v1/admin/routing_policies/{id}/validate} */
    public PayMeshObject validate(String id) {
      return validate(id, RequestOptions.NONE);
    }

    public PayMeshObject validate(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/routing_policies/%s/validate", id), null, opts);
    }

    /** {@code POST /v1/admin/routing_policies/{id}/activate} */
    public PayMeshObject activate(String id) {
      return activate(id, RequestOptions.NONE);
    }

    public PayMeshObject activate(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/routing_policies/%s/activate", id), null, opts);
    }

    /** {@code POST /v1/admin/routing_policies/{id}/rollback} {@code {version: 3}} */
    public PayMeshObject rollback(String id, Map<String, Object> params) {
      return rollback(id, params, RequestOptions.NONE);
    }

    public PayMeshObject rollback(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/routing_policies/%s/rollback", id), params, opts);
    }

    /** {@code GET /v1/admin/routing_policies/{id}/versions} */
    public PagedList<PayMeshObject> listVersions(String id, Map<String, Object> params) {
      return listVersions(id, params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listVersions(String id, Map<String, Object> params, RequestOptions opts) {
      return list(path("/v1/admin/routing_policies/%s/versions", id), params, opts, PayMeshObject.class);
    }
  }

  /** Routing simulation and decisions. */
  public static final class Routing extends BaseService {
    Routing(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/routing/simulate} */
    public PayMeshObject simulate(Map<String, Object> params) {
      return simulate(params, RequestOptions.NONE);
    }

    public PayMeshObject simulate(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/routing/simulate", params, opts);
    }

    /** {@code GET /v1/admin/routing/decisions} */
    public PagedList<PayMeshObject> listDecisions(Map<String, Object> params) {
      return listDecisions(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listDecisions(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/routing/decisions", params, opts, PayMeshObject.class);
    }

    /** {@code GET /v1/admin/routing/decisions/{id}} */
    public PayMeshObject retrieveDecision(String id) {
      return retrieveDecision(id, RequestOptions.NONE);
    }

    public PayMeshObject retrieveDecision(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/routing/decisions/%s", id), null, opts);
    }

    /** {@code POST /v1/admin/routing/decisions/{id}/replay} */
    public PayMeshObject replayDecision(String id) {
      return replayDecision(id, RequestOptions.NONE);
    }

    public PayMeshObject replayDecision(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/routing/decisions/%s/replay", id), null, opts);
    }
  }

  /** Risk rules and blocklists (04 §4.11.3). */
  public static final class Risk extends BaseService {
    Risk(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/risk_rules} */
    public PayMeshObject retrieveRules() {
      return retrieveRules(RequestOptions.NONE);
    }

    public PayMeshObject retrieveRules(RequestOptions opts) {
      return requestObject("GET", "/v1/admin/risk_rules", null, opts);
    }

    /** {@code PUT /v1/admin/risk_rules} */
    public PayMeshObject updateRules(Map<String, Object> params) {
      return updateRules(params, RequestOptions.NONE);
    }

    public PayMeshObject updateRules(Map<String, Object> params, RequestOptions opts) {
      return requestObject("PUT", "/v1/admin/risk_rules", params, opts);
    }

    /** {@code POST /v1/admin/risk/simulate} */
    public PayMeshObject simulate(Map<String, Object> params) {
      return simulate(params, RequestOptions.NONE);
    }

    public PayMeshObject simulate(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/risk/simulate", params, opts);
    }

    /** {@code GET /v1/admin/blocklists/{id}/entries} */
    public PagedList<PayMeshObject> listBlocklistEntries(String id, Map<String, Object> params) {
      return listBlocklistEntries(id, params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listBlocklistEntries(String id, Map<String, Object> params, RequestOptions opts) {
      return list(path("/v1/admin/blocklists/%s/entries", id), params, opts, PayMeshObject.class);
    }

    /** {@code POST /v1/admin/blocklists/{id}/entries} */
    public PayMeshObject createBlocklistEntry(String id, Map<String, Object> params) {
      return createBlocklistEntry(id, params, RequestOptions.NONE);
    }

    public PayMeshObject createBlocklistEntry(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/blocklists/%s/entries", id), params, opts);
    }

    /** {@code DELETE /v1/admin/blocklists/{id}/entries/{id}} */
    public PayMeshObject deleteBlocklistEntry(String id, String entryId) {
      return deleteBlocklistEntry(id, entryId, RequestOptions.NONE);
    }

    public PayMeshObject deleteBlocklistEntry(String id, String entryId, RequestOptions opts) {
      return requestObject("DELETE", path("/v1/admin/blocklists/%s/entries/%s", id, entryId), null, opts);
    }
  }

  /** Alerts: things that need attention. */
  public static final class Alerts extends BaseService {
    Alerts(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/alerts {status}} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/alerts", params, opts, PayMeshObject.class);
    }
  }

  /** Alert channels: where alerts are sent. A webhook channel returns its secret only on create. */
  public static final class AlertChannels extends BaseService {
    AlertChannels(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/alert_channels {type, name, email, url, alerts}} */
    public PayMeshObject create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public PayMeshObject create(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/alert_channels", params, opts);
    }

    /** {@code GET /v1/admin/alert_channels} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/alert_channels", params, opts, PayMeshObject.class);
    }

    /** {@code PATCH /v1/admin/alert_channels/{id} {name, alerts, status}} */
    public PayMeshObject update(String id, Map<String, Object> params) {
      return update(id, params, RequestOptions.NONE);
    }

    public PayMeshObject update(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("PATCH", path("/v1/admin/alert_channels/%s", id), params, opts);
    }

    /** {@code DELETE /v1/admin/alert_channels/{id}} */
    public PayMeshObject delete(String id) {
      return delete(id, RequestOptions.NONE);
    }

    public PayMeshObject delete(String id, RequestOptions opts) {
      return requestObject("DELETE", path("/v1/admin/alert_channels/%s", id), null, opts);
    }

    /** {@code POST /v1/admin/alert_channels/{id}/test} */
    public PayMeshObject test(String id) {
      return test(id, RequestOptions.NONE);
    }

    public PayMeshObject test(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/alert_channels/%s/test", id), null, opts);
    }
  }

  /**
   * Message endpoints: your https URL per channel ({@code sms} or {@code whatsapp}) that receives
   * customer messages, signed like webhooks, and sends them with your own provider. The signing
   * secret is returned only on create.
   */
  public static final class MessageEndpoints extends BaseService {
    MessageEndpoints(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/message_endpoints} */
    public PagedList<MessageEndpoint> list() {
      return list(null, RequestOptions.NONE);
    }

    public PagedList<MessageEndpoint> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<MessageEndpoint> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/message_endpoints", params, opts, MessageEndpoint.class);
    }

    /** {@code POST /v1/admin/message_endpoints {url, channel, kinds}} */
    public MessageEndpoint create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public MessageEndpoint create(Map<String, Object> params, RequestOptions opts) {
      return request("POST", "/v1/admin/message_endpoints", params, opts, MessageEndpoint.class);
    }

    /** {@code PATCH /v1/admin/message_endpoints/{id} {kinds, status}} */
    public MessageEndpoint update(String id, Map<String, Object> params) {
      return update(id, params, RequestOptions.NONE);
    }

    public MessageEndpoint update(String id, Map<String, Object> params, RequestOptions opts) {
      return request("PATCH", path("/v1/admin/message_endpoints/%s", id), params, opts, MessageEndpoint.class);
    }

    /** {@code DELETE /v1/admin/message_endpoints/{id}} */
    public MessageEndpoint delete(String id) {
      return delete(id, RequestOptions.NONE);
    }

    public MessageEndpoint delete(String id, RequestOptions opts) {
      return request("DELETE", path("/v1/admin/message_endpoints/%s", id), null, opts, MessageEndpoint.class);
    }

    /** {@code POST /v1/admin/message_endpoints/{id}/test {to}}: {@code to} in international format, e.g. +919800000000. */
    public MessageEndpointTest test(String id, String to) {
      return test(id, to, RequestOptions.NONE);
    }

    public MessageEndpointTest test(String id, String to, RequestOptions opts) {
      return request("POST", path("/v1/admin/message_endpoints/%s/test", id), map("to", to), opts, MessageEndpointTest.class);
    }
  }

  /** Customer messages: what was sent by SMS or WhatsApp, newest first, masked and without text. */
  public static final class CustomerMessages extends BaseService {
    CustomerMessages(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/customer_messages {status, object_id, limit, starting_after}} */
    public PagedList<CustomerMessage> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<CustomerMessage> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/customer_messages", params, opts, CustomerMessage.class);
    }
  }

  /**
   * Report schedules: a summary of the business, or an export of the records, e-mailed to members
   * of the account every day, week or month. At most 20 schedules in each mode (test and live), whatever their kind.
   */
  public static final class ReportSchedules extends BaseService {
    ReportSchedules(ApiRequestor requestor) {
      super(requestor);
    }

    /**
     * {@code POST /v1/admin/report_schedules {kind, name, frequency, weekday, month_day, hour,
     * currency, objects, format, recipients}}
     */
    public ReportSchedule create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public ReportSchedule create(Map<String, Object> params, RequestOptions opts) {
      return request("POST", "/v1/admin/report_schedules", params, opts, ReportSchedule.class);
    }

    /** {@code GET /v1/admin/report_schedules {limit, starting_after}}, newest first. */
    public PagedList<ReportSchedule> list() {
      return list(null, RequestOptions.NONE);
    }

    public PagedList<ReportSchedule> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<ReportSchedule> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/report_schedules", params, opts, ReportSchedule.class);
    }

    /** {@code GET /v1/admin/report_schedules/{id}} */
    public ReportSchedule retrieve(String id) {
      return retrieve(id, RequestOptions.NONE);
    }

    public ReportSchedule retrieve(String id, RequestOptions opts) {
      return request("GET", path("/v1/admin/report_schedules/%s", id), null, opts, ReportSchedule.class);
    }

    /**
     * {@code PATCH /v1/admin/report_schedules/{id}}: absent fields are kept; {@code status}
     * {@code paused} stops the reports until it is {@code active} again, and {@code currency}
     * {@code ""} goes back to the account's currency.
     */
    public ReportSchedule update(String id, Map<String, Object> params) {
      return update(id, params, RequestOptions.NONE);
    }

    public ReportSchedule update(String id, Map<String, Object> params, RequestOptions opts) {
      return request("PATCH", path("/v1/admin/report_schedules/%s", id), params, opts, ReportSchedule.class);
    }

    /** {@code DELETE /v1/admin/report_schedules/{id}}: the reports it sent are deleted with it. */
    public DeletedObject delete(String id) {
      return delete(id, RequestOptions.NONE);
    }

    public DeletedObject delete(String id, RequestOptions opts) {
      return request("DELETE", path("/v1/admin/report_schedules/%s", id), null, opts, DeletedObject.class);
    }

    /**
     * {@code POST /v1/admin/report_schedules/{id}/send}: sends the report of the last complete
     * period now, besides the schedule. At most 10 an hour for each account.
     */
    public ReportRun send(String id) {
      return send(id, RequestOptions.NONE);
    }

    public ReportRun send(String id, RequestOptions opts) {
      return request("POST", path("/v1/admin/report_schedules/%s/send", id), null, opts, ReportRun.class);
    }

    /** {@code GET /v1/admin/report_schedules/{id}/runs {limit, starting_after}}, newest first. */
    public PagedList<ReportRun> listRuns(String id) {
      return listRuns(id, null, RequestOptions.NONE);
    }

    public PagedList<ReportRun> listRuns(String id, Map<String, Object> params) {
      return listRuns(id, params, RequestOptions.NONE);
    }

    public PagedList<ReportRun> listRuns(String id, Map<String, Object> params, RequestOptions opts) {
      return list(path("/v1/admin/report_schedules/%s/runs", id), params, opts, ReportRun.class);
    }

    /**
     * {@code GET /v1/admin/report_recipients {kind}}: the active members of the account who may
     * receive a kind of report ({@code summary} or {@code export}), for choosing recipients.
     */
    public PagedList<ReportRecipient> listRecipients(String kind) {
      return listRecipients(kind, RequestOptions.NONE);
    }

    public PagedList<ReportRecipient> listRecipients(String kind, RequestOptions opts) {
      if (kind == null || kind.isEmpty()) {
        throw new IllegalArgumentException("kind must not be empty");
      }
      return list("/v1/admin/report_recipients", map("kind", kind), opts, ReportRecipient.class);
    }
  }

  /** Webhook endpoints (04 §4.11.4). The secret is returned only on create/rotate. */
  public static final class WebhookEndpoints extends BaseService {
    WebhookEndpoints(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/webhook_endpoints} */
    public PayMeshObject create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public PayMeshObject create(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/webhook_endpoints", params, opts);
    }

    /** {@code GET /v1/admin/webhook_endpoints} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/webhook_endpoints", params, opts, PayMeshObject.class);
    }

    /** {@code GET /v1/admin/webhook_endpoints/{id}} */
    public PayMeshObject retrieve(String id) {
      return retrieve(id, RequestOptions.NONE);
    }

    public PayMeshObject retrieve(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/webhook_endpoints/%s", id), null, opts);
    }

    /** {@code PATCH /v1/admin/webhook_endpoints/{id}} */
    public PayMeshObject update(String id, Map<String, Object> params) {
      return update(id, params, RequestOptions.NONE);
    }

    public PayMeshObject update(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("PATCH", path("/v1/admin/webhook_endpoints/%s", id), params, opts);
    }

    /** {@code DELETE /v1/admin/webhook_endpoints/{id}} */
    public PayMeshObject delete(String id) {
      return delete(id, RequestOptions.NONE);
    }

    public PayMeshObject delete(String id, RequestOptions opts) {
      return requestObject("DELETE", path("/v1/admin/webhook_endpoints/%s", id), null, opts);
    }

    /** {@code POST /v1/admin/webhook_endpoints/{id}/rotate_secret} {@code {overlap_hours: 24}} */
    public PayMeshObject rotateSecret(String id, Map<String, Object> params) {
      return rotateSecret(id, params, RequestOptions.NONE);
    }

    public PayMeshObject rotateSecret(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/webhook_endpoints/%s/rotate_secret", id), params, opts);
    }

    /** {@code POST /v1/admin/webhook_endpoints/{id}/test} {@code {event_type}} */
    public PayMeshObject test(String id, Map<String, Object> params) {
      return test(id, params, RequestOptions.NONE);
    }

    public PayMeshObject test(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/webhook_endpoints/%s/test", id), params, opts);
    }

    /** {@code POST /v1/admin/webhook_endpoints/{id}/pause} */
    public PayMeshObject pause(String id) {
      return pause(id, RequestOptions.NONE);
    }

    public PayMeshObject pause(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/webhook_endpoints/%s/pause", id), null, opts);
    }

    /** {@code POST /v1/admin/webhook_endpoints/{id}/resume} */
    public PayMeshObject resume(String id) {
      return resume(id, RequestOptions.NONE);
    }

    public PayMeshObject resume(String id, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/webhook_endpoints/%s/resume", id), null, opts);
    }

    /** {@code GET /v1/admin/webhook_endpoints/{id}/deliveries} */
    public PagedList<PayMeshObject> listDeliveries(String id, Map<String, Object> params) {
      return listDeliveries(id, params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listDeliveries(String id, Map<String, Object> params, RequestOptions opts) {
      return list(path("/v1/admin/webhook_endpoints/%s/deliveries", id), params, opts, PayMeshObject.class);
    }
  }

  /** Event redelivery. */
  public static final class Events extends BaseService {
    Events(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/events/{id}/redeliver} {@code {endpoint_id}} */
    public PayMeshObject redeliver(String id, Map<String, Object> params) {
      return redeliver(id, params, RequestOptions.NONE);
    }

    public PayMeshObject redeliver(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/events/%s/redeliver", id), params, opts);
    }
  }

  /** Reconciliation (04 §4.11.5). */
  public static final class Reconciliation extends BaseService {
    Reconciliation(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/reconciliation/runs} */
    public PayMeshObject createRun(Map<String, Object> params) {
      return createRun(params, RequestOptions.NONE);
    }

    public PayMeshObject createRun(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/reconciliation/runs", params, opts);
    }

    /** {@code GET /v1/admin/reconciliation/runs} */
    public PagedList<PayMeshObject> listRuns(Map<String, Object> params) {
      return listRuns(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listRuns(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/reconciliation/runs", params, opts, PayMeshObject.class);
    }

    /** {@code GET /v1/admin/reconciliation/runs/{id}} */
    public PayMeshObject retrieveRun(String id) {
      return retrieveRun(id, RequestOptions.NONE);
    }

    public PayMeshObject retrieveRun(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/reconciliation/runs/%s", id), null, opts);
    }

    /** {@code GET /v1/admin/reconciliation/runs/{id}/items} */
    public PagedList<PayMeshObject> listItems(String id, Map<String, Object> params) {
      return listItems(id, params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listItems(String id, Map<String, Object> params, RequestOptions opts) {
      return list(path("/v1/admin/reconciliation/runs/%s/items", id), params, opts, PayMeshObject.class);
    }

    /** {@code POST /v1/admin/reconciliation/items/{id}/resolve} {@code {resolution, note}} */
    public PayMeshObject resolveItem(String id, Map<String, Object> params) {
      return resolveItem(id, params, RequestOptions.NONE);
    }

    public PayMeshObject resolveItem(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/reconciliation/items/%s/resolve", id), params, opts);
    }

    /** {@code GET /v1/admin/settlements} */
    public PagedList<PayMeshObject> listSettlements(Map<String, Object> params) {
      return listSettlements(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listSettlements(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/settlements", params, opts, PayMeshObject.class);
    }

    /** {@code GET /v1/admin/settlements/{id}} */
    public PayMeshObject retrieveSettlement(String id) {
      return retrieveSettlement(id, RequestOptions.NONE);
    }

    public PayMeshObject retrieveSettlement(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/settlements/%s", id), null, opts);
    }

    /** {@code GET /v1/admin/settlements/{id}/transactions} */
    public PagedList<PayMeshObject> listSettlementTransactions(String id, Map<String, Object> params) {
      return listSettlementTransactions(id, params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listSettlementTransactions(String id, Map<String, Object> params, RequestOptions opts) {
      return list(path("/v1/admin/settlements/%s/transactions", id), params, opts, PayMeshObject.class);
    }

    /** {@code POST /v1/admin/settlements/{id}/bank_check} */
    public PayMeshObject checkSettlementBank(String id, Map<String, Object> params) {
      return checkSettlementBank(id, params, RequestOptions.NONE);
    }

    public PayMeshObject checkSettlementBank(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/settlements/%s/bank_check", id), params, opts);
    }

    /** {@code GET /v1/admin/settlements/summary} */
    public PayMeshObject settlementSummary(Map<String, Object> params) {
      return settlementSummary(params, RequestOptions.NONE);
    }

    public PayMeshObject settlementSummary(Map<String, Object> params, RequestOptions opts) {
      return requestObject("GET", "/v1/admin/settlements/summary", params, opts);
    }

    /** {@code GET /v1/admin/reconciliation/fee_audit} */
    public PayMeshObject feeAudit(Map<String, Object> params) {
      return feeAudit(params, RequestOptions.NONE);
    }

    public PayMeshObject feeAudit(Map<String, Object> params, RequestOptions opts) {
      return requestObject("GET", "/v1/admin/reconciliation/fee_audit", params, opts);
    }
  }

  /** Analytics (04 §4.11.6). */
  public static final class Analytics extends BaseService {
    Analytics(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/analytics/overview} */
    public PayMeshObject overview(Map<String, Object> params) {
      return overview(params, RequestOptions.NONE);
    }

    public PayMeshObject overview(Map<String, Object> params, RequestOptions opts) {
      return requestObject("GET", "/v1/admin/analytics/overview", params, opts);
    }

    /** {@code GET /v1/admin/analytics/summary} */
    public PayMeshObject summary(Map<String, Object> params) {
      return summary(params, RequestOptions.NONE);
    }

    public PayMeshObject summary(Map<String, Object> params, RequestOptions opts) {
      return requestObject("GET", "/v1/admin/analytics/summary", params, opts);
    }

    /** {@code GET /v1/admin/analytics/timeseries} */
    public PayMeshObject timeseries(Map<String, Object> params) {
      return timeseries(params, RequestOptions.NONE);
    }

    public PayMeshObject timeseries(Map<String, Object> params, RequestOptions opts) {
      return requestObject("GET", "/v1/admin/analytics/timeseries", params, opts);
    }

    /**
     * {@code GET /v1/admin/analytics/subscriptions}: MRR now and its movements per period. Params:
     * {@code interval} ({@code day}, {@code week} or {@code month}, the default), {@code currency}
     * (default: the account's), {@code from}, {@code to}.
     */
    public SubscriptionMetrics subscriptionMetrics(Map<String, Object> params) {
      return subscriptionMetrics(params, RequestOptions.NONE);
    }

    public SubscriptionMetrics subscriptionMetrics(Map<String, Object> params, RequestOptions opts) {
      return request("GET", "/v1/admin/analytics/subscriptions", params, opts, SubscriptionMetrics.class);
    }

    /**
     * {@code GET /v1/admin/analytics/subscriptions/movements}: every change of a subscription's MRR,
     * newest first. Params: {@code limit}, {@code starting_after}, {@code currency}, {@code kind}
     * ({@link MrrMovementKind#getValue()}), {@code subscription_id}, {@code from}, {@code to}.
     */
    public PagedList<MrrMovement> listMrrMovements(Map<String, Object> params) {
      return listMrrMovements(params, RequestOptions.NONE);
    }

    public PagedList<MrrMovement> listMrrMovements(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/analytics/subscriptions/movements", params, opts, MrrMovement.class);
    }

    /**
     * {@code GET /v1/admin/analytics/revenue}: gross and net volume, refunds, disputes, fees and
     * average order value of a range, compared with the period before it, per day, week or month.
     * Params: {@code interval} ({@code day}, the default, {@code week} or {@code month}), {@code
     * currency} (default: the account's), {@code from}, {@code to} (default: the last 30 days).
     */
    public AnalyticsRevenue revenue(Map<String, Object> params) {
      return revenue(params, RequestOptions.NONE);
    }

    public AnalyticsRevenue revenue(Map<String, Object> params, RequestOptions opts) {
      return request("GET", "/v1/admin/analytics/revenue", params, opts, AnalyticsRevenue.class);
    }

    /**
     * {@code GET /v1/admin/analytics/breakdown}: payments split by a dimension. Params: {@code
     * dimension} ({@link AnalyticsBreakdownDimension#getValue()}, default {@code method}), {@code
     * currency}, {@code limit} (1–100, default 20), {@code from}, {@code to}.
     */
    public AnalyticsBreakdown breakdown(Map<String, Object> params) {
      return breakdown(params, RequestOptions.NONE);
    }

    public AnalyticsBreakdown breakdown(Map<String, Object> params, RequestOptions opts) {
      return request("GET", "/v1/admin/analytics/breakdown", params, opts, AnalyticsBreakdown.class);
    }

    /**
     * {@code GET /v1/admin/analytics/customers}: paying, new, returning and repeat customers and the
     * top ones. Params: {@code currency}, {@code limit} (1–100, default 10), {@code from}, {@code to}.
     */
    public AnalyticsCustomers customers(Map<String, Object> params) {
      return customers(params, RequestOptions.NONE);
    }

    public AnalyticsCustomers customers(Map<String, Object> params, RequestOptions opts) {
      return request("GET", "/v1/admin/analytics/customers", params, opts, AnalyticsCustomers.class);
    }

    /**
     * {@code GET /v1/admin/analytics/funnel}: conversion funnels of checkout sessions, payments and
     * payment links. Params: {@code from}, {@code to}.
     */
    public AnalyticsFunnel funnel(Map<String, Object> params) {
      return funnel(params, RequestOptions.NONE);
    }

    public AnalyticsFunnel funnel(Map<String, Object> params, RequestOptions opts) {
      return request("GET", "/v1/admin/analytics/funnel", params, opts, AnalyticsFunnel.class);
    }
  }

  /** API keys. The secret is returned only on create/roll. */
  public static final class ApiKeys extends BaseService {
    ApiKeys(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/api_keys} */
    public PayMeshObject create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public PayMeshObject create(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/api_keys", params, opts);
    }

    /** {@code GET /v1/admin/api_keys} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/api_keys", params, opts, PayMeshObject.class);
    }

    /**
     * {@code PATCH /v1/admin/api_keys/{id}}: {@code name}, {@code daily_refund_limit} (a null value
     * removes it) and {@code ip_allowlist} (an empty list removes it). Absent keys are kept.
     */
    public PayMeshObject update(String id, Map<String, Object> params) {
      return update(id, params, RequestOptions.NONE);
    }

    public PayMeshObject update(String id, Map<String, Object> params, RequestOptions opts) {
      if (params != null && params.containsKey("daily_refund_limit") && params.get("daily_refund_limit") == null) {
        params = new LinkedHashMap<>(params);
        params.put("daily_refund_limit", NullNode.getInstance()); // null values are left out
      }
      return requestObject("PATCH", path("/v1/admin/api_keys/%s", id), params, opts);
    }

    /** {@code POST /v1/admin/api_keys/{id}/roll} */
    public PayMeshObject roll(String id, Map<String, Object> params) {
      return roll(id, params, RequestOptions.NONE);
    }

    public PayMeshObject roll(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", path("/v1/admin/api_keys/%s/roll", id), params, opts);
    }

    /** {@code DELETE /v1/admin/api_keys/{id}} */
    public PayMeshObject delete(String id) {
      return delete(id, RequestOptions.NONE);
    }

    public PayMeshObject delete(String id, RequestOptions opts) {
      return requestObject("DELETE", path("/v1/admin/api_keys/%s", id), null, opts);
    }
  }

  /** Dashboard users of the current tenant. */
  public static final class Users extends BaseService {
    Users(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/users} */
    public PayMeshObject create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public PayMeshObject create(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/users", params, opts);
    }

    /** {@code GET /v1/admin/users} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/users", params, opts, PayMeshObject.class);
    }

    /** {@code PATCH /v1/admin/users/{id}} */
    public PayMeshObject update(String id, Map<String, Object> params) {
      return update(id, params, RequestOptions.NONE);
    }

    public PayMeshObject update(String id, Map<String, Object> params, RequestOptions opts) {
      return requestObject("PATCH", path("/v1/admin/users/%s", id), params, opts);
    }

    /** {@code DELETE /v1/admin/users/{id}} */
    public PayMeshObject delete(String id) {
      return delete(id, RequestOptions.NONE);
    }

    public PayMeshObject delete(String id, RequestOptions opts) {
      return requestObject("DELETE", path("/v1/admin/users/%s", id), null, opts);
    }
  }

  /** Current tenant and platform sub-tenants. */
  public static final class Tenants extends BaseService {
    Tenants(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/tenant} */
    public PayMeshObject retrieveCurrent() {
      return retrieveCurrent(RequestOptions.NONE);
    }

    public PayMeshObject retrieveCurrent(RequestOptions opts) {
      return requestObject("GET", "/v1/admin/tenant", null, opts);
    }

    /** {@code PATCH /v1/admin/tenant} */
    public PayMeshObject updateCurrent(Map<String, Object> params) {
      return updateCurrent(params, RequestOptions.NONE);
    }

    public PayMeshObject updateCurrent(Map<String, Object> params, RequestOptions opts) {
      return requestObject("PATCH", "/v1/admin/tenant", params, opts);
    }

    /** {@code POST /v1/admin/tenants} */
    public PayMeshObject create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public PayMeshObject create(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/tenants", params, opts);
    }

    /** {@code GET /v1/admin/tenants} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/tenants", params, opts, PayMeshObject.class);
    }
  }

  /** Append-only audit log. */
  public static final class Audit extends BaseService {
    Audit(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/audit_events} */
    public PagedList<PayMeshObject> listEvents(Map<String, Object> params) {
      return listEvents(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> listEvents(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/audit_events", params, opts, PayMeshObject.class);
    }

    /** {@code POST /v1/admin/audit/verify} */
    public PayMeshObject verify(Map<String, Object> params) {
      return verify(params, RequestOptions.NONE);
    }

    public PayMeshObject verify(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/audit/verify", params, opts);
    }
  }

  /** Data exports (04 §4.11.8). */
  public static final class Exports extends BaseService {
    Exports(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code POST /v1/admin/exports} */
    public PayMeshObject create(Map<String, Object> params) {
      return create(params, RequestOptions.NONE);
    }

    public PayMeshObject create(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/exports", params, opts);
    }

    /** {@code GET /v1/admin/exports} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/exports", params, opts, PayMeshObject.class);
    }

    /** {@code GET /v1/admin/exports/{id}} */
    public PayMeshObject retrieve(String id) {
      return retrieve(id, RequestOptions.NONE);
    }

    public PayMeshObject retrieve(String id, RequestOptions opts) {
      return requestObject("GET", path("/v1/admin/exports/%s", id), null, opts);
    }

    /**
     * {@code GET /v1/admin/exports/{id}/download}: raw file contents (CSV or JSONL; one JSON document
     * for a customer data export, which needs the {@code customers:read_pii} scope).
     */
    public byte[] download(String id) {
      return download(id, RequestOptions.NONE);
    }

    public byte[] download(String id, RequestOptions opts) {
      return requestor.request("GET", path("/v1/admin/exports/%s/download", id), null, opts).getRawBody();
    }
  }

  /** API request logs. */
  public static final class RequestLogs extends BaseService {
    RequestLogs(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/request_logs} */
    public PagedList<PayMeshObject> list(Map<String, Object> params) {
      return list(params, RequestOptions.NONE);
    }

    public PagedList<PayMeshObject> list(Map<String, Object> params, RequestOptions opts) {
      return list("/v1/admin/request_logs", params, opts, PayMeshObject.class);
    }
  }

  /** Sandbox clock (test environment only). */
  public static final class Sandbox extends BaseService {
    Sandbox(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/sandbox/clock} */
    public PayMeshObject retrieveClock() {
      return retrieveClock(RequestOptions.NONE);
    }

    public PayMeshObject retrieveClock(RequestOptions opts) {
      return requestObject("GET", "/v1/admin/sandbox/clock", null, opts);
    }

    /** {@code POST /v1/admin/sandbox/clock/advance} {@code {duration: "10m"}} */
    public PayMeshObject advanceClock(Map<String, Object> params) {
      return advanceClock(params, RequestOptions.NONE);
    }

    public PayMeshObject advanceClock(Map<String, Object> params, RequestOptions opts) {
      return requestObject("POST", "/v1/admin/sandbox/clock/advance", params, opts);
    }
  }

  /** Enterprise licence information. */
  public static final class License extends BaseService {
    License(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/license} */
    public PayMeshObject retrieve() {
      return retrieve(RequestOptions.NONE);
    }

    public PayMeshObject retrieve(RequestOptions opts) {
      return requestObject("GET", "/v1/admin/license", null, opts);
    }
  }

  /** What the live environment and the server still need before real payments. */
  public static final class GoLive extends BaseService {
    GoLive(ApiRequestor requestor) {
      super(requestor);
    }

    /** {@code GET /v1/admin/go_live}: needs a live secret key, since the report always reads live mode. */
    public PayMeshObject retrieve() {
      return retrieve(RequestOptions.NONE);
    }

    public PayMeshObject retrieve(RequestOptions opts) {
      return requestObject("GET", "/v1/admin/go_live", null, opts);
    }
  }
}
