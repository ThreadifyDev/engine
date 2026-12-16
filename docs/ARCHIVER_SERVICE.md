# Threadify Archiver Service

## Overview

The **Archiver** runs in-process in `--mode combined` (default) or standalone in `--mode writer`. It consumes asynchronous archival events from **NATS JetStream** and writes durable batches to **PostgreSQL**, keeping API and gRPC (`threadify.v1.ThreadifyService`) handlers fast and non-blocking.

## Architecture

```text
Engine API / gRPC → NATS JetStream (WorkQueue) → Archiver Consumers → PostgreSQL (Batched Writes)
```

### Consumers
- **Activity Log Consumer**: Persists hash-chained `thread_activities` rows.
- **Step State Consumer**: Upserts `thread_step_states` and `thread_successful_contexts` snapshots.
- **Thread / Ref / Access / Notification / Substep Consumers**: Persists thread lifecycle updates, external references, entity profile updates, access grants, validation notifications, and substeps.

### Reliability & Delivery
- JetStream streams use WorkQueue retention with explicit acknowledgements (`ACK` only after PostgreSQL commit).
- Transient PostgreSQL failures `NAK` and retry with backoff; messages remain durable in JetStream until acknowledged.
- Graceful shutdown (`SIGTERM`/`SIGINT`) drains in-flight batches before stopping.

### Metrics
- `threadify_archiver_stream_messages_consumed_total`
- `threadify_archiver_stream_consumption_errors_total`
- `threadify_archiver_batches_processed_total`
