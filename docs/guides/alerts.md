# Alerts

PayMesh checks every minute for problems that need a person and tells you by e-mail, Slack,
Microsoft Teams or a signed webhook. The dashboard shows them under **Alerts**.

## What raises an alert

| Kind | When |
|---|---|
| `breaker_open` | PayMesh stopped sending a payment method to a provider because its requests fail. |
| `credentials_invalid` | A provider rejected the credentials of a connection. |
| `success_rate_drop` | A payment method's success rate in the last 15 minutes is more than 10 points below the same hour of the last 7 days. Needs at least 200 finished attempts in both. |
| `unknown_outcomes` | More than 0.5% of the attempts of the last 15 minutes (at least 3) have an unknown outcome, or one has been unknown for over an hour. |
| `webhook_delivery_failed` | Events for one of your webhook endpoints ended in the dead-letter queue in the last 7 days. |
| `reconciliation_discrepancy` | Open reconciliation items of a connection differ by more than `reconciliation_alert_threshold` in total, or a payment is missing on one side. |
| `payout_failed` | A provider could not send a [payout](payouts.md) to your bank. Ends when it is paid, when you mark it as received, or after 14 days. |
| `dispute_deadline` | Evidence for a [dispute](disputes.md) is due within 7 days. Sent again at 3 days and at 1 day. |
| `capture_failed` | A capture failed, so the money has not arrived. |
| `duplicate_charge` | A customer was charged twice for one order. |
| `refunded_twice` | A refund that the provider did not know, and that PayMesh had given up, went through after the same amount was refunded again. |
| `money_held` | A customer authorized a payment after it had ended, and the provider did not release the money. Void it in the provider's dashboard. |
| `refund_burst` | Refunds of the last hour are far above normal ([how it is decided](../operations/runbooks/suspicious-activity.md#refund-bursts)). |

An alert is sent once when it starts and once when it ends. It ends after the problem has been gone
for 10 minutes. The last five kinds describe something that happened, so they end without a
message. Ended alerts stay in the list for 90 days.

`reconciliation_alert_threshold` is a tenant setting in minor units (`PATCH /v1/admin/tenant`). The default, 0, alerts on every difference.

## Where alerts are sent

- **Live, no channel yet:** the owners of the account get an e-mail, if the
  [server sends e-mail](../reference/configuration.md#e-mail-and-security-keys).
- **With at least one channel:** only the active channels get alerts. Pausing your only channel
  stops all messages.
- **Test:** only to channels you add to the test environment.

Add a channel in the dashboard (**Alerts → Add channel**), then click **Test**. You can choose which
alerts each channel gets. Owners, admins and developers can manage channels.

| Type | What to enter |
|---|---|
| E-mail | One address. |
| Slack | The URL of an [incoming webhook](https://docs.slack.dev/messaging/sending-messages-using-incoming-webhooks/). |
| Microsoft Teams | The URL of a Teams workflow started by a webhook request that posts the card to a channel. Old Office 365 connector URLs [no longer work](https://learn.microsoft.com/en-us/microsoftteams/platform/webhooks-and-connectors/how-to/connectors-using). |
| Webhook | Your own HTTPS URL. The signing secret is shown once. |

The same address rules apply as for [webhook endpoints](webhooks.md#register-an-endpoint). URLs are
stored encrypted and never shown again.

## Webhook messages

```json
{
  "object": "alert_notification",
  "test": false,
  "livemode": true,
  "created_at": "2026-12-08T07:00:00.000Z",
  "changes": [
    {
      "change": "opened",
      "alert": {
        "id": "alr_...",
        "object": "alert",
        "kind": "dispute_deadline",
        "severity": "warning",
        "status": "open",
        "summary": "...",
        "details": {},
        "url": "https://pay.example.com/dashboard/disputes/dsp_...?mode=live&account=ten_...",
        "opened_at": "2026-12-08T07:00:00.000Z",
        "ended_at": null,
        "livemode": true
      }
    }
  ]
}
```

`change` is `opened`, `escalated` (more urgent than before) or `ended`. A test message has `test:
true` and no changes. Verify it [like any webhook](webhooks.md#signature-scheme): the headers
and the signature are the same. Use `PayMesh-Event-Id` to skip repeats.

Answer with a 2xx status. A 4xx answer other than 408 and 429 is final; anything else is tried up to
10 times. The channel shows the last error in the dashboard.

## API

`GET /v1/admin/alerts?status=open`, `GET|POST /v1/admin/alert_channels`,
`PATCH|DELETE /v1/admin/alert_channels/{id}`, `POST /v1/admin/alert_channels/{id}/test`. Reading
alerts needs the scope `analytics:read`; channels need `webhooks:read` and `webhooks:write`.

## Outside monitoring

Alerts come from the worker and the database, so they stop when the worker, PostgreSQL or the whole
server stops. Two things notice that from outside:

- **A heartbeat.** Set `PAYMESH_HEARTBEAT_URL` to a check of Healthchecks.io, Better Stack, Cronitor or
  your own monitor. A worker sends `POST <url>` every minute (`PAYMESH_HEARTBEAT_INTERVAL`) while it
  keeps up: the database answers, and neither the oldest event waiting to be sent nor the most overdue
  job has waited longer than `PAYMESH_HEARTBEAT_MAX_LAG` (5 minutes). When the server is down, or the
  workers are stuck, the pings stop and the monitor alerts. With `PAYMESH_HEARTBEAT_FAIL_URL` (for
  example `https://hc-ping.com/<uuid>/fail`) a worker that falls behind says so at once instead.

  The ping runs as a job, once per interval for the whole installation, whichever worker claims it.
  Its body is JSON, with no tenant data:

  ```json
  {"status":"ok","outbox_lag_seconds":0.4,"job_lag_seconds":0,"replica":"paymesh-worker-7d9f","version":"1.4.0","checked_at":"2026-12-22T10:00:00Z"}
  ```

  Set the monitor's period to the interval and its grace time to at least one more interval. The URL
  holds the monitor's token, so PayMesh never logs it. `paymesh_heartbeat_pings_total{result}` counts
  the pings. The [go-live report](going-live-checklist.md#start-with-the-automatic-check) and
  `paymesh doctor` warn while no heartbeat is set.
- **Prometheus**, which scrapes PayMesh from outside: see the [Prometheus alerts](../reference/metrics.md).
