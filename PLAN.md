# Carvera Linux-SBC Bridge — Umsetzungsplan

Siehe auch [AGENTS.md](./AGENTS.md) und [openapi/openapi.yaml](./openapi/openapi.yaml).

## Ziel
Leichtgewichtige **Go-Bridge (`CGO_ENABLED=0`)** im Docker-Container (`~10 MB`, `FROM scratch`, `linux/amd64` + `linux/arm64`), die eine per USB (oder WiFi-TCP-Fallback) verbundene Makera Carvera über Ethernet/LAN bereitstellt:

1. **HTTP REST + WebSocket API (`:8080/api/v1`)** — OpenAPI-generierte Schnittstellen für OpenCAM Studio, Scripts & Home Assistant.
2. **Transparenter Controller-Relay (`TCP :2222` + `UDP :3333` Beacon)** — Makera / Community Controller erkennt die USB-Carvera automatisch im LAN.
3. **100 % Testabdeckung ohne echte Hardware** durch `internal/mock/carvera_mock.go` (inkl. CRC-16, Framing, Status-Reports, XMODEM-8K).

## Module
- `openapi/openapi.yaml` — Single Source of Truth für alle API-DTOs & WS-Events.
- `internal/protocol` — CRC-16/CCITT, Makera Binary Framing, Auto-Detect (`makera`/`smoothie`), Escaping, Bracket-Status-Parser (`<State|MPos:...|WPos:...>`).
- `internal/xmodem` — Framed XMODEM-8K + Legacy 128B (Send/Recv/Retry/Cancel).
- `internal/transport` — Unified `Transport` interface (`tcp`, `serial`, in-memory pipe for tests).
- `internal/machine` — Single-Owner Session Arbiter, Status Poller, E-Stop Bypass (`0x18`), Safety Path-Guard, ZIP-Backup (`SHA256SUMS`).
- `internal/relay` — Transparenter TCP `:2222` Proxy + UDP `:3333` Announcer.
- `internal/api` — Generated OpenAPI DTOs (`types.gen.go`), REST handlers, Bearer-Auth, CORS, WebSocket Hub.
- `internal/mock` — Vollständige Mock-Carvera für Unit- und Integrationstests.
- `cmd/carvera-bridge` — Entrypoint mit Env-/Flag-Konfiguration und Graceful Shutdown.
