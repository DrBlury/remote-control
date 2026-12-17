# syntax=docker/dockerfile:1

# Build context: repository root (see deploy/docker-compose.yml).
FROM rust:1-bookworm AS builder
WORKDIR /src
COPY proto ./proto
COPY agent ./agent
ARG VERSION=dev
WORKDIR /src/agent
# protoc is vendored by the build script, so no system packages are needed.
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/src/agent/target \
    RC_DEFAULT_AGENT_VERSION=${VERSION} cargo build --release --locked \
    && install -D target/release/remote-controller-agent /out/remote-controller-agent

# A full userland: shell commands and interactive terminals need a shell and
# the usual tools.
FROM debian:bookworm-slim AS runtime
RUN apt-get update \
    && apt-get install -y --no-install-recommends procps less nano curl ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=builder /out/remote-controller-agent /usr/local/bin/remote-controller-agent
WORKDIR /root
# Without a UTF-8 locale shells and GTK apps drop non-ASCII keyboard input.
ENV LANG=C.UTF-8
ENTRYPOINT ["/usr/local/bin/remote-controller-agent"]

# Development only (target "desktop"): a virtual screen with a small Xfce
# desktop for trying remote desktop in containers.
FROM runtime AS desktop
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        xvfb dbus-x11 xfce4-session xfwm4 xfce4-panel xfdesktop4 xfce4-settings \
        xfce4-terminal thunar mousepad adwaita-icon-theme fonts-dejavu-core x11-utils \
    && rm -rf /var/lib/apt/lists/*
COPY agent/packaging/docker/desktop-entrypoint.sh /usr/local/bin/desktop-entrypoint.sh
ENV DISPLAY=:0
ENTRYPOINT ["/usr/local/bin/desktop-entrypoint.sh"]

# The default image is the plain agent.
FROM runtime
