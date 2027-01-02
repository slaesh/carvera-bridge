# carvera-bridge

Lightweight, zero-CGO **Go 1.24** daemon (`~10 MB` `FROM scratch` Docker image, `linux/amd64` + `linux/arm64`) that bridges a **Makera Carvera** (Smoothieware / Community Firmware) over USB Serial (or WiFi TCP fallback) onto your Ethernet/LAN.

```text
                        ┌──────────────────────────────────────────────┐
                        │               carvera-bridge                 │
  Makera Carvera ───────┼── USB Serial / WiFi TCP :2222                │
  (C1 / CA1 / Z1)       │                                              │
                        │   ├── HTTP REST + SSE API   (:8080/api/v1)   │──► Scripts, CAM, Home Assistant
                        │   └── Controller Relay      (TCP :2222)      │──► Makera / Community Controller
                        │       + UDP :3333 beacon    (optional)       │
                        └──────────────────────────────────────────────┘
```

## Features

- **HTTP REST + Server-Sent Events (SSE) API (`:8080/api/v1`)** — single source of truth in [`openapi/openapi.yaml`](./openapi/openapi.yaml)
- **Controller Compatibility Relay (`TCP :2222` + optional `UDP :3333` beacon)** — lets Makera / Carvera Community Controller discover and operate a USB-attached machine over LAN
- **Zero-dependency Go binary** — pure-Go Linux serial transport (no CGO), static binary, `FROM scratch` image
- **Read-only Backup ZIP (`POST /api/v1/backup`)** — async by default (`?async=false` for sync stream), includes `version.txt`, `sd_listing.txt`, configs, `FIRMWARE.CUR`, `firmware.bin`, and `SHA256SUMS`
- **Safe-Mode Guards** — `DELETE` restricted strictly to `/sd/gcodes/`, destructive MDI commands blocked by default, `409 Conflict` while a relay client owns the transport, mandatory Bearer token for non-loopback HTTP listeners

## ⚠️ Safety & Disclaimer

> **This software controls real CNC milling and laser hardware.**
>
> - Provided **"AS IS"**, without warranty of any kind (see [LICENSE](./LICENSE)).
> - **Never leave a CNC or laser machine unattended.**
> - `carvera-bridge` and its `POST /api/v1/job/abort` endpoint are **not** certified safety devices and do **not** replace a physical hardware E-Stop switch.
> - **Not affiliated with Makera.** *Makera* and *Carvera* are trademarks of their respective owners.

## Supported Hardware & Firmware

| Machine | Firmware | Notes |
| --- | --- | --- |
| Carvera (C1) | Stock & Community Firmware | USB Serial + WiFi TCP supported; high-speed baud upgrade requires Community Firmware `>= 2.1.0` |
| Carvera Air (CA1) | Stock & Community Firmware | Same transport & protocol support |
| Makera Z1 / Z1 Pro | Community Firmware | Connects at initial baud rate; runtime baud upgrade is skipped automatically if unsupported |

## Quick Start (Docker)

### `docker run` (USB Serial)

```bash
docker run -d --name carvera-bridge --restart unless-stopped \
  --network host \
  --device /dev/ttyACM0:/dev/ttyCarvera \
  -v carvera-bridge-data:/data \
  -e CARVERA_TRANSPORT=serial:///dev/ttyCarvera?baud=115200 \
  -e CARVERA_TOKEN="$(openssl rand -hex 24)" \
  -e CARVERA_BACKUP_DIR=/data/backups \
  -e CARVERA_SETTINGS_FILE=/data/settings.json \
  ghcr.io/slaesh/carvera-bridge:latest
```

### `docker compose`

See [`docker-compose.yml`](./docker-compose.yml) for a ready-to-edit template. Copy it, set a strong `CARVERA_TOKEN` (for example via `.env`), adjust the USB device mapping, and run:

```bash
docker compose up -d
```

### Persistent USB symlink (`udev`)

To prevent `/dev/ttyACM0` / `/dev/ttyUSB0` from shifting across reboots, add a udev rule on the Docker host (verify `idVendor`/`idProduct` via `lsusb` or `udevadm info -a -n /dev/ttyACM0`):

```udev
SUBSYSTEM=="tty", ATTRS{idVendor}=="0403", ATTRS{idProduct}=="6001", SYMLINK+="ttyCarvera", MODE="0660", GROUP="dialout"
```

Reload with `sudo udevadm control --reload-rules && sudo udevadm trigger`.

### WiFi TCP / Auto-Discovery Mode

Leave `CARVERA_TRANSPORT` empty to auto-discover a machine via UDP `:3333` broadcast, or set `CARVERA_TRANSPORT=tcp://<machine-ip>:2222`.

## Configuration Reference

Every flag can also be passed via environment variable:

| Env Var | Flag | Default | Description |
| --- | --- | --- | --- |
| `CARVERA_TRANSPORT` | `-transport` | `""` | `tcp://host:port` or `serial:///dev/ttyCarvera?baud=115200` (auto-discovers UDP `3333` when empty) |
| `CARVERA_SERIAL_TARGET_BAUD` | `-serial-target-baud` | `1500000` | Optional runtime USB baud upgrade for Community Firmware `>= 2.1.0` (`0` to disable) |
| `CARVERA_LISTEN` | `-listen` | `:8080` | HTTP API listen address |
| `CARVERA_TOKEN` | `-token` | `""` | **Required** Bearer token unless listening on loopback or `-allow-insecure` is set |
| `CARVERA_ALLOW_INSECURE` | `-allow-insecure` | `false` | Allow starting without `CARVERA_TOKEN` on non-loopback addresses (not recommended) |
| `CARVERA_ALLOW_ORIGIN` | `-allow-origin` | `""` | Optional comma-separated CORS `Access-Control-Allow-Origin` allowlist (e.g. `http://localhost:5173,http://carvera-bridge`; empty disables CORS headers) |
| `CARVERA_RELAY` | `-relay` | `""` | Optional TCP controller relay listen address (e.g. `:2222`). Disabled by default. |
| `CARVERA_RELAY_MODE` | `-relay-mode` | `exclusive` | Relay mode: `exclusive` (legacy single-client proxy) or `multiplex` (opt-in frame-aware Makera multi-controller + REST) |
| `CARVERA_RELAY_MAX_CLIENTS` | `-relay-max-clients` | `4` | Maximum concurrent TCP clients when `CARVERA_RELAY_MODE=multiplex` |
| `CARVERA_FEATURES` | `-features` | `""` | Optional feature-flag overrides (e.g. `-baud_upgrade,-ls_hidden`); evaluated matrix is logged on connect. Currently `-baud_upgrade` and `-ls_hidden` gate runtime behavior; remaining flags are logged for upcoming API exposure |
| `CARVERA_ADVERTISE_IP` | `-advertise-ip` | `""` | Host IP announced on the UDP `:3333` discovery beacon (required to enable beacon) |
| `CARVERA_NAME` | `-name` | `Carvera_Bridge` | Machine name reported by `/api/v1/info` and the UDP beacon |
| `CARVERA_SAFE_MODE` | `-safe-mode` | `true` | Block destructive console/MDI commands (`rm`, `mv`, `cp`, `mkdir`, `format`, `config-set`, `config-default`, `config-restore`, `reset`, `update`, `upload`, `download`) |
| `CARVERA_BACKUP_DIR` | `-backup-dir` | `/tmp/carvera-backups` | Directory for async backup ZIP archives (mount a volume in Docker!) |
| `CARVERA_SETTINGS_FILE` | `-settings-file` | `""` | Optional JSON path for persisting runtime bridge settings across restarts |
| `CARVERA_POLL_RUN_MS` | `-poll-run-ms` | `250` | Status poll interval while running/jogging/homing (ms) |
| `CARVERA_POLL_IDLE_MS` | `-poll-idle-ms` | `1000` | Status poll interval while idle (ms) |
| `CARVERA_POLL_ALARM_MS` | `-poll-alarm-ms` | `2000` | Status poll interval while alarm/hold/offline (ms) |
| `CARVERA_CONNECT_FLUSH` | `-connect-flush` | `true` | Flush stale bytes with `echo` on connect |
| `CARVERA_POLL_PARSER_STATE` | `-poll-parser-state` | `true` | Periodically poll `$G` modal parser state while idle |
| `CARVERA_LOG_LEVEL` | `-log-level` | `info` | Diagnostic ring-buffer log level (`error`, `warn`, `info`, `debug`) |

## HTTP API & Live Events

All endpoints are specified in [`openapi/openapi.yaml`](./openapi/openapi.yaml) (also attached to each GitHub Release).

- **Authentication:** `Authorization: Bearer <CARVERA_TOKEN>` is required on all mutating endpoints, downloads, backups, and SSE `/api/v1/events` (which also accepts `?token=<CARVERA_TOKEN>` for browser `EventSource`).
- **JSON Content-Type:** `POST`/`PATCH` JSON endpoints require `Content-Type: application/json` (`415 Unsupported Media Type` otherwise) to prevent browser CSRF from `text/plain` forms.
- **Upload Limit:** G-code uploads are capped at `32 MiB` and return `413 Payload Too Large` rather than truncating silently.
- **Ownership:** While a desktop controller is connected to the TCP relay, REST write operations return `409 Conflict`.

Key endpoints:
- `GET /health`, `GET /api/v1/info`, `GET /api/v1/status`, `GET /api/v1/anchors`
- `GET /api/v1/events` — Server-Sent Events (`text/event-stream`) live status stream
- `GET /api/v1/files`, `POST /api/v1/files/upload`, `GET /api/v1/files/uploads/{id}`, `POST /api/v1/files/mkdir`, `DELETE /api/v1/files`, `GET /api/v1/files/download`
- `POST /api/v1/backup`, `GET /api/v1/backups`, `GET /api/v1/backups/{id}`, `GET /api/v1/backups/{id}/download`
- `POST /api/v1/firmware/update`, `GET /api/v1/firmware/updates`, `GET /api/v1/firmware/updates/{id}` — staged upload, read-back MD5/SHA-256 verification, optional pre-update backup (`backup=true`), atomic swap (`firmware.bin` → `firmware.old`), optional `reset=true` + reconnect wait (requires `?confirm=true` when Safe Mode is enabled)
- `POST /api/v1/job/play`, `POST /api/v1/job/pause`, `POST /api/v1/job/resume`, `POST /api/v1/job/abort`
- `POST /api/v1/control/override`, `POST /api/v1/mdi`, `GET/PATCH /api/v1/settings`, `GET /api/v1/logs`

## Using the Controller Relay (`TCP :2222`)

> **Security note:** The Makera binary protocol over TCP `:2222` has **no built-in authentication**. Only enable `CARVERA_RELAY` on a trusted, segmented LAN. Anyone who can reach port `:2222` gets raw machine access and bypasses REST Safe-Mode guards.

1. Set `CARVERA_RELAY=:2222` and `CARVERA_ADVERTISE_IP=<your-docker-host-lan-ip>` (required for the UDP `:3333` discovery beacon).
2. Open Makera Controller or Carvera Community Controller on the same LAN.
3. The machine appears automatically under `CARVERA_NAME` (or connect directly to `<host-ip>:2222`).
4. While connected, `carvera-bridge` switches ownership to `relay`, rejects REST write requests with `409 Conflict`, and keeps passively decoding status frames for SSE `/api/v1/events`.

## Home Assistant Example

```yaml
rest:
  - resource: http://127.0.0.1:8080/api/v1/status
    scan_interval: 5
    sensor:
      - name: "Carvera State"
        value_template: "{{ value_json.machine.state | default('Offline') }}"
      - name: "Carvera Job Progress"
        unit_of_measurement: "%"
        value_template: "{{ value_json.machine.job.percent | default(0) }}"

rest_command:
  carvera_abort:
    url: http://127.0.0.1:8080/api/v1/job/abort
    method: POST
    headers:
      Authorization: "Bearer YOUR_CARVERA_TOKEN"
```

## Troubleshooting

- **Refuses to start without `CARVERA_TOKEN`:** Set a token, or bind `-listen 127.0.0.1:8080` for local-only access.
- **Permission denied on `/dev/ttyACM0`:** Ensure `--device` passes the host device and the host user/container has read/write access (usually group `dialout`).
- **Serial baud upgrade skipped:** Stock firmware and some Z1 builds stay at the initial baud rate (`115200`). Set `CARVERA_SERIAL_TARGET_BAUD=0` to skip probing altogether.
- **`409 Conflict` on REST commands:** Disconnect the desktop controller from TCP `:2222` so ownership returns to `bridge`.
- **Machine not discovered on UDP `:3333`:** Check that `--network host` is enabled and `CARVERA_ADVERTISE_IP` matches your LAN IP.

## Development

```bash
make test     # go vet + go test -race -v ./... (inside golang:1.24-alpine)
make generate # regenerate internal/api/generated/types.gen.go from openapi/openapi.yaml
make build    # build static CGO_ENABLED=0 binary into dist/carvera-bridge
make docker   # build local FROM scratch Docker image
```

See [CONTRIBUTING.md](./CONTRIBUTING.md), [SECURITY.md](./SECURITY.md), and [AGENTS.md](./AGENTS.md).

## License & Credits

Licensed under **GPL-3.0-or-later** — see [LICENSE](./LICENSE) and [NOTICE](./NOTICE).
