# syntax=docker/dockerfile:1

# Thin wrapper over the published Threadify Engine OCI image so Cloudflare Containers
# builds do not require private Go module deploy keys.
ARG THREADIFY_ENGINE_VERSION=latest
FROM ghcr.io/threadifydev/engine:${THREADIFY_ENGINE_VERSION}

# Cloudflare Containers routes Worker traffic to the container's defaultPort (8081).
ENV SERVER_PORT=8081
EXPOSE 8081
