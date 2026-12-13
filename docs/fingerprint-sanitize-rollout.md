# Upstream fingerprint sanitization — rollout and rollback

## Switches

Registered as `fingerprint_sanitize` in the options table (hot-reloadable via the
admin option API, effective on the next config read):

| key | default | effect |
|---|---|---|
| `fingerprint_sanitize.enabled` | `true` | master switch; `false` restores legacy behavior |
| `fingerprint_sanitize.header_whitelist` | `true` | only Content-Type / Content-Length / Transfer-Encoding / Retry-After pass through |
| `fingerprint_sanitize.error_body` | `true` | errors are rebuilt from the fixed `ClientError` enum |
| `fingerprint_sanitize.log_redaction` | `true` | logs.content becomes `status_code=..., <code>`, vendor fields move to `log_payloads` |
| `fingerprint_sanitize.channels` | `[]` | rollout scope; empty = all channels |
| `fingerprint_sanitize.groups` | `[]` | rollout scope; empty = all groups |
| `fingerprint_sanitize.raw_body_limit` | `65536` | bytes kept for admins |
| `fingerprint_sanitize.raw_retention_days` | `30` | cleanup window |

Suggested rollout: set `channels` to one canary channel first, run
`scripts/fingerprint_selftest.sh`, then clear the list.

## Database

`log_payloads` is created by `AutoMigrate` in the primary database. Manual
migration files:

- up: `scripts/migrations/20261213_log_payloads.up.sql`
- down: `scripts/migrations/20261213_log_payloads.down.sql`

The table is admin-only. `GET /api/log/raw/:id` returns the snapshot;
`GET /api/log/upstream_error_metrics` returns mapped/unmapped counters per
channel.

## Historical cleanup

```bash
# inspect first (dry-run is the default)
go run ./scripts/cleanup_upstream_logs

# write in batches (--apply is required)
go run ./scripts/cleanup_upstream_logs --apply --batch=500 --limit=100000
```

The script rewrites `logs.content` to `status_code=<n>, upstream_error`, removes
`error_code`, `error_type`, `channel_id`, `channel_name`, `channel_type`,
`admin_info` from `other`, and stores them (plus the original content) in
`log_payloads`. ClickHouse log databases are refused; run `ALTER TABLE ... UPDATE`
manually there.

## Rollback

1. Switch level (fastest, no rebuild): set `fingerprint_sanitize.enabled=false`.
2. Code level: redeploy the previous image (e.g. `v1.0.0-rc.129`).
3. Schema level: run `20261213_log_payloads.down.sql` (`DROP TABLE log_payloads`).
   The `logs` table structure was not changed.

## Nginx cleanup after verification

Remove the temporary patch from `/data/newds-proxy/conf.d/tls.conf`:

- `proxy_hide_header x-request-id / x-trace-id / x-new-api-version;`
- `proxy_set_header Accept-Encoding "";`
- `sub_filter_types application/json text/event-stream;`
- the four `sub_filter` rules (400002 rewrite, English rewrite, distributor removal)

Backups: `tls.conf.bak.20261213-194049`, `tls.conf.bak.20261213-194551`.
`server_tokens off;` can stay.

## Known limits

- ClickHouse log databases need a separate DDL for `log_payloads` if the primary
  database is not the log database (the model uses the primary DB by design).
- Audio/file endpoints lose `Content-Disposition`; clients that rely on the
  filename from headers must be checked before full rollout. The video content
  proxy additionally allows `Content-Range` / `Accept-Ranges` for playback seek.
- Claude and Gemini native endpoints keep their own envelopes (`{"type":"error",...}`
  and `{"error":{"code":<int>,"status":"..."}}`) with the same fixed messages.
- Realtime/websocket errors use the OpenAI error frame with the sanitized text.
- The admin log list merges `error_code`/`channel_*`/`admin_info` back from
  `log_payloads`; the `logs` table itself stays clean.
