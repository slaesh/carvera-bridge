# AGENTS.md — carvera-bridge

Guidance for developers and AI agents working on `carvera-bridge`.

## Overview
`carvera-bridge` is a lightweight, zero-CGO Go daemon packaged as a tiny Docker image (`FROM scratch`, `~10 MB`, `linux/amd64` + `linux/arm64`) that bridges a **Makera Carvera** (NXP LPC1768/1769 running Smoothieware/Community Firmware) over **USB Serial** (or **WiFi TCP `:2222`** fallback) onto Ethernet/LAN:

- **HTTP REST + WebSocket API (`:8080/api/v1`)** for OpenCAM Studio, scripts, and Home Assistant.
- **Controller Compatibility Relay (`TCP :2222` + `UDP :3333` beacon)** so Makera / Carvera Community Controller can discover and control the USB-attached machine over LAN.

## Single Source of Truth: OpenAPI
- **`openapi/openapi.yaml`** is the single source of truth for all HTTP request/response types, error envelopes, and WebSocket event schemas.
- **Never hand-duplicate API DTOs** in Go or TypeScript! Regenerate server types (`internal/api/generated/types.gen.go`) via `oapi-codegen` and TypeScript client/types via `openapi-typescript` / `openapi-generator-cli` whenever `openapi/openapi.yaml` changes.
- Keep `internal/protocol`, `internal/xmodem`, `internal/transport`, `internal/machine`, and `internal/relay` free of HTTP/OpenAPI dependencies.

## Critical Protocol Invariants (verified against `Carvera_Controller` & `Carvera_Community_Firmware`)
1. **Makera Binary Frame Layout (Big-Endian):**
   - `0x86 0x68 | length(2) | type(1) | payload(N) | crc16(2) | 0x55 0xAA`
   - `length = 1 + N + 2` (`MAX_FRAME_DATA_LENGTH = 8200`)
   - `CRC-16/CCITT` (`poly = 0x1021`, `init = 0x0000`) covers `length + type + payload`.
2. **Command vs. File-Start Framing:**
   - `PTYPE_CTRL_MULTI` (`0xA2`): **one command per frame, NO trailing `\n`** (trailing `\n` breaks numeric parsers like `strtol`!).
   - `PTYPE_FILE_START` (`0xB0`): **MUST end with `\n`**.
   - `PTYPE_CTRL_SINGLE` (`0xA1`): exactly 1 realtime byte (`?`, `!`, `~`, `0x18`).
3. **Carvera Escaping:**
   - Spaces in SD paths → `0x01`
   - `?` → `0x02`, `&` → `0x03`, `!` → `0x04`, `~` → `0x05`
4. **Protocol Detection & Mid-Session Switch:**
   - Send `echo echo\n` up to 3×; reply containing `echo` → `smoothie`, otherwise → `makera`.
   - Outside XMODEM transfers, switch to `makera` if `0x86 0x68` appears on the wire or firmware announces `M485`.
5. **Safety Rules:**
   - `E-Stop` / `abort` (`0x18`) **must bypass** polling/transfer queues and write immediately when the bridge owns the transport.
   - `DELETE /api/v1/files` is strictly restricted to `/sd/gcodes/`; never allow path traversal or deleting `/sd/config.txt`, `/sd/config.default`, or `/sd/FIRMWARE.CUR`.
   - Never modify anything on the machine during `backup` / `info` / `files` read operations.
   - While a desktop controller is connected to the TCP `:2222` relay (`owner = "relay"`), REST write operations MUST return `409 Conflict`.

## Commands
- `go test -race ./...` (or `make test` via Docker if local Go is not installed)
- `make generate` — regenerate Go DTOs from `openapi/openapi.yaml`
- `make build` — build static `CGO_ENABLED=0` binary
- `make docker` — build minimal `FROM scratch` Docker image
- Custom firmware build, upload, MD5 verification, and flashing runbook: [docs/FIRMWARE_FLASHING.md](docs/FIRMWARE_FLASHING.md)
