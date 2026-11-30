# Configuration Structure

This directory contains Docker configuration files for Threadify Engine deployments.

## Directory Structure

```
config/
└── docker/
    └── config.docker.yaml   # Docker environment configuration
```

## Configuration Files

### Docker Configuration (`config/docker/config.docker.yaml`)
- **Purpose**: Threadify services configuration for containerized environments
- **Used by**: `threadify-engine` and `threadify-archiver` services
- **Mount paths**:
  - Engine: `/app/config/config.yaml`
  - Archiver: `/root/config/config.yaml`
- **Key sections**:
  - PostgreSQL connection settings (live state + durable history)
  - NATS message broker configuration
  - JWT authentication settings
  - Archiver service configuration

## Environment Variables

- `PS_STORAGE_USER`: PostgreSQL username (default: `td_engine`)
- `PS_STORAGE_PASSWORD`: PostgreSQL password (default: `tdtdtd`)

## Docker Compose Integration

```yaml
services:
  threadify-engine:
    volumes:
      - ./config/docker:/app/config:ro

  threadify-archiver:
    volumes:
      - ./config/docker:/root/config:ro
```
