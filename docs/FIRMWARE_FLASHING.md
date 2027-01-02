# Building & Flashing Carvera Community Firmware

> **⚠️ Warning: Flashing custom firmware carries a risk of bricking your controller or causing unsafe machine motion.**
>
> - Always verify the MD5 checksum of `/sd/firmware.bin` on the SD card **before** triggering a reboot.
> - Ensure the spindle is off, no job is running, and you have a known-good backup (e.g. via `POST /api/v1/backup`) before flashing.
> - Never disconnect power during the bootloader flash window (~8–15 s after reboot).

## Automated via REST API

`carvera-bridge` provides a dedicated endpoint that runs the full backup → stage (`/sd/firmware.new`) → read-back byte/MD5/SHA-256 verification → atomic swap (`firmware.bin` → `firmware.old`) → `reset` + reconnect flow automatically:

```bash
curl -sS -X POST \
  -H "Authorization: Bearer <CARVERA_TOKEN>" \
  -H "Content-Type: application/octet-stream" \
  --data-binary @FIRMWARE_COMBINED.BIN \
  "http://<bridge-host>:8080/api/v1/firmware/update?confirm=true&expectedMd5=<md5>"
```

When `CARVERA_SAFE_MODE=true`, `?confirm=true` is required for this endpoint (`403` otherwise). The manual steps below remain valid for troubleshooting.

## 1. Build (Docker `ubuntu:24.04`)

Point `/src` at your local checkout of `Carvera_Community_Firmware` (with the ARM GCC toolchain available in `PATH`):

```bash
docker run --rm \
  -v /path/to/Carvera_Community_Firmware:/src \
  -w /src ubuntu:24.04 bash -c '
    set -e
    apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq gcc-arm-none-eabi make python3 git >/dev/null
    ./build/build.sh --output /src/LPC1768/FIRMWARE_COMBINED.BIN VERSION=2.3.1c-custom
    md5sum /src/LPC1768/FIRMWARE_COMBINED.BIN
  '
```

Notes:
- Keep `--output <path>` **before** Make variables (`VERSION=...`, `MACHINE=z1`).
- Keep the `c` suffix in `2.3.1c-...` so controller apps detect Community Firmware correctly.

## 2. Upload to `/sd/firmware.bin`

Use your preferred controller app (connected to the bridge relay or directly via USB) to upload `FIRMWARE_COMBINED.BIN` to `/sd/firmware.bin`. Make sure no other client is connected to the relay during the upload.

## 3. Verify MD5 & reboot to flash

Disconnect the controller app so `carvera-bridge` regains ownership, then verify the remote MD5 matches your local `md5sum` byte-for-byte:

```bash
curl -sS -X POST \
  -H "Authorization: Bearer <CARVERA_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"command":"md5sum /sd/firmware.bin"}' \
  http://<bridge-host>:8080/api/v1/mdi
```

Only after confirming an exact MD5 match, reboot the machine. Note that `reset` is **blocked by Safe Mode** (`CARVERA_SAFE_MODE=true`); either power-cycle the machine physically or temporarily disable safe mode to send `reset`:

```bash
curl -sS -X POST \
  -H "Authorization: Bearer <CARVERA_TOKEN>" \
  -H "Content-Type: application/json" \
  -d '{"command":"reset"}' \
  http://<bridge-host>:8080/api/v1/mdi
```

The LPC1768 bootloader automatically flashes `/sd/firmware.bin` on boot (~8–10 s).

## 4. Reconnect & verify

Restart `carvera-bridge` (or let it reconnect) after the bootloader finishes so it runs `version`, `diagnose`, and baud negotiation again, then verify:

```bash
curl -sS http://<bridge-host>:8080/api/v1/info
```

Expected: `"connected": true` and the new `"firmwareVersion"`.
