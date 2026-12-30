# syntax=docker/dockerfile:1
FROM docker.io/library/golang:1.25-alpine3.21 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev COMMIT_HASH=unknown BUILD_DATE=unknown
RUN CGO_ENABLED=0 go build -o /agentusage -ldflags "-s -w \
    -X github.com/nurulislamz/agentusage/cmd.Version=${VERSION} \
    -X github.com/nurulislamz/agentusage/cmd.CommitHash=${COMMIT_HASH} \
    -X github.com/nurulislamz/agentusage/cmd.BuildDate=${BUILD_DATE}" .

FROM docker.io/library/alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 1000 agentusage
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
# Volumes mounted here get this user as their owner.
RUN mkdir -p .config/agentusage .local/state/agentusage
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s CMD wget -q --spider http://127.0.0.1:8080/healthz
ENTRYPOINT ["agentusage"]
# Listening on all interfaces needs AGENTUSAGE_SERVE_TOKEN, or --allow-public.
CMD ["serve", "--listen", ":8080", "--no-open"]
