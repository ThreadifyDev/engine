# Threadify Engine - System Architecture

## Overview

Threadify Engine is a real-time workflow observability and validation engine built in Go. It serves REST APIs, GraphQL, MCP, and native gRPC / gRPC-Web (`threadify.v1.ThreadifyService`) connections for live thread operations, and the embedded web dashboard from a single binary. OpenTelemetry traces are ingested via the standalone `threadify-otel` collector bridge, which forwards spans to the Engine over gRPC (`threadify.v1.ThreadifyService`).

## High-Level Architecture

```text
┌─────────────────────────────────────────────────────────────────┐
│                         Client Layer                            │
├─────────────────────────────────────────────────────────────────┤
│  Threadify SDKs (JS/Py/Go) │ threadify-otel │ Dashboard │ REST/MCP │
└──────────────┬─────────────────────┬─────────────┬──────────────────┘
               │                     │             │
┌──────────────▼─────────────────────▼─────────────▼──────────────────┐
│                     Threadify Engine (Go)                           │
├─────────────────────────────────────────────────────────────────────┤
│  HTTP / GraphQL / MCP / gRPC & gRPC-Web Handlers (Gin + Connect)    │
├─────────────────────────────────────────────────────────────────────┤
│  Services: Thread · CodeRulebooks · Profiles · Jobs · Wait · Auth   │
├─────────────────────────────────────────────────────────────────┤
│  In-Process Thread Mirror Cache + Sandboxed JS Rulebook Engine  │
└──────────────┬────────────────────────────────┬─────────────────┘
               │                                │
     ┌─────────▼──────────┐           ┌─────────▼──────────┐
     │     PostgreSQL     │           │   NATS JetStream   │
     │ Live State +       │           │ Embedded / External│
     │ Durable Archive +  │           │ Archival & PubSub  │
     │ LISTEN / NOTIFY    │           └─────────┬──────────┘
     └─────────▲──────────┘                     │
               │                      ┌─────────▼──────────┐
               └──────────────────────┤  Archiver Workers  │
                                      └────────────────────┘
```

## Storage & Live State

- **PostgreSQL** is the sole persistent database, holding both live thread state (`thread_live_steps`, `thread_role_assignments`, `thread_waits`, `thread_rule_steps`, `thread_key_correlations`) and durable history (`threads`, `thread_step_states`, `thread_activities`, `rulebooks`, `rulebook_versions`, `entity_profile`).
- **In-memory thread mirror** (`ThreadMirrorStore`) caches active thread metadata and step history in-process per Engine instance, eliminating redundant database reads on hot paths while PostgreSQL `LISTEN`/`NOTIFY` keeps multi-instance replicas synchronized.
- **NATS JetStream** (embedded by default, or external for multi-replica deployments) queues asynchronous archival writes and delivers real-time notifications.

## Code Rulebooks

- Rulebooks are authored in TypeScript using `@threadify/rules`, compiled to CommonJS by `threadify rule sync`, and stored as immutable `rulebook_versions`.
- The Engine compiles and caches each version in memory and evaluates `before`, `on` (steps and thread events), and `after` rules deterministically inside a sandboxed JavaScript runtime (`pkg/rulebook`).

## Configuration

```yaml
server:
  host: "0.0.0.0"
  port: 8081
  public_url: "http://localhost:8081"
  browser_origin: "http://localhost:8081"

postgres:
  url: "$POSTGRES_URL"
  max_connections: 25
  max_idle_connections: 5

nats:
  mode: embedded
```

## Scaling & Health

- Multiple Engine replicas share the same **PostgreSQL** database and an **external NATS JetStream** cluster (`nats.mode: external`).
- `GET /health` checks PostgreSQL, NATS JetStream, and archival persistence health.
- `GET /metrics` exposes Prometheus metrics for HTTP, gRPC, archival, and database operations.
