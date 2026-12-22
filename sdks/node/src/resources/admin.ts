import type { ApiClient, RequestOptions, WithResponse } from "../core.js";
import type { ListParams, PagePromise } from "../pagination.js";
import type {
  Adapter,
  Alert,
  AlertChannel,
  AlertChannelCreateParams,
  AlertChannelTest,
  AlertChannelUpdateParams,
  AnalyticsBreakdown,
  AnalyticsBreakdownParams,
  AnalyticsCustomers,
  AnalyticsCustomersParams,
  AnalyticsFunnel,
  AnalyticsFunnelParams,
  AnalyticsOverview,
  AnalyticsRevenue,
  AnalyticsRevenueParams,
  AnalyticsSummary,
  AnalyticsSummaryParams,
  AnalyticsTimeseries,
  AnalyticsTimeseriesParams,
  ApiKey,
  ApiKeyCreateParams,
  ApiKeyRollParams,
  ApiKeyUpdateParams,
  CheckoutSession,
  Connection,
  ConnectionCreateParams,
  ConnectionHealth,
  ConnectionHealthOverrideParams,
  ConnectionRotateCredentialsParams,
  ConnectionTestPaymentParams,
  ConnectionUpdateParams,
  ConnectionVerification,
  GoLiveReport,
  CustomerMessage,
  CustomerMessageListParams,
  DeletedObject,
  FeeAuditParams,
  MessageEndpoint,
  MessageEndpointCreateParams,
  MessageEndpointTest,
  MessageEndpointTestParams,
  MessageEndpointUpdateParams,
  MrrMovement,
  MrrMovementListParams,
  ReconciliationItem,
  ReconciliationItemResolveParams,
  ReconciliationRun,
  ReconciliationRunCreateParams,
  ReportRecipient,
  ReportRecipientListParams,
  ReportRun,
  ReportSchedule,
  ReportScheduleCreateParams,
  ReportScheduleUpdateParams,
  RoutingDecision,
  RoutingPolicy,
  RoutingPolicyParams,
  RoutingPolicyVersion,
  RoutingSimulateParams,
  Settlement,
  SettlementTransaction,
  SubscriptionMetrics,
  SubscriptionMetricsParams,
  ValidationResult,
  WebhookDelivery,
  WebhookEndpoint,
  WebhookEndpointCreateParams,
  WebhookEndpointUpdateParams,
} from "../types.js";
import { APIResource, seg } from "./base.js";

/** `GET /v1/admin/adapters`: installed adapter manifests. */
export class Adapters extends APIResource {
  /** Returns the manifests as an array (accepts either a bare array or a list envelope). */
  async list(options?: RequestOptions): Promise<Adapter[]> {
    const res = await this._get<Adapter[] | { data: Adapter[] }>("/v1/admin/adapters", undefined, options);
    return Array.isArray(res) ? res : (res.data ?? []);
  }
}

/** `/v1/admin/connections` (04 §4.11.1). Responses never contain credential values. */
export class Connections extends APIResource {
  create(params: ConnectionCreateParams, options?: RequestOptions): Promise<WithResponse<Connection>> {
    return this._post<Connection>("/v1/admin/connections", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<Connection>> {
    return this._get<Connection>(`/v1/admin/connections/${seg(id)}`, undefined, options);
  }

  list(params?: ListParams & { provider?: string; status?: string }, options?: RequestOptions): PagePromise<Connection> {
    return this._list<Connection>("/v1/admin/connections", params, options);
  }

  update(id: string, params: ConnectionUpdateParams, options?: RequestOptions): Promise<WithResponse<Connection>> {
    return this._send<Connection>("PATCH", `/v1/admin/connections/${seg(id)}`, params, options);
  }

  /** Calls the adapter's `ValidateCredentials` against the provider. */
  validate(id: string, options?: RequestOptions): Promise<WithResponse<ValidationResult>> {
    return this._post<ValidationResult>(`/v1/admin/connections/${seg(id)}/validate`, undefined, options);
  }

  rotateCredentials(
    id: string,
    params: ConnectionRotateCredentialsParams,
    options?: RequestOptions,
  ): Promise<WithResponse<Connection>> {
    return this._post<Connection>(`/v1/admin/connections/${seg(id)}/rotate_credentials`, params, options);
  }

  disable(id: string, options?: RequestOptions): Promise<WithResponse<Connection>> {
    return this._post<Connection>(`/v1/admin/connections/${seg(id)}/disable`, undefined, options);
  }

  /** A live connection must have passed its connection check, or this fails with `connection_not_verified`. */
  enable(id: string, options?: RequestOptions): Promise<WithResponse<Connection>> {
    return this._post<Connection>(`/v1/admin/connections/${seg(id)}/enable`, undefined, options);
  }

  /** Enables a live connection whose connection check has not passed; `reason` (10 to 500 characters) is audited. */
  enableSkippingCheck(id: string, reason: string, options?: RequestOptions): Promise<WithResponse<Connection>> {
    return this._post<Connection>(
      `/v1/admin/connections/${seg(id)}/enable`,
      { skip_check: true, skip_check_reason: reason },
      options,
    );
  }

  health(id: string, options?: RequestOptions): Promise<WithResponse<ConnectionHealth>> {
    return this._get<ConnectionHealth>(`/v1/admin/connections/${seg(id)}/health`, undefined, options);
  }

  /** Force a circuit breaker open/closed per method, or return it to `auto`. */
  overrideHealth(
    id: string,
    params: ConnectionHealthOverrideParams,
    options?: RequestOptions,
  ): Promise<WithResponse<ConnectionHealth>> {
    return this._post<ConnectionHealth>(`/v1/admin/connections/${seg(id)}/health/override`, params, options);
  }

  /** What the connection has proved with real traffic. */
  verification(id: string, options?: RequestOptions): Promise<WithResponse<ConnectionVerification>> {
    return this._get<ConnectionVerification>(`/v1/admin/connections/${seg(id)}/verification`, undefined, options);
  }

  /** A checkout session whose payment can only use this connection: open its `url` and pay. Live mode takes real money. */
  testPayment(id: string, params: ConnectionTestPaymentParams, options?: RequestOptions): Promise<WithResponse<CheckoutSession>> {
    return this._post<CheckoutSession>(`/v1/admin/connections/${seg(id)}/test_payment`, params, options);
  }

  capabilities(id: string, options?: RequestOptions): Promise<WithResponse<Record<string, unknown>>> {
    return this._get<Record<string, unknown>>(`/v1/admin/connections/${seg(id)}/capabilities`, undefined, options);
  }
}

/** `/v1/admin/routing_policies` and `/v1/admin/routing/simulate` (04 §4.11.2). */
export class RoutingPolicies extends APIResource {
  create(params: RoutingPolicyParams, options?: RequestOptions): Promise<WithResponse<RoutingPolicy>> {
    return this._post<RoutingPolicy>("/v1/admin/routing_policies", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<RoutingPolicy>> {
    return this._get<RoutingPolicy>(`/v1/admin/routing_policies/${seg(id)}`, undefined, options);
  }

  list(params?: ListParams, options?: RequestOptions): PagePromise<RoutingPolicy> {
    return this._list<RoutingPolicy>("/v1/admin/routing_policies", params, options);
  }

  /** Replace the draft (`PUT`). */
  update(id: string, params: RoutingPolicyParams, options?: RequestOptions): Promise<WithResponse<RoutingPolicy>> {
    return this._send<RoutingPolicy>("PUT", `/v1/admin/routing_policies/${seg(id)}`, params, options);
  }

  validate(id: string, options?: RequestOptions): Promise<WithResponse<ValidationResult>> {
    return this._post<ValidationResult>(`/v1/admin/routing_policies/${seg(id)}/validate`, undefined, options);
  }

  /** Activate the draft as a new immutable version. */
  activate(id: string, options?: RequestOptions): Promise<WithResponse<RoutingPolicy>> {
    return this._post<RoutingPolicy>(`/v1/admin/routing_policies/${seg(id)}/activate`, undefined, options);
  }

  rollback(id: string, params: { version: number }, options?: RequestOptions): Promise<WithResponse<RoutingPolicy>> {
    return this._post<RoutingPolicy>(`/v1/admin/routing_policies/${seg(id)}/rollback`, params, options);
  }

  versions(id: string, params?: ListParams, options?: RequestOptions): PagePromise<RoutingPolicyVersion> {
    return this._list<RoutingPolicyVersion>(`/v1/admin/routing_policies/${seg(id)}/versions`, params, options);
  }

  /** Dry-run routing for a sample payment; nothing is persisted. */
  simulate(params: RoutingSimulateParams, options?: RequestOptions): Promise<WithResponse<RoutingDecision>> {
    return this._post<RoutingDecision>("/v1/admin/routing/simulate", params, options);
  }
}

/** `/v1/admin/routing/decisions`. */
export class RoutingDecisions extends APIResource {
  list(params?: ListParams & { payment_id?: string }, options?: RequestOptions): PagePromise<RoutingDecision> {
    return this._list<RoutingDecision>("/v1/admin/routing/decisions", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<RoutingDecision>> {
    return this._get<RoutingDecision>(`/v1/admin/routing/decisions/${seg(id)}`, undefined, options);
  }

  /** Re-run a stored decision against the current policy (no side effects). */
  replay(id: string, options?: RequestOptions): Promise<WithResponse<RoutingDecision>> {
    return this._post<RoutingDecision>(`/v1/admin/routing/decisions/${seg(id)}/replay`, undefined, options);
  }
}

/** `/v1/admin/webhook_endpoints` (04 §4.11.4). */
export class WebhookEndpoints extends APIResource {
  /** The response contains `secret` (`whsec_...`) exactly once. */
  create(params: WebhookEndpointCreateParams, options?: RequestOptions): Promise<WithResponse<WebhookEndpoint>> {
    return this._post<WebhookEndpoint>("/v1/admin/webhook_endpoints", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<WebhookEndpoint>> {
    return this._get<WebhookEndpoint>(`/v1/admin/webhook_endpoints/${seg(id)}`, undefined, options);
  }

  list(params?: ListParams, options?: RequestOptions): PagePromise<WebhookEndpoint> {
    return this._list<WebhookEndpoint>("/v1/admin/webhook_endpoints", params, options);
  }

  update(id: string, params: WebhookEndpointUpdateParams, options?: RequestOptions): Promise<WithResponse<WebhookEndpoint>> {
    return this._send<WebhookEndpoint>("PATCH", `/v1/admin/webhook_endpoints/${seg(id)}`, params, options);
  }

  delete(id: string, options?: RequestOptions): Promise<WithResponse<DeletedObject>> {
    return this._send<DeletedObject>("DELETE", `/v1/admin/webhook_endpoints/${seg(id)}`, undefined, options);
  }

  /** New secret is active immediately; the old one keeps signing for `overlap_hours` (default 24). */
  rotateSecret(id: string, params?: { overlap_hours?: number }, options?: RequestOptions): Promise<WithResponse<WebhookEndpoint>> {
    return this._post<WebhookEndpoint>(`/v1/admin/webhook_endpoints/${seg(id)}/rotate_secret`, params, options);
  }

  /** Send a test event of `event_type` to the endpoint. */
  test(id: string, params?: { event_type?: string }, options?: RequestOptions): Promise<WithResponse<WebhookDelivery>> {
    return this._post<WebhookDelivery>(`/v1/admin/webhook_endpoints/${seg(id)}/test`, params, options);
  }

  pause(id: string, options?: RequestOptions): Promise<WithResponse<WebhookEndpoint>> {
    return this._post<WebhookEndpoint>(`/v1/admin/webhook_endpoints/${seg(id)}/pause`, undefined, options);
  }

  resume(id: string, options?: RequestOptions): Promise<WithResponse<WebhookEndpoint>> {
    return this._post<WebhookEndpoint>(`/v1/admin/webhook_endpoints/${seg(id)}/resume`, undefined, options);
  }

  deliveries(id: string, params?: ListParams & { status?: string }, options?: RequestOptions): PagePromise<WebhookDelivery> {
    return this._list<WebhookDelivery>(`/v1/admin/webhook_endpoints/${seg(id)}/deliveries`, params, options);
  }
}

/** `/v1/admin/alerts`. */
export class Alerts extends APIResource {
  list(params?: ListParams & { status?: "open" | "ended" }, options?: RequestOptions): PagePromise<Alert> {
    return this._list<Alert>("/v1/admin/alerts", params, options);
  }
}

/** `/v1/admin/alert_channels`. */
export class AlertChannels extends APIResource {
  /** A `webhook` channel returns `secret` (`whsec_...`) exactly once. */
  create(params: AlertChannelCreateParams, options?: RequestOptions): Promise<WithResponse<AlertChannel>> {
    return this._post<AlertChannel>("/v1/admin/alert_channels", params, options);
  }

  list(params?: ListParams, options?: RequestOptions): PagePromise<AlertChannel> {
    return this._list<AlertChannel>("/v1/admin/alert_channels", params, options);
  }

  update(id: string, params: AlertChannelUpdateParams, options?: RequestOptions): Promise<WithResponse<AlertChannel>> {
    return this._send<AlertChannel>("PATCH", `/v1/admin/alert_channels/${seg(id)}`, params, options);
  }

  delete(id: string, options?: RequestOptions): Promise<WithResponse<AlertChannel>> {
    return this._send<AlertChannel>("DELETE", `/v1/admin/alert_channels/${seg(id)}`, undefined, options);
  }

  /** Send a test message; `sent` is false with the reason in `error` when it was refused. */
  test(id: string, options?: RequestOptions): Promise<WithResponse<AlertChannelTest>> {
    return this._post<AlertChannelTest>(`/v1/admin/alert_channels/${seg(id)}/test`, undefined, options);
  }
}

/**
 * `/v1/admin/message_endpoints`: your https endpoint per channel (`sms`, `whatsapp`) for messages to customers.
 * PayMesh posts each message there, signed like a webhook; your endpoint sends it with your own provider.
 */
export class MessageEndpoints extends APIResource {
  /** Returns `secret` (`whsec_...`) exactly once. */
  create(params: MessageEndpointCreateParams, options?: RequestOptions): Promise<WithResponse<MessageEndpoint>> {
    return this._post<MessageEndpoint>("/v1/admin/message_endpoints", params, options);
  }

  /** The endpoints of this environment (at most one per channel). */
  list(options?: RequestOptions): PagePromise<MessageEndpoint> {
    return this._list<MessageEndpoint>("/v1/admin/message_endpoints", undefined, options);
  }

  /** Change the kinds, or pause (`status: "paused"`) and resume (`"active"`). */
  update(id: string, params: MessageEndpointUpdateParams, options?: RequestOptions): Promise<WithResponse<MessageEndpoint>> {
    return this._send<MessageEndpoint>("PATCH", `/v1/admin/message_endpoints/${seg(id)}`, params, options);
  }

  /** Messages still queued for it are given up. */
  delete(id: string, options?: RequestOptions): Promise<WithResponse<MessageEndpoint>> {
    return this._send<MessageEndpoint>("DELETE", `/v1/admin/message_endpoints/${seg(id)}`, undefined, options);
  }

  /** Send a `test` message to `to` now; `delivered` is false with the reason in `error` when refused. At most 20 an hour. */
  test(id: string, params: MessageEndpointTestParams, options?: RequestOptions): Promise<WithResponse<MessageEndpointTest>> {
    return this._post<MessageEndpointTest>(`/v1/admin/message_endpoints/${seg(id)}/test`, params, options);
  }
}

/** `/v1/admin/customer_messages`: messages sent to customers, newest first (masked number, no text). */
export class CustomerMessages extends APIResource {
  list(params?: ListParams & CustomerMessageListParams, options?: RequestOptions): PagePromise<CustomerMessage> {
    return this._list<CustomerMessage>("/v1/admin/customer_messages", params, options);
  }
}

/**
 * `/v1/admin/report_schedules`: a summary of the business, or an export of the records, e-mailed to members
 * of the account every day, week or month. At most 20 schedules in each mode (test and live), whatever their kind.
 */
export class ReportSchedules extends APIResource {
  create(params: ReportScheduleCreateParams, options?: RequestOptions): Promise<WithResponse<ReportSchedule>> {
    return this._post<ReportSchedule>("/v1/admin/report_schedules", params, options);
  }

  /** Newest first. */
  list(params?: ListParams, options?: RequestOptions): PagePromise<ReportSchedule> {
    return this._list<ReportSchedule>("/v1/admin/report_schedules", params, options);
  }

  retrieve(id: string, options?: RequestOptions): Promise<WithResponse<ReportSchedule>> {
    return this._get<ReportSchedule>(`/v1/admin/report_schedules/${seg(id)}`, undefined, options);
  }

  /** Absent fields are kept; pause with `status: "paused"` and resume with `"active"`. */
  update(id: string, params: ReportScheduleUpdateParams, options?: RequestOptions): Promise<WithResponse<ReportSchedule>> {
    return this._send<ReportSchedule>("PATCH", `/v1/admin/report_schedules/${seg(id)}`, params, options);
  }

  /** The reports it sent are deleted with it. */
  delete(id: string, options?: RequestOptions): Promise<WithResponse<DeletedObject>> {
    return this._send<DeletedObject>("DELETE", `/v1/admin/report_schedules/${seg(id)}`, undefined, options);
  }

  /** Send the report of the last complete period now, besides the schedule. At most 10 an hour per account. */
  send(id: string, options?: RequestOptions): Promise<WithResponse<ReportRun>> {
    return this._post<ReportRun>(`/v1/admin/report_schedules/${seg(id)}/send`, undefined, options);
  }

  /** The reports it sent, newest first; `for await` iterates over all pages. */
  listRuns(id: string, params?: ListParams, options?: RequestOptions): PagePromise<ReportRun> {
    return this._list<ReportRun>(`/v1/admin/report_schedules/${seg(id)}/runs`, params, options);
  }

  /** `GET /v1/admin/report_recipients`: the active members who may receive a `kind` of report, for choosing `recipients`. */
  listRecipients(params: ReportRecipientListParams, options?: RequestOptions): PagePromise<ReportRecipient> {
    return this._list<ReportRecipient>("/v1/admin/report_recipients", params, options);
  }
}

/** `/v1/admin/events/{id}/redeliver`. */
export class AdminEvents extends APIResource {
  /** Manually redeliver an event to an endpoint (same event ID; audited). */
  redeliver(id: string, params: { endpoint_id: string }, options?: RequestOptions): Promise<WithResponse<WebhookDelivery>> {
    return this._post<WebhookDelivery>(`/v1/admin/events/${seg(id)}/redeliver`, params, options);
  }
}

/** `/v1/admin/api_keys` (04 §4.11.7). */
export class ApiKeys extends APIResource {
  /** The response contains `secret` exactly once. */
  create(params: ApiKeyCreateParams, options?: RequestOptions): Promise<WithResponse<ApiKey>> {
    return this._post<ApiKey>("/v1/admin/api_keys", params, options);
  }

  list(params?: ListParams, options?: RequestOptions): PagePromise<ApiKey> {
    return this._list<ApiKey>("/v1/admin/api_keys", params, options);
  }

  /** Renames a key or changes its refund limit and IP allowlist (`PATCH /v1/admin/api_keys/{id}`). */
  update(id: string, params: ApiKeyUpdateParams, options?: RequestOptions): Promise<WithResponse<ApiKey>> {
    return this._send<ApiKey>("PATCH", `/v1/admin/api_keys/${seg(id)}`, params, options);
  }

  /** Roll a key; the response contains the new `secret`. */
  roll(id: string, params?: ApiKeyRollParams, options?: RequestOptions): Promise<WithResponse<ApiKey>> {
    return this._post<ApiKey>(`/v1/admin/api_keys/${seg(id)}/roll`, params, options);
  }

  /** Revoke a key. */
  delete(id: string, options?: RequestOptions): Promise<WithResponse<ApiKey>> {
    return this._send<ApiKey>("DELETE", `/v1/admin/api_keys/${seg(id)}`, undefined, options);
  }
}

/** `/v1/admin/reconciliation` (04 §4.11.5). */
export class Reconciliation extends APIResource {
  createRun(params: ReconciliationRunCreateParams, options?: RequestOptions): Promise<WithResponse<ReconciliationRun>> {
    return this._post<ReconciliationRun>("/v1/admin/reconciliation/runs", params, options);
  }

  listRuns(params?: ListParams & { connection_id?: string; status?: string }, options?: RequestOptions): PagePromise<ReconciliationRun> {
    return this._list<ReconciliationRun>("/v1/admin/reconciliation/runs", params, options);
  }

  retrieveRun(id: string, options?: RequestOptions): Promise<WithResponse<ReconciliationRun>> {
    return this._get<ReconciliationRun>(`/v1/admin/reconciliation/runs/${seg(id)}`, undefined, options);
  }

  listItems(runId: string, params?: ListParams & { outcome?: string }, options?: RequestOptions): PagePromise<ReconciliationItem> {
    return this._list<ReconciliationItem>(`/v1/admin/reconciliation/runs/${seg(runId)}/items`, params, options);
  }

  resolveItem(
    itemId: string,
    params: ReconciliationItemResolveParams,
    options?: RequestOptions,
  ): Promise<WithResponse<ReconciliationItem>> {
    return this._post<ReconciliationItem>(`/v1/admin/reconciliation/items/${seg(itemId)}/resolve`, params, options);
  }

  /** Provider payouts, newest first. */
  listSettlements(
    params?: ListParams & { connection_id?: string; state?: string; bank_status?: string },
    options?: RequestOptions,
  ): PagePromise<Settlement> {
    return this._list<Settlement>("/v1/admin/settlements", params, options);
  }

  retrieveSettlement(id: string, options?: RequestOptions): Promise<WithResponse<Settlement>> {
    return this._get<Settlement>(`/v1/admin/settlements/${seg(id)}`, undefined, options);
  }

  listSettlementTransactions(id: string, params?: ListParams, options?: RequestOptions): PagePromise<SettlementTransaction> {
    return this._list<SettlementTransaction>(`/v1/admin/settlements/${seg(id)}/transactions`, params, options);
  }

  /** Records whether the payout reached your bank account. */
  checkSettlementBank(
    id: string,
    params: { status: "received" | "missing" | "unconfirmed"; note?: string },
    options?: RequestOptions,
  ): Promise<WithResponse<Settlement>> {
    return this._post<Settlement>(`/v1/admin/settlements/${seg(id)}/bank_check`, params, options);
  }

  /** Payouts of the last 30 days, and the payments waiting for one. */
  settlementSummary(params?: { connection_id?: string }, options?: RequestOptions): Promise<WithResponse<Record<string, unknown>>> {
    return this._get<Record<string, unknown>>("/v1/admin/settlements/summary", params, options);
  }

  feeAudit(params?: FeeAuditParams, options?: RequestOptions): Promise<WithResponse<Record<string, unknown>>> {
    return this._get<Record<string, unknown>>("/v1/admin/reconciliation/fee_audit", params, options);
  }
}

/** `/v1/admin/analytics` (04 §4.11.6). */
export class Analytics extends APIResource {
  overview(options?: RequestOptions): Promise<WithResponse<AnalyticsOverview>> {
    return this._get<AnalyticsOverview>("/v1/admin/analytics/overview", undefined, options);
  }

  summary(params?: AnalyticsSummaryParams, options?: RequestOptions): Promise<WithResponse<AnalyticsSummary>> {
    return this._get<AnalyticsSummary>("/v1/admin/analytics/summary", params, options);
  }

  timeseries(params: AnalyticsTimeseriesParams, options?: RequestOptions): Promise<WithResponse<AnalyticsTimeseries>> {
    return this._get<AnalyticsTimeseries>("/v1/admin/analytics/timeseries", params, options);
  }

  /** Subscription revenue: MRR, ARR and ARPU now, and MRR movements and churn per day, week or month. */
  subscriptionMetrics(params?: SubscriptionMetricsParams, options?: RequestOptions): Promise<WithResponse<SubscriptionMetrics>> {
    return this._get<SubscriptionMetrics>("/v1/admin/analytics/subscriptions", params, options);
  }

  /** Every change of a subscription's MRR, newest first; `for await` iterates over all pages. */
  listMrrMovements(params?: MrrMovementListParams, options?: RequestOptions): PagePromise<MrrMovement> {
    return this._list<MrrMovement>("/v1/admin/analytics/subscriptions/movements", params, options);
  }

  /** Gross and net volume, refunds, disputes, fees, average order value and success rate, compared with the period before, per day, week or month. */
  revenue(params?: AnalyticsRevenueParams, options?: RequestOptions): Promise<WithResponse<AnalyticsRevenue>> {
    return this._get<AnalyticsRevenue>("/v1/admin/analytics/revenue", params, options);
  }

  /** Payments split by a dimension (method, provider, source, card network, failure code, hour of day, ...). */
  breakdown(params?: AnalyticsBreakdownParams, options?: RequestOptions): Promise<WithResponse<AnalyticsBreakdown>> {
    return this._get<AnalyticsBreakdown>("/v1/admin/analytics/breakdown", params, options);
  }

  /** Paying, new, returning and repeat customers, revenue and lifetime value per customer, and the top customers. */
  customers(params?: AnalyticsCustomersParams, options?: RequestOptions): Promise<WithResponse<AnalyticsCustomers>> {
    return this._get<AnalyticsCustomers>("/v1/admin/analytics/customers", params, options);
  }

  /** Conversion funnels of checkout sessions, payments and payment links. */
  funnel(params?: AnalyticsFunnelParams, options?: RequestOptions): Promise<WithResponse<AnalyticsFunnel>> {
    return this._get<AnalyticsFunnel>("/v1/admin/analytics/funnel", params, options);
  }
}

/** `paymesh.admin.*`: administration API (`/v1/admin`). */
export class GoLive extends APIResource {
  /** Checks the live environment and the server settings. Needs a live secret key: the report always reads live mode. */
  get(options?: RequestOptions): Promise<WithResponse<GoLiveReport>> {
    return this._get<GoLiveReport>("/v1/admin/go_live", undefined, options);
  }
}

export class Admin {
  readonly adapters: Adapters;
  readonly connections: Connections;
  readonly routingPolicies: RoutingPolicies;
  readonly routingDecisions: RoutingDecisions;
  readonly webhookEndpoints: WebhookEndpoints;
  readonly alerts: Alerts;
  readonly alertChannels: AlertChannels;
  readonly messageEndpoints: MessageEndpoints;
  readonly customerMessages: CustomerMessages;
  readonly reportSchedules: ReportSchedules;
  readonly events: AdminEvents;
  readonly apiKeys: ApiKeys;
  readonly reconciliation: Reconciliation;
  readonly analytics: Analytics;
  readonly goLive: GoLive;

  constructor(client: ApiClient) {
    this.adapters = new Adapters(client);
    this.connections = new Connections(client);
    this.routingPolicies = new RoutingPolicies(client);
    this.routingDecisions = new RoutingDecisions(client);
    this.webhookEndpoints = new WebhookEndpoints(client);
    this.alerts = new Alerts(client);
    this.alertChannels = new AlertChannels(client);
    this.messageEndpoints = new MessageEndpoints(client);
    this.customerMessages = new CustomerMessages(client);
    this.reportSchedules = new ReportSchedules(client);
    this.events = new AdminEvents(client);
    this.apiKeys = new ApiKeys(client);
    this.reconciliation = new Reconciliation(client);
    this.analytics = new Analytics(client);
    this.goLive = new GoLive(client);
  }
}
