# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS=linux
ARG TARGETARCH=amd64
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/carvera-bridge ./cmd/carvera-bridge

FROM scratch
COPY --from=builder /out/carvera-bridge /carvera-bridge
EXPOSE 8080 2222
ENTRYPOINT ["/carvera-bridge"]
