# Scheduled reports

PayMesh can e-mail members of your account a report every day, week or month:

- a **summary**: gross and net volume compared with the day, week or calendar month before, successful payments and the success rate,
  the average payment, refunds, disputes, paying customers (new and returning), the payment methods and the most
  common failures; or
- an **export** of your records (payments, refunds, disputes, customers, invoices, transfers, recipients' statements (`transfer_entries`) and others, as CSV or JSON
  Lines). The e-mail links to the report in the dashboard, where it is downloaded after signing in; the file is
  never attached.

In the dashboard, open **Reports**.

## Schedule a report

```http
POST /v1/admin/report_schedules
Idempotency-Key: ...
{
  "name": "Weekly sales",
  "kind": "summary",
  "frequency": "weekly", "weekday": 1, "hour": 9,
  "recipients": ["usr_01J...", "usr_01K..."]
}
```

| Field | Meaning |
|---|---|
| `kind` | `summary` or `export`. It never changes. |
| `frequency` | `daily` covers the day before; `weekly` the week from Monday to Sunday before; `monthly` the calendar month before. |
| `weekday`, `month_day` | The day it is sent: `weekday` 1 (Monday) to 7 (Sunday) for weekly reports, `month_day` 1 to 28 for monthly ones. |
| `hour` | The hour it is sent, 0 to 23, in your account's time zone. Default 9. On the day clocks skip that hour, it is sent at the next one. |
| `currency` | Summaries: the currency of the amounts, by default your account's. `PATCH` with `""` goes back to it. |
| `objects`, `format` | Exports: what they hold, and `csv` (default) or `jsonl`. |
| `recipients` | Up to 20 members of the account, by user id. `GET /v1/admin/report_recipients?kind=summary` (or `export`) lists the members who may receive that kind. |

Days, weeks and months are those of your account's time zone, so a daily report covers your midnight to midnight.

## Who receives a report

Only members of the account, and only those who may see what it holds:

- a summary goes to members who may read analytics, which every role may;
- an export goes to members who may make exports: owners, administrators, finance users and auditors.

This is checked when you add a recipient and again for every report: a member who left the account, was disabled
or lost the permission gets nothing. A member whose e-mail address cannot be used is left out, and the others still
receive the report. When nobody is left, the report fails and its error says so. Each report sent
is in the audit log (`report.sent`) with its recipients.

## Follow, change and stop

- `GET /v1/admin/report_schedules/{id}/runs` lists the reports sent: the period, `sent`, `failed` with the reason,
  how many members received it, and the `export_id` of an export.
- `POST /v1/admin/report_schedules/{id}/send` sends the report of the last complete period now, besides the
  schedule: at most 10 an hour for an account.
- `PATCH /v1/admin/report_schedules/{id}` changes a schedule; `{"status": "paused"}` stops it until it is
  `active` again. `DELETE` removes it with its history.

Each period is sent once, also with several servers. After the worker was stopped, a schedule sends the report of
its latest period only, not every one it missed.

## Permissions

Reading schedules and their reports needs `analytics:read`; creating, changing, deleting and sending them needs
`exports:write`. Downloading an export needs `exports:write` too, and shows personal data only to those who may
read it.

## Requirements and limits

- The server must send e-mail (`PAYMESH_EMAIL_TRANSPORT`, see [configuration](../reference/configuration.md));
  without it reports fail with that reason. Reports are sent in test mode too, marked as such.
- At most 20 schedules for each account and mode.
- An export report waits up to six hours for its export, then fails.
- The summary is in English and in plain text.
