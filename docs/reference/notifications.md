# Notifications

Status: Stable — current durable notification configuration and webhook/chat/email delivery contract.

Sandman delivers durable notifications for operational events through
webhook, chat, and email integrations. Configuration and delivery state live
under the `notifications/` state root (`config.json`, `state.json`) and are
included in backups.

## Configuration

- `GET /api/v1/notifications` or `GET /api/v1/notifications/status` returns
  config plus pending/delivered/dead delivery records.
- `PUT /api/v1/notifications` validates and saves strict JSON config.
- `POST /api/v1/notifications/test` enqueues a test event (optional
  `eventId`, `eventType`, `pipeline`, `jobId`, `state`, `reason`, `fields`).
- `sandman notifications status [--json]`
- `sandman notifications set --file config.json [--json]` (`-` reads stdin)
- `sandman notifications test [--event notification.test] [--reason ...] [--json]`

Example:

```json
{
  "schemaVersion": 1,
  "enabled": true,
  "maxAttempts": 5,
  "retryBaseDelay": "1s",
  "retryMaxDelay": "5m",
  "integrations": [
    {
      "id": "ops-chat",
      "type": "chat",
      "enabled": true,
      "events": ["job.failure", "backup.failure", "quota.*"],
      "url": "https://chat.example.invalid/webhook",
      "chatFormat": "slack",
      "template": "{{.Type}}: {{.Pipeline}} {{.JobID}} {{.Reason}}"
    },
    {
      "id": "pager",
      "type": "webhook",
      "enabled": true,
      "events": ["backup.failure"],
      "url": "https://hooks.example.invalid/sandman",
      "secretRef": "pager-webhook-token"
    },
    {
      "id": "mail",
      "type": "email",
      "enabled": true,
      "events": ["job.failure"],
      "secretRef": "smtp-password",
      "email": {
        "host": "smtp.example.invalid",
        "port": 587,
        "from": "sandman@example.invalid",
        "to": ["ops@example.invalid"],
        "username": "sandman"
      }
    }
  ]
}
```

Validation rejects unknown fields, unsupported schema versions, out-of-range
attempts (1..20, default 5), non-positive or inverted retry delays (default
1s base / 5m max), duplicate/unsafe integration IDs, unknown types, invalid
chat formats, non-http(s) URLs (URLs with embedded credentials are rejected),
invalid templates, invalid secret references, and incomplete email configs
(port defaults to 587).

## Events and filters

Emitted event types include `job.success`, `job.failure`, `job.killed`,
`job.skipped`, `backup.success`, `backup.failure`, `quota.refused`, and test
events such as `notification.test`. `events` filters support exact types,
`*`, and `prefix.*`; an empty filter matches every event. Disabled
integrations receive nothing.

Events are deduplicated by deterministic event ID (`job:<jobId>:<state>`,
`backup:<startedAt>:<status>`, `quota:<jobId>`, or explicit test event ID):
enqueueing the same event again creates no new deliveries.

## Templates and formats

Templates use Go `text/template` over the event document (`ID`, `Type`,
`Timestamp`, `Pipeline`, `JobID`, `State`, `Reason`, `Fields`). Without a
template:

- Webhook posts the sanitized event JSON.
- Chat posts `{"text": ...}` for `slack`, `{"content": ...}` for `discord`,
  or a generic JSON wrapper.
- Email sends a plain-text summary with subject `Sandman <event type>`.

Webhook/chat requests use `Content-Type: application/json`; when `secretRef`
is set, the resolved secret is sent as `Authorization: Bearer <value>`.
Email uses SMTP with `smtp.SendMail` and `PlainAuth` when `username` is set;
the resolved secret is the SMTP password.

## Retry, durability, and redaction

Deliveries are persisted before sending with attempt count, max attempts,
next-attempt time, status (`pending`, `delivered`, `dead`), last status code,
and redacted last error. Failed attempts back off exponentially from
`retryBaseDelay` to `retryMaxDelay`; after `maxAttempts` the delivery becomes
`dead` and is not retried again. Pending deliveries and their next-attempt
times survive restarts, and duplicate events remain deduplicated across
restart. Delivery state retains at most the newest 2000 records, pruning
oldest delivered/dead entries.

Secret values are resolved from the secret store by name only at delivery
time; `secretRef` names (not values) appear in config. Before persistence and
delivery, event fields are sanitized: sensitive keys (`secret`, `token`,
`password`, `authorization`, `credential`, `apiKey`) become `[REDACTED]` and
configured secret values are replaced everywhere in event text and errors.
Delivery errors redact secret values, URL query credentials, and common
`token=/password=/secret=` parameter patterns; response bodies are truncated
and never include secrets in status/state. Integration URLs themselves are
operator config, so avoid embedding tokens in URL paths and prefer
`secretRef`. Tests: `notifications_test.go`
(`TestNotificationConfigValidationFilteringAndDeduplication`,
`TestNotificationRetriesRestartRedactionAndBoundedDead`,
`TestNotificationEmailTemplateAndFailureRedaction`).
