# carvera-bridge

Lightweight, zero-CGO **Go** bridge (`~10 MB` `FROM scratch` Docker image, `linux/amd64` + `linux/arm64`) that exposes a **Makera Carvera** (Smoothieware / Community Firmware) over Ethernet/LAN with:

- **HTTP REST + SSE Live-Status API (`:8080/api/v1`)** defined in [`openapi/openapi.yaml`](./openapi/openapi.yaml)
- **Controller Relay (`TCP :2222` + `UDP :3333` beacon)** for Makera / Carvera Community Controller
- **Read-only Backup ZIP endpoint (`POST /api/v1/backup`)** with `SHA256SUMS`
- **Safe-Mode Guards** (`DELETE` restricted to `/sd/gcodes/`, destructive MDI blocked, `409 Conflict` while relay owns transport)

## Quick Start (Docker)

```bash
docker compose up -d --build
```

Or directly via Go / Docker test runner:

```bash
make test     # go test -race -v ./... (in golang:1.24-alpine)
make generate # regenerate Go DTOs from openapi/openapi.yaml
make docker   # build minimal FROM scratch image
```

See [AGENTS.md](./AGENTS.md) and [PLAN.md](./PLAN.md) for architecture & protocol invariants.
