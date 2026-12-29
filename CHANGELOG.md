# Changelog

## [0.2.0](https://github.com/slaesh/carvera-bridge/compare/carvera-bridge-v0.1.0...carvera-bridge-v0.2.0) (2026-12-29)


### Features

* **api,machine,openapi:** add POST /api/v1/files/mkdir for SD subdirectories under /sd/gcodes ([f189889](https://github.com/slaesh/carvera-bridge/commit/f1898895bca990251fab1a0d8059936f00a84dd4))
* **api:** add async upload jobs (?async=true) and GET /api/v1/files/uploads/{id} for live XMODEM progress ([c9e0cb3](https://github.com/slaesh/carvera-bridge/commit/c9e0cb3c746eec8860dc1abfe8bac9372028c8b1))
* **api:** add HTTP request logging and propagate firmware errors on play/delete ([22044f1](https://github.com/slaesh/carvera-bridge/commit/22044f1b36164d5490e7b2fde6d1d84465999fd6))
* **api:** add read-only GET /api/v1/anchors reading calibrated anchor coordinates from firmware config cache ([d069140](https://github.com/slaesh/carvera-bridge/commit/d069140e0656989be978f4cc99ce953b2cdce8a5))
* **api:** cache anchors and include laser_module_offset in GET /api/v1/anchors ([c073c47](https://github.com/slaesh/carvera-bridge/commit/c073c47ee9dd3770e4296ac0d612183a5536d2a0))
* **api:** wire oapi-codegen generated DTOs into HTTP server ([e985c00](https://github.com/slaesh/carvera-bridge/commit/e985c009a297fbc59b87a4d3fb6fce65e7a3e6ec))
* **backup:** add async backup jobs (default) with ?async=false sync mode ([46049f7](https://github.com/slaesh/carvera-bridge/commit/46049f70f11f5b8b29a9068903c3d6ecf72e2764))
* **core:** add adaptive polling, runtime settings API, connect flush, $G parser state, and MD5 download abort ([6274a86](https://github.com/slaesh/carvera-bridge/commit/6274a86a6a6fb78a256f0cd48f1def83d18fb5d6))
* initial carvera-bridge Go/Docker implementation with OpenAPI spec and mock tests ([787673a](https://github.com/slaesh/carvera-bridge/commit/787673afca1f888a62cf7a2a649a358df91e43d5))
* **machine:** use ls -e -a -s in deleteDirRecursive so hidden dotfiles are deleted too ([f11326a](https://github.com/slaesh/carvera-bridge/commit/f11326ad5f40ef7a996c6a369e786271c3afe08c))
* **protocol,machine,openapi:** parse and poll Carvera diagnose report (light, air, fan, vacuum, cover, endstops, RSSI) ([7bf4212](https://github.com/slaesh/carvera-bridge/commit/7bf4212c33804dafcccd2df7da638c555b81e91a))
* **relay:** add live tx/rx byte stats logging every 5s ([6f35007](https://github.com/slaesh/carvera-bridge/commit/6f35007a6bfc56681fca034e4bff9d104c6167d4))
* **relay:** passively decode status frames for live SSE during controller sessions ([cd995b0](https://github.com/slaesh/carvera-bridge/commit/cd995b007dda15de1557d8e844db98fd82ebee19))
* **serial:** auto-negotiate high-speed USB baud rate (1500000 default) ([60c4edf](https://github.com/slaesh/carvera-bridge/commit/60c4edf9b3b320a2dd384619759d445d9305699a))
* **transport:** add pure-Go Linux serial transport (zero CGO) ([30ebab8](https://github.com/slaesh/carvera-bridge/commit/30ebab8fffc218f179039c1b63981d3c55a44906))
* **xmodem:** transparently decompress Carvera QuickLZ 1.5.0 (.lz) downloads and verify uncompressed MD5 ([51f95ff](https://github.com/slaesh/carvera-bridge/commit/51f95ff2d0542f63aa61dbe04a5656da4d619081))


### Bug Fixes

* **api,machine:** catch 'could not' firmware errors and support recursive directory delete ([03a0b5b](https://github.com/slaesh/carvera-bridge/commit/03a0b5bb68fbe3419ec9aaadc2b416ff29046c11))
* **api,safety,relay:** allow CORS PATCH, SSE token auth, strict MDI filter, discovery retry, dynamic relay beacon port ([5659133](https://github.com/slaesh/carvera-bridge/commit/56591331d81ea134545f546f3431686b95ebfd37))
* **machine:** close transport and trigger auto-reconnect on stale status polls ([0e13dcd](https://github.com/slaesh/carvera-bridge/commit/0e13dcd678d56d002aa8dd84d05429772a6691a4))
* **machine:** drain+reset parser after XMODEM transfers and add echo-flush auto-recovery for 0-byte load timeouts ([dc50f13](https://github.com/slaesh/carvera-bridge/commit/dc50f13b2aa018318aacfb1de2376ecf8bed6d3f))
* **machine:** log ls load responses and return error on timeout ([e347867](https://github.com/slaesh/carvera-bridge/commit/e34786759f9dd170a57f20676c822c76f53673ec))
* **machine:** try removing .DS_Store when recursive directory delete fails and clarify hidden-dotfile error ([d7b7406](https://github.com/slaesh/carvera-bridge/commit/d7b74067af5c2d3b238b8dc77f183c9a356840ff))
* **serial:** default high-speed baud to 921600, lower ls timeout, log relay lifecycle ([d5cc6b1](https://github.com/slaesh/carvera-bridge/commit/d5cc6b101c00edd7cd8d17805a43772d793d1489))
* **serial:** do not require valid ok frame before baud switch ([17074ef](https://github.com/slaesh/carvera-bridge/commit/17074efb48a71b685079be0bf559f47547b2de80))
* **xmodem:** include expected, actual MD5 and byte count in mismatch error ([3ff90c4](https://github.com/slaesh/carvera-bridge/commit/3ff90c488c9e4bf9c90557090252cee106b79454))
* **xmodem:** match Player.cpp framed upload/download handshake and include firmware.bin in backup ([c6322eb](https://github.com/slaesh/carvera-bridge/commit/c6322ebf00d4ddc9809cca1d47e1d0ac92aa78fd))
* **xmodem:** retry on 0xB6, cancel on fatal upload errors, use 512B chunks ([d6dad43](https://github.com/slaesh/carvera-bridge/commit/d6dad4333467fd14ce00d18649d0acafe3fccd02))
* **xmodem:** skip duplicate MD5 frames and cancel cleanly on error ([b23ae38](https://github.com/slaesh/carvera-bridge/commit/b23ae38c2842c7d38e488adc70311496c07246e1))


### Documentation

* add firmware build and flashing runbook ([428475e](https://github.com/slaesh/carvera-bridge/commit/428475e7b9dc083348119365efa270a047770447))
* add OpenCAM integration, generated DTO paths and CI release overview ([55eae57](https://github.com/slaesh/carvera-bridge/commit/55eae57e2492e7b546f66ef71cfcd0da9cde3a9f))
