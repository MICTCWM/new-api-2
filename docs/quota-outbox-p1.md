# Quota outbox / event ledger (P1)

This change adds an event-level idempotency ledger for wallet quota. The batch
is only an aggregation optimization; the correctness boundary is
`quota_event_ledger.event_id`.

## Enablement

Both switches default to `false`:

```env
QUOTA_OUTBOX_ENABLED=true
LOG_BATCH_ENABLED=true
```

`BATCH_UPDATE_ENABLED` remains the existing batch updater for used quota,
request count and token quota. P1 currently moves the wallet reservation
(`TryReserveUserQuota`) onto the event path; the later used-quota/request-count
increments still use the existing batch updater.

## Redis layout

- `quota:outbox` — stream of `intent`, `reserved`, `canceled`, `uncertain`
  events.
- `quota-applier` — consumer group.
- `quota:reserved_pending` — ZSET indexed by reservation time, used by the
  resolver instead of scanning event hashes.
- `quota:manual_pending` — events whose DECRBY/HSET window is uncertain; these
  require an operator and are never auto-applied.
- `quota:event:{event_id}` — event hash; terminal hashes expire after 7 days.

## Apply transaction

`ApplyEvents` does, in one MySQL transaction:

1. insert ledger rows with `ON CONFLICT DO NOTHING`;
2. verify `COUNT(DISTINCT event_id)` equals the input count for this user;
3. lock the user row;
4. sum only `state=0` ledger rows;
5. update `users.quota`, `used_quota`, `request_count` if the sums are non-zero;
6. mark the rows `state=1`.

`XACK` is a separate call and always uses Redis stream message IDs, never the
business `event_id`. A repeated event is a no-op; a repeated stream message only
gets acknowledged again.

## Failure semantics

- `DECRBY` succeeded but `HSET reserved` failed and compensation failed: the
  hash stays `deducting`, the event goes to `quota:manual_pending`, and the
  caller must not fall back to a database deduction.
- `XADD reserved` failed: the hash is `reserved/deducted=1`, the event is in
  the ZSET, and the resolver applies it and acknowledges the intent stream ID.
- `XACK` failed after commit: the ledger is `state=1`, so the resolver only
  acknowledges, never updates the user again.
- The stream path is not strict no-loss across a Redis data loss; the stated
  target is RPO <= 1s for the stream. The `DECRBY`/`HSET` window above is
  explicitly manual reconciliation.

## Consume log batching

When `LOG_BATCH_ENABLED=true`, only `RecordConsumeLog` is queued. The queue is
bounded at 10,000 entries; the worker flushes every 100 ms or at 200 entries.
A full queue falls back to a synchronous insert. Shutdown drains accepted logs.
Batch failures are retried row by row, not silently dropped. Non-consume logs
remain synchronous, and ClickHouse log databases bypass the in-process batcher.

## Tests

```bash
go test ./model -run 'TestApplyEvents|TestResolve|TestTryReserveUserQuotaOutbox|TestFlushLogBatch|TestEnqueueConsumeLog' -count=1
```

The tests use SQLite and miniredis, including the degraded `XADD reserved`
path, the `deducting` manual path, duplicate event replay, zero-delta batch,
user mismatch, and XACK with a business event ID (which must be a no-op).
