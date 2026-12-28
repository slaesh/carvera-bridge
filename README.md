# carvera-bridge

Lightweight, zero-CGO **Go `1.24`** bridge (`8.46 MB` `FROM scratch` Docker image, `linux/amd64` + `linux/arm64`) that exposes a **Makera Carvera** (Smoothieware / Community Firmware) over Ethernet/LAN with:

- **HTTP REST + SSE Live-Status API (`:8080/api/v1`)** defined in [`openapi/openapi.yaml`](./openapi/openapi.yaml)
- **Controller Relay (`TCP :2222` + `UDP :3333` beacon)** for Makera / Carvera Community Controller
- **Read-only Backup ZIP endpoint (`POST /api/v1/backup`)** with `SHA256SUMS`
- **Safe-Mode Guards** (`DELETE` restricted to `/sd/gcodes/`, destructive MDI blocked, `409 Conflict` while relay owns transport)

## OpenAPI Single Source of Truth

- **Go DTOs:** generated into `internal/api/generated/types.gen.go` via `oapi-codegen@v2.4.1` (`make generate`).
- **OpenCAM Studio client:** generated in the companion repo (`slaesh/dithering`) via `pnpm bridge:sync` → `src/core/bridge/schema.gen.ts` (consumed by `/live` and the `An Carvera` MD5-skip upload button in PCB Studio).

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

## Releases & CI

Managed via `.github/workflows/ci-release.yml` + `release-please`:
- PR / `main` pushes cancel superseded runs and publish `:edge`, `:sha-*`, `:pr-*` images to GHCR.
- Tagged releases (`v1.0.0`) are never cancelled and publish multi-arch (`amd64` + `arm64`) `:1.0.0`, `:1.0`, `:1`, `:latest` images plus the `openapi.yaml` release asset.

See [AGENTS.md](./AGENTS.md) and [PLAN.md](./PLAN.md) for architecture & protocol invariants.
