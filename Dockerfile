# syntax=docker/dockerfile:1
ARG BUILDPLATFORM
ARG TARGETARCH
ARG TARGETPLATFORM
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.25-alpine3.21 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev COMMIT_HASH=unknown BUILD_DATE=unknown BUILDPLATFORM TARGETARCH
RUN CGO_ENABLED=0 GOARCH=${TARGETARCH:-$(go env GOARCH)} go build -o /agentusage -ldflags "-s -w \
    -X github.com/nurulislamz/agentusage/cmd.Version=${VERSION} \
    -X github.com/nurulislamz/agentusage/cmd.CommitHash=${COMMIT_HASH} \
    -X github.com/nurulislamz/agentusage/cmd.BuildDate=${BUILD_DATE}" .
RUN apk add --no-cache ca-certificates tzdata && mkdir -p /home/agentusage/.config/agentusage /home/agentusage/.local/state/agentusage

# Debian, because the Antigravity CLI needs glibc. Mount agy at
# /home/agentusage/.local/bin/agy to read its quotas. Only COPY from here on, so
# that an image for another CPU builds without emulation.
FROM --platform=$TARGETPLATFORM docker.io/library/debian:bookworm-slim
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo
# Volumes mounted here get this user as their owner.
COPY --from=builder --chown=1000:1000 /home/agentusage /home/agentusage
COPY --from=builder /agentusage /usr/local/bin/agentusage
ARG VERSION=dev COMMIT_HASH=unknown BUILD_DATE=unknown
LABEL org.opencontainers.image.title="agentusage" \
      org.opencontainers.image.description="Shows how much of your AI coding quota is left." \
      org.opencontainers.image.source="https://github.com/nurulislamz/agentusage" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT_HASH}" \
      org.opencontainers.image.created="${BUILD_DATE}"

USER 1000:1000
ENV HOME=/home/agentusage
WORKDIR /home/agentusage
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s CMD ["bash", "-c", "exec 3<>/dev/tcp/127.0.0.1/8080 && printf 'GET /healthz HTTP/1.0\\r\\n\\r\\n' >&3 && grep -q '200 OK' <&3"]
ENTRYPOINT ["agentusage"]
# Listening on all interfaces needs AGENTUSAGE_SERVE_TOKEN, or --allow-public.
CMD ["serve", "--listen", ":8080", "--no-open"]
