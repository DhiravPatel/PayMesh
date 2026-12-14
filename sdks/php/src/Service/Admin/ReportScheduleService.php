<?php

declare(strict_types=1);

namespace PayMesh\Service\Admin;

use PayMesh\Collection;
use PayMesh\PayMeshObject;
use PayMesh\Service\AbstractService;

/**
 * Report schedules: a summary of the business (kind summary), or an export of the records (kind
 * export), e-mailed to members of the account every day, week or month in the account's time
 * zone. At most 20 schedules in each mode (test and live), whatever their kind. Objects are report_schedule (rps_…) and report_run
 * (rpr_…).
 */
final class ReportScheduleService extends AbstractService
{
    /**
     * POST /v1/admin/report_schedules — ['kind' => 'summary', 'name' => 'Weekly sales',
     * 'frequency' => 'weekly', 'weekday' => 1, 'hour' => 9, 'currency' => 'INR',
     * 'recipients' => ['usr_…']]; an export takes 'objects' => ['payments', …] and 'format' => 'csv'.
     */
    public function create(array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('POST', '/v1/admin/report_schedules', $params, $opts);
    }

    /** GET /v1/admin/report_schedules — newest first; ['limit' => …, 'starting_after' => …] */
    public function list(array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection('/v1/admin/report_schedules', $params, $opts);
    }

    /** GET /v1/admin/report_schedules/{id} */
    public function retrieve(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('GET', self::path('/v1/admin/report_schedules/%s', $id), null, $opts);
    }

    /**
     * PATCH /v1/admin/report_schedules/{id} — absent fields are kept; ['status' => 'paused'] stops
     * the reports until 'active' again, and ['currency' => ''] goes back to the account's currency.
     */
    public function update(string $id, array $params = [], array $opts = []): PayMeshObject
    {
        return $this->request('PATCH', self::path('/v1/admin/report_schedules/%s', $id), $params, $opts);
    }

    /** DELETE /v1/admin/report_schedules/{id} — returns {id, object, deleted: true}; its reports go with it. */
    public function delete(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('DELETE', self::path('/v1/admin/report_schedules/%s', $id), null, $opts);
    }

    /**
     * POST /v1/admin/report_schedules/{id}/send — sends the report of the last complete period
     * now, besides the schedule; returns the report_run. At most 10 an hour for each account.
     */
    public function send(string $id, array $opts = []): PayMeshObject
    {
        return $this->request('POST', self::path('/v1/admin/report_schedules/%s/send', $id), [], $opts);
    }

    /** GET /v1/admin/report_schedules/{id}/runs — the reports it sent, newest first; auto-pages. */
    public function listRuns(string $id, array $params = [], array $opts = []): Collection
    {
        return $this->requestCollection(self::path('/v1/admin/report_schedules/%s/runs', $id), $params, $opts);
    }

    /**
     * GET /v1/admin/report_recipients?kind= — the active members who may receive a kind of report
     * ('summary' or 'export'), for choosing recipients: {id, object: report_recipient, name, email, role}.
     */
    public function listRecipients(string $kind, array $opts = []): Collection
    {
        if ($kind === '') {
            throw new \InvalidArgumentException('kind must not be empty');
        }

        return $this->requestCollection('/v1/admin/report_recipients', ['kind' => $kind], $opts);
    }
}
