<?php

declare(strict_types=1);

namespace PayMesh\Service;

use PayMesh\HttpClient\ApiRequestor;

/**
 * Administration API namespace (/v1/admin, 04 §4.11). Requires a key with the relevant scopes.
 */
final class AdminService
{
    public readonly Admin\AdapterService $adapters;
    public readonly Admin\ConnectionService $connections;
    public readonly Admin\RoutingPolicyService $routingPolicies;
    public readonly Admin\RoutingService $routing;
    public readonly Admin\RiskService $risk;
    public readonly Admin\WebhookEndpointService $webhookEndpoints;
    public readonly Admin\AlertService $alerts;
    public readonly Admin\AlertChannelService $alertChannels;
    public readonly Admin\MessageEndpointService $messageEndpoints;
    public readonly Admin\CustomerMessageService $customerMessages;
    public readonly Admin\ReportScheduleService $reportSchedules;
    public readonly Admin\EventAdminService $events;
    public readonly Admin\FileService $files;
    public readonly Admin\ReconciliationService $reconciliation;
    public readonly Admin\AnalyticsService $analytics;
    public readonly Admin\ApiKeyService $apiKeys;
    public readonly Admin\UserService $users;
    public readonly Admin\TenantService $tenants;
    public readonly Admin\AuditService $audit;
    public readonly Admin\ExportService $exports;
    public readonly Admin\RequestLogService $requestLogs;
    public readonly Admin\SandboxService $sandbox;
    public readonly Admin\LicenseService $license;
    public readonly Admin\GoLiveService $goLive;

    public function __construct(ApiRequestor $requestor)
    {
        $this->adapters = new Admin\AdapterService($requestor);
        $this->connections = new Admin\ConnectionService($requestor);
        $this->routingPolicies = new Admin\RoutingPolicyService($requestor);
        $this->routing = new Admin\RoutingService($requestor);
        $this->risk = new Admin\RiskService($requestor);
        $this->webhookEndpoints = new Admin\WebhookEndpointService($requestor);
        $this->alerts = new Admin\AlertService($requestor);
        $this->alertChannels = new Admin\AlertChannelService($requestor);
        $this->messageEndpoints = new Admin\MessageEndpointService($requestor);
        $this->customerMessages = new Admin\CustomerMessageService($requestor);
        $this->reportSchedules = new Admin\ReportScheduleService($requestor);
        $this->events = new Admin\EventAdminService($requestor);
        $this->files = new Admin\FileService($requestor);
        $this->reconciliation = new Admin\ReconciliationService($requestor);
        $this->analytics = new Admin\AnalyticsService($requestor);
        $this->apiKeys = new Admin\ApiKeyService($requestor);
        $this->users = new Admin\UserService($requestor);
        $this->tenants = new Admin\TenantService($requestor);
        $this->audit = new Admin\AuditService($requestor);
        $this->exports = new Admin\ExportService($requestor);
        $this->requestLogs = new Admin\RequestLogService($requestor);
        $this->sandbox = new Admin\SandboxService($requestor);
        $this->license = new Admin\LicenseService($requestor);
        $this->goLive = new Admin\GoLiveService($requestor);
    }
}
