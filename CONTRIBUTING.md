# Contributing to carvera-bridge

Thank you for your interest in contributing!

## Development Setup

No local Go installation is required if you have Docker:

```bash
make test     # runs go test -race -v ./... in golang:1.24-alpine
make generate # regenerates internal/api/generated/types.gen.go from openapi/openapi.yaml
make build    # builds static CGO_ENABLED=0 binary into dist/carvera-bridge
make docker   # builds the minimal FROM scratch Docker image
```

If you have Go 1.24+ locally, run `go vet ./... && go test -race ./...`.

## Conventions

- **Conventional Commits:** PR titles are checked in CI (`feat:`, `fix:`, `docs:`, `refactor:`, `perf:`, `chore:`).
- **OpenAPI Single Source of Truth:** Always update `openapi/openapi.yaml` first and regenerate Go DTOs via `make generate`. Never hand-duplicate API DTOs.
- **Layering:** Keep `internal/protocol`, `internal/xmodem`, `internal/transport`, `internal/machine`, and `internal/relay` free of `net/http` and generated OpenAPI imports.
- **Zero external Go dependencies:** Prefer the Go standard library so the static binary stays small and the licensing story stays simple.
- **Hardware safety:** Do not weaken path validation (`ValidateGcodePath`), safe-mode MDI checks, or E-Stop (`0x18`) bypass guarantees.

## Licensing

By submitting a contribution, you agree that your work will be licensed under **GPL-3.0-or-later** (see [LICENSE](./LICENSE)).
