# Building & Flashing Carvera Community Firmware

Short runbook for building a custom firmware image from `../Carvera_Community_Firmware`, uploading it over `carvera-bridge`, verifying the MD5 on the SD card, and rebooting into the new image.

## 1. Build (Docker `ubuntu:24.04` + cached GCC 14.2)

The ARM toolchain is cached locally in `Carvera_Community_Firmware/gcc-arm-none-eabi-14.2`:

```bash
docker run --rm \
  -v /home/slaesh/work/repos/Carvera_Community_Firmware:/src \
  -w /src ubuntu:24.04 bash -c '
    set -e
    export PATH="/src/gcc-arm-none-eabi-14.2/bin:$PATH"
    apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq make python3 git >/dev/null
    ./build/build.sh --output /src/LPC1768/FIRMWARE_COMBINED.BIN VERSION=2.3.1c-Dev-custom
    md5sum /src/LPC1768/FIRMWARE_COMBINED.BIN
  '
```

Notes:
- Keep `--output <path>` **before** Make variables (`VERSION=...`, `SERIAL_RX_DMA=1`, `MACHINE=z1`).
- Use the `c` suffix in `2.3.1c-...` so controller apps detect `is_community_firmware = true`.

## 2. Upload to `/sd/firmware.bin`

Make sure the desktop controller app is disconnected so `carvera-bridge:2222` is free.

Using the framed Makera upload script (512 B chunks, ~30 KB/s at 1.5 Mbaud → ~14 s for ~436 KB):

```bash
docker run --rm --network host \
  -v /home/slaesh/work/carvera-bridge:/src \
  -v /path/to/flash_dma.go:/src/cmd_flash_tmp.go:ro \
  -v /home/slaesh/work/repos/Carvera_Community_Firmware/LPC1768/FIRMWARE_COMBINED.BIN:/fw.bin:ro \
  -w /src golang:1.24-alpine \
  go run /src/cmd_flash_tmp.go tcp://carvera-bridge:2222 /fw.bin
```

## 3. Verify MD5 on SD card & reboot to flash

Restart the bridge so it drops the relay session and reconnects cleanly, then verify `md5sum /sd/firmware.bin` (without `-e`):

```bash
ssh carvera-bridge 'cd ~/infra/stacks/carvera-bridge && docker compose restart carvera-bridge'
```

Only after confirming the remote MD5 matches the local `md5sum` byte-for-byte, trigger the reboot:

```bash
curl -sS -X POST \
  -H "Authorization: Bearer <token>" \
  -H "Content-Type: application/json" \
  -d '{"command":"reset"}' \
  http://carvera-bridge:8080/api/v1/mdi
```

The LPC1768 bootloader automatically flashes `/sd/firmware.bin` on boot (~8–10 s).

## 4. Restart bridge & verify

`carvera-bridge` runs `version`, `diagnose`, and the `115200 → 1500000` baud negotiation once inside `Connect()`. After the bootloader finishes (~15 s), restart the bridge once so it picks up the new `firmwareVersion` and high baud rate:

```bash
sleep 15
ssh carvera-bridge 'cd ~/infra/stacks/carvera-bridge && docker compose restart carvera-bridge'
sleep 4
curl -sS http://carvera-bridge:8080/api/v1/info
```

Expected: `"connected": true`, the new `"firmwareVersion"`, and `"transport": "serial:///dev/ttyCarvera?baud=1500000"`.
