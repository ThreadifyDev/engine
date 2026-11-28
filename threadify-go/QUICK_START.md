# Threadify Engine - Quick Start Guide

## Start the Server

```bash
cd threadify-go

# Start PostgreSQL
make docker-up

# Run server
make run
```

Server: `http://localhost:8081`

## Run Tests

```bash
# Unit tests
go test -race ./internal/... ./pkg/...

# Rulebook runtime tests only
go test -race ./pkg/rulebook/... -v

# Shared module tests
(cd shared && go test -race ./...)
```

## Configuration

Edit `config/config.yaml`:

```yaml
server:
  port: 8081

postgres:
  url: "postgres://td_engine:tdtdtd@localhost:5434/threadify?sslmode=disable"
```

See [SELF_HOSTING.md](SELF_HOSTING.md) and [README.md](README.md) for full configuration and deployment details.
