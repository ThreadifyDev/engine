# Threadify Documentation

## Quick Links
- [README](../README.md) - Project setup and getting started
- [Public Documentation](https://docs.threadify.dev) - User-facing guides and references

## Core Documentation

### Features
- **[Rulebooks](./RULEBOOKS.md)** - Code rulebook definitions, validation rules, and examples
- **[Browser SDK](./browser-sdk.md)** - Browser capability tokens, auto-capture, and gRPC-Web
- **[gRPC SDK Transport](./grpc-sdk.md)** - Native gRPC and gRPC-Web protocol, parity, and verification
- **[OTLP Trace Ingestion](./OTLP_INGESTION.md)** - Standalone `threadify-otel` bridge and Threadify span attributes
- **[Architecture](./ARCHITECTURE.md)** - System architecture and design decisions
- **[Archiver Service](./ARCHIVER_SERVICE.md)** - Event archival to Postgres

### Guides
- **[Personal AI Gateway](./PERSONAL_AI_GATEWAY.md)** - Configure Ollama or a custom model gateway, bearer authentication, TLS and client certificates

### Implementation
Technical documentation for developers working on Threadify internals.

- **[Agentic Onboarding](./implementation/AGENTIC_ONBOARDING.md)** - Explain or upload a process, review its understanding, and create generated resource drafts
- **[Agent Sidebar Plan](./implementation/AGENT_SIDEBAR_PLAN.md)** - Embedded agent sidebar architecture and tool surface
- **[Business Process Design Agent](./implementation/PROCESS_DESIGN_AGENT.md)** - Product direction and architecture for process analysis and resource generation
- **[Process Design API](./implementation/PROCESS_DESIGN_API.md)** - REST endpoints for process designs, uploads, and runs
- **[Code Profiles](./implementation/CODE_PROFILES.md)** - Code-defined entity profiles (`@threadify/profiles`) and compiled SQL metrics
- **[Profile Decisions](./implementation/PROFILE_DECISIONS.md)** - Profile-backed `before` rule decisions, pinning, and audit replay
- **[Profile Concurrency Plan](./implementation/PROFILE_CONCURRENCY_PLAN.md)** - Concurrency design for profile-backed decisions
- **[Profile View Frontend](./implementation/PROFILE_VIEW_FRONTEND.md)** - Saved entity profile overview layouts and frontend rendering
- **[NATS Messaging](./implementation/NATS_MESSAGING.md)** - NATS JetStream integration and WebSocket delivery

## Key Concepts

### Threads
A thread represents a complete business process - every step, participant, error, and decision from start to finish. Think of it as a distributed transaction log for your workflow.

### Steps
Individual actions within a thread. Each step has:
- **Name**: What happened (e.g., "payment_validated")
- **Status**: "success", "failed", or "error"
- **Context**: Business data associated with the step
- **Timestamp**: When it occurred

### Rulebooks
TypeScript code definitions (`@threadify/rules`) that enforce:
- Post-step and lifecycle rules (`on` step names, `$thread.*`, `$job.*`)
- Pre-execution gates (`before` rules with `ctx.deny(...)` and profile metrics via `ctx.profiles.*`)
- Expected step sequences (`ctx.next(...)` in `GUIDED` or `STRICT` mode) and step scope (`steps: { allow: threadify.DECLARED }`)
- SLA timers (`after`), thread duration limits (`maxDuration`), and durable follow-up actions (`ctx.triggerStep(...)`)

### Notifications
Real-time validation results delivered via WebSocket:
- **`"passed"`**: Step succeeded with no violations
- **`"violated"`**: Step has validation violations
- **`"none"`**: No validation performed (no rulebook)

## Architecture Overview

```
┌─────────────────────────────────────────────────────────────┐
│                        Client SDKs                          │
│              (JavaScript, Python, Go, etc.)                 │
└─────────────────────────────────────────────────────────────┘
                            ↓ WebSocket
┌─────────────────────────────────────────────────────────────┐
│                    Threadify Server (Go)                    │
│  ┌──────────────┐  ┌──────────────┐  ┌──────────────┐     │
│  │   Thread     │  │  Validation  │  │     NATS     │     │
│  │   Service    │→ │   Service    │→ │  Publisher   │     │
│  └──────────────┘  └──────────────┘  └──────────────┘     │
│         ↓                                      ↓            │
│  ┌──────────────┐                    ┌──────────────┐     │
│  │  PostgreSQL  │                    │     NATS     │     │
│  │ (Live State) │                    │  JetStream   │     │
│  └──────────────┘                    └──────────────┘     │
└─────────────────────────────────────────────────────────────┘
         ↓                                      ↓
┌──────────────────┐                  ┌──────────────────┐
│    Archiver      │                  │   WebSocket      │
│   (Consumer)     │                  │    Consumer      │
└──────────────────┘                  └──────────────────┘
         ↓                                      ↓
┌──────────────────┐                  ┌──────────────────┐
│    Postgres      │                  │     Clients      │
│   (Archive)      │                  │   (Real-time)    │
└──────────────────┘                  └──────────────────┘
```

## Data Flow

### Step Recording
1. Client records step via WebSocket
2. Server persists live state in PostgreSQL (with in-memory mirror)
3. Code rulebook checks (`on` / `before`; `on` also covers thread events such as `$thread.completed`) evaluate synchronously in the sandbox
4. Notification published to NATS
5. WebSocket delivers to subscribed clients
6. Archiver writes durable history to PostgreSQL

### Validation Flow
1. Load thread's pinned compiled code rulebook
2. Evaluate matching `on` (steps or thread events) or `before` rules
3. Persist step state and verdicts atomically in PostgreSQL
4. Publish notification to NATS with scope routing

## Development

### Running Locally
```bash
# Start dependencies
docker-compose up -d

# Run server (includes embedded broker and persistence runtime)
cd threadify-go
go run ./cmd/server
```

### Testing
```bash
# Unit tests
go test ./...

# Integration tests
go test -tags=integration ./...

# Test notifications
open test-notifications.html
```

## Contributing

When adding new features:
1. Update relevant documentation in `/docs`
2. Add tests for new functionality
3. Update user-facing docs in `documentation/` when changing public behavior
4. Create implementation docs for internal changes

## Support

For questions or issues:
- Check existing documentation
- Review implementation guides
- Open an issue on GitHub
