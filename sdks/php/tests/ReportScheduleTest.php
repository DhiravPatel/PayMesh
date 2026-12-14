<?php

declare(strict_types=1);

namespace PayMesh\Tests;

final class ReportScheduleTest extends TestCase
{
    private const UUID_V4 = '/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/';

    private static function schedule(array $over = []): array
    {
        return $over + ['id' => 'rps_1', 'object' => 'report_schedule', 'kind' => 'summary', 'name' => 'Weekly sales', 'frequency' => 'weekly',
            'weekday' => 1, 'hour' => 9, 'currency' => 'INR', 'recipients' => ['usr_1'], 'status' => 'active',
            'next_run_at' => '2026-12-21T03:30:00Z', 'livemode' => false, 'created_at' => '2026-12-14T00:00:00Z', 'updated_at' => '2026-12-14T00:00:00Z'];
    }

    private static function run(string $id, array $over = []): array
    {
        return $over + ['id' => $id, 'object' => 'report_run', 'schedule_id' => 'rps_1', 'period_from' => '2026-12-07T00:00:00Z',
            'period_to' => '2026-12-14T00:00:00Z', 'manual' => false, 'status' => 'sent', 'recipients' => 1,
            'created_at' => '2026-12-14T03:30:00Z', 'sent_at' => '2026-12-14T03:30:05Z'];
    }

    public function testReportSchedules(): void
    {
        $client = $this->client();
        $this->http->queueJson(201, self::schedule());
        $this->http->queueJson(200, ['object' => 'list', 'data' => [self::schedule()], 'has_more' => false, 'next_cursor' => null]);
        $this->http->queueJson(200, self::schedule());
        $this->http->queueJson(200, self::schedule(['status' => 'paused', 'next_run_at' => null]));
        $this->http->queueJson(200, self::schedule());
        $this->http->queueJson(200, self::schedule());
        $this->http->queueJson(201, self::run('rpr_3', ['manual' => true, 'status' => 'pending', 'export_id' => 'exp_1', 'sent_at' => null]));
        $this->http->queueJson(200, ['object' => 'list', 'data' => [self::run('rpr_2')], 'has_more' => true, 'next_cursor' => 'rpr_2']);
        $this->http->queueJson(200, ['object' => 'list', 'data' => [self::run('rpr_1', ['status' => 'failed', 'error' => 'no recipient may see it'])], 'has_more' => false, 'next_cursor' => 'rpr_1']);
        $this->http->queueJson(200, ['id' => 'rps_1', 'object' => 'report_schedule', 'deleted' => true]);

        $s = $client->admin->reportSchedules->create(['kind' => 'summary', 'name' => 'Weekly sales', 'frequency' => 'weekly', 'weekday' => 1, 'hour' => 8,
            'currency' => 'INR', 'recipients' => ['usr_1', 'usr_2']], ['idempotency_key' => 'rps-1']);
        self::assertSame('rps_1', $s->id);
        self::assertSame(1, $s->weekday);
        self::assertSame('2026-12-21T03:30:00Z', $s->next_run_at);
        self::assertSame('Weekly sales', $client->admin->reportSchedules->list(['limit' => 20])->data[0]->name);
        self::assertSame('rps_1', $client->admin->reportSchedules->retrieve('rps_1')->id);
        $paused = $client->admin->reportSchedules->update('rps_1', ['status' => 'paused']);
        self::assertSame('paused', $paused->status);
        self::assertNull($paused->next_run_at);
        $client->admin->reportSchedules->update('rps_1', ['name' => 'Daily', 'frequency' => 'daily', 'weekday' => 3, 'month_day' => 15, 'hour' => 0,
            'currency' => 'USD', 'objects' => ['invoices'], 'format' => 'csv', 'recipients' => ['usr_3'], 'status' => 'active']);
        $client->admin->reportSchedules->update('rps_1', ['currency' => '']);
        $run = $client->admin->reportSchedules->send('rps_1', ['idempotency_key' => 'send-1']);
        self::assertSame('report_run', $run->object);
        self::assertTrue($run->manual);
        self::assertSame('exp_1', $run->export_id);
        self::assertNull($run->sent_at);
        $ids = [];
        foreach ($client->admin->reportSchedules->listRuns('rps_1', ['limit' => 1])->autoPagingIterator() as $r) {
            $ids[] = $r->id . ':' . $r->status;
        }
        self::assertSame(['rpr_2:sent', 'rpr_1:failed'], $ids);
        $d = $client->admin->reportSchedules->delete('rps_1');
        self::assertSame('rps_1', $d->id);
        self::assertSame('report_schedule', $d->object);
        self::assertTrue($d->deleted);

        $r = $this->http->requests;
        $calls = array_map(static fn ($q): string => $q->getMethod() . ' ' . $q->getUri()->getPath() . ($q->getUri()->getQuery() === '' ? '' : '?' . $q->getUri()->getQuery()), $r);
        self::assertSame([
            'POST /v1/admin/report_schedules',
            'GET /v1/admin/report_schedules?limit=20',
            'GET /v1/admin/report_schedules/rps_1',
            'PATCH /v1/admin/report_schedules/rps_1',
            'PATCH /v1/admin/report_schedules/rps_1',
            'PATCH /v1/admin/report_schedules/rps_1',
            'POST /v1/admin/report_schedules/rps_1/send',
            'GET /v1/admin/report_schedules/rps_1/runs?limit=1',
            'GET /v1/admin/report_schedules/rps_1/runs?limit=1&starting_after=rpr_2',
            'DELETE /v1/admin/report_schedules/rps_1',
        ], $calls);
        self::assertSame('{"kind":"summary","name":"Weekly sales","frequency":"weekly","weekday":1,"hour":8,"currency":"INR","recipients":["usr_1","usr_2"]}', (string) $r[0]->getBody());
        self::assertSame('rps-1', $r[0]->getHeaderLine('Idempotency-Key'));
        self::assertSame('{"status":"paused"}', (string) $r[3]->getBody());
        self::assertSame('{"name":"Daily","frequency":"daily","weekday":3,"month_day":15,"hour":0,"currency":"USD","objects":["invoices"],"format":"csv","recipients":["usr_3"],"status":"active"}', (string) $r[4]->getBody());
        self::assertSame('{"currency":""}', (string) $r[5]->getBody());
        self::assertSame('{}', (string) $r[6]->getBody());
        self::assertSame('send-1', $r[6]->getHeaderLine('Idempotency-Key'));
        self::assertSame('', (string) $r[9]->getBody());
        foreach ($r as $i => $q) {
            self::assertSame('Bearer sk_test_123', $q->getHeaderLine('Authorization'));
            if ($q->getMethod() === 'GET') {
                self::assertFalse($q->hasHeader('Idempotency-Key'), "request {$i}");
                self::assertSame('', (string) $q->getBody());
            } else {
                self::assertTrue($q->hasHeader('Idempotency-Key'), "request {$i}");
            }
        }
        foreach ([3, 4, 5, 9] as $i) {
            self::assertMatchesRegularExpression(self::UUID_V4, $r[$i]->getHeaderLine('Idempotency-Key'));
        }
    }

    public function testReportRecipients(): void
    {
        $client = $this->client();
        $this->http->queueJson(200, ['object' => 'list', 'data' => [
            ['id' => 'usr_1', 'object' => 'report_recipient', 'name' => 'Asha', 'email' => 'asha@example.com', 'role' => 'owner'],
            ['id' => 'usr_2', 'object' => 'report_recipient', 'email' => 'ravi@example.com', 'role' => 'finance'],
        ], 'has_more' => false, 'next_cursor' => null]);
        $page = $client->admin->reportSchedules->listRecipients('export');
        self::assertCount(2, $page->data);
        self::assertSame('Asha', $page->data[0]->name);
        self::assertFalse(isset($page->data[1]->name));
        self::assertSame('finance', $page->data[1]->role);
        $q = $this->http->requests[0];
        self::assertSame('GET /v1/admin/report_recipients?kind=export', $q->getMethod() . ' ' . $q->getUri()->getPath() . '?' . $q->getUri()->getQuery());
        self::assertFalse($q->hasHeader('Idempotency-Key'));
    }
}
