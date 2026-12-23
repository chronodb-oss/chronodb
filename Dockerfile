# Stage 1: Build (pin patch release for stdlib CVE fixes; bump when newer 1.26.x is out)
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Pure Go, so any platform can build for any other without emulation.
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
	-ldflags="-s -w -X github.com/chronodb-oss/chronodb/internal/server.Version=$VERSION" -o chronod ./cmd/chronod

# Stage 2: Runtime
FROM alpine:3.21
RUN addgroup -S chronodb && adduser -S -G chronodb chronodb \
	&& mkdir -p /data && chown chronodb:chronodb /data
WORKDIR /app
COPY --from=builder /app/chronod /app/chronod
USER chronodb
EXPOSE 50051
VOLUME ["/data"]
# Non-loopback bind requires CHRONODB_PASSWORD (or CHRONODB_ALLOW_INSECURE=1 for lab use).
HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 \
	CMD pgrep chronod >/dev/null || exit 1
CMD ["./chronod", "--db", "/data", "--addr", "0.0.0.0:50051"]
