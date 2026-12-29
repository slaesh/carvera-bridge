# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w -X github.com/slaesh/carvera-bridge/internal/api.BridgeVersion=${VERSION}" \
    -o /out/carvera-bridge ./cmd/carvera-bridge

FROM scratch
LABEL org.opencontainers.image.title="carvera-bridge" \
      org.opencontainers.image.description="Lightweight zero-CGO Go bridge for Makera Carvera CNC machines" \
      org.opencontainers.image.source="https://github.com/slaesh/carvera-bridge" \
      org.opencontainers.image.licenses="GPL-3.0-or-later"
COPY --from=builder /out/carvera-bridge /carvera-bridge
EXPOSE 8080 2222 3333/udp
ENTRYPOINT ["/carvera-bridge"]
