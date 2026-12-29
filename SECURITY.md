# Security Policy

## Scope & Threat Model

`carvera-bridge` is designed to run on a **trusted, isolated local network (LAN)** — **never expose it directly to the public internet**.

- **HTTP API (`:8080`):** Uses plain HTTP (no TLS). Put it behind a TLS-terminating reverse proxy if accessed across untrusted networks.
  - Non-loopback listeners refuse to start without `CARVERA_TOKEN` unless `--allow-insecure` is explicitly passed.
  - CORS headers are disabled by default; set `CARVERA_ALLOW_ORIGIN` only to explicit trusted origins.
  - JSON endpoints require `Content-Type: application/json` to prevent browser CSRF via simple form/text requests.
- **Controller Relay (`TCP :2222`):** The upstream Makera binary protocol has **no authentication or encryption**. The relay is **disabled by default**. Only enable it on a trusted LAN.
- **Safety vs. Security:** Software E-Stop (`POST /api/v1/job/abort`) and Safe-Mode MDI checks are convenience safeguards, not safety-rated controls.

## Reporting a Vulnerability

Please report security issues privately via GitHub Security Advisories on the repository rather than opening a public issue. Include steps to reproduce and the affected version.
