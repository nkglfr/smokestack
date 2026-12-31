# smokestack container image — meant for tests and for people who already
# run everything in containers. For published measurements, prefer the
# native install (install.sh): see the disclaimer in DEPLOY.md § 12.
FROM golang:1.26-alpine AS build
# The fourth place the Go patch is named, with ci.yml, release.yml and the
# Makefile's AUDIT_TOOLCHAIN; ci.yml says why a named patch rather than
# whatever the image carries. `docker build` inherits nothing from the job's
# environment, so without this line the image is compiled with whatever Go
# the base image happens to hold -- which is how the 0.8.8 image was built
# outside the very mechanism that release exists to deliver.
# scripts/toolchain-check.sh fails the build if the four stop agreeing.
ENV GOTOOLCHAIN=go1.26.12
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=docker
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-s -w -X main.Version=${VERSION} -X main.BuildDate=$(date -u +%Y-%m-%d)" \
      -o /smokestack .

FROM alpine:3.23
# `apk upgrade` before `apk add`, and it is not redundant with the tag above.
# alpine:3.23 is a snapshot built on a given day; the 3.23 package repository
# keeps receiving security patches after it. So a rebuild resolves the tag to
# the newest snapshot and still installs whatever was frozen into it, which is
# how three fixed openssl and busybox advisories ended up in this image while
# the fixes sat published in the repository the image was pulling its own
# packages from. Upgrading here means a rebuild carries the patches the day
# Alpine publishes them rather than the day Docker Hub rolls a new snapshot.
# This costs nothing in reproducibility that a floating tag and --no-cache had
# not already spent.
RUN apk upgrade --no-cache && \
    apk add --no-cache ca-certificates tzdata libcap && \
    adduser -S -D -H -u 10001 smokestack && \
    mkdir -p /var/lib/smokestack && chown smokestack /var/lib/smokestack
COPY --from=build /smokestack /usr/local/bin/smokestack
# ICMP needs raw sockets. The capability is carried by the binary, so the
# container can run as a normal user; start it with --cap-add=NET_RAW.
RUN setcap cap_net_raw+ep /usr/local/bin/smokestack
USER smokestack
VOLUME /var/lib/smokestack
ENV SMOKESTACK_LISTEN_IP=0.0.0.0 SMOKESTACK_LISTEN_PORT=8080
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=10s \
  CMD wget -qO- "http://127.0.0.1:${SMOKESTACK_LISTEN_PORT}/healthz" >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/smokestack"]
CMD ["-config", "/var/lib/smokestack/config.json"]
