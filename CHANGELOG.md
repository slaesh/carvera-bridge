# Changelog

## [0.3.0](https://github.com/slaesh/carvera-bridge/compare/carvera-bridge-v0.2.0...carvera-bridge-v0.3.0) (2027-01-02)


### Features

* add firmware feature-flag matrix and opt-in multiplex relay ([#4](https://github.com/slaesh/carvera-bridge/issues/4)) ([ac85e76](https://github.com/slaesh/carvera-bridge/commit/ac85e76b0bb06498d9fd54b7585b534acf0a4515))
* **api:** add firmware update endpoint with backup, read-back verification, and reset ([#5](https://github.com/slaesh/carvera-bridge/issues/5)) ([8c0fd5b](https://github.com/slaesh/carvera-bridge/commit/8c0fd5bed539f4df77a63b7edaf614da99e4b79b))


### Bug Fixes

* **mdi:** use 250ms fast-return wait for motion commands so PollStatus stays responsive ([39b44f1](https://github.com/slaesh/carvera-bridge/commit/39b44f1ea3ef1ccfd927f562c0047732afa12e07))
* prioritize pause/resume and return 409 machine_in_hold during Hold ([705cc8d](https://github.com/slaesh/carvera-bridge/commit/705cc8d65cd2de5365e6fcf5f119a3b43dcb1670))

## [0.2.0](https://github.com/slaesh/carvera-bridge/compare/carvera-bridge-v0.1.0...carvera-bridge-v0.2.0) (2026-12-29)


### Features

* **api,machine:** add GET/PATCH /api/v1/config for reading and updating /sd/config.txt ([787d09e](https://github.com/slaesh/carvera-bridge/commit/787d09e9c9ea38562c2cd636641c9829b4dc1bd6))
* **api:** support comma-separated CARVERA_ALLOW_ORIGIN allowlist ([ea6e3f7](https://github.com/slaesh/carvera-bridge/commit/ea6e3f7d5dce1d07a150734b53dfc5dd0e43a0dd))
* initial public release of carvera-bridge ([6b7b4f2](https://github.com/slaesh/carvera-bridge/commit/6b7b4f2723784c3869c90802f451b7aea795a538))


### Bug Fixes

* **machine:** read config-get-all -e as normal text lines instead of load frames ([cef0ab5](https://github.com/slaesh/carvera-bridge/commit/cef0ab5c8319e0defb6407fc7b9f3638874129df))


### Documentation

* move firmware flashing runbook to private infra repo ([73e4ff3](https://github.com/slaesh/carvera-bridge/commit/73e4ff3d4660197e67c5ee5743bb17627c160cb3))
