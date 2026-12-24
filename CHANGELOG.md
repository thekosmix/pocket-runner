# Changelog

## v1.3.1 (2026-12-24)
- Hardened Android `release` builds so local `.env` search API keys are strictly excluded from CI and release `BuildConfig`.
- Added Gradle wrapper (`gradlew`) and environment-driven `signingConfigs.release` for reproducible CI and signed GitHub Release APKs.
- Added GitHub Actions CI (`go vet`, `go test -short`, Android debug APK check) and tagged Release workflow (signed ARM64 APK + desktop `mcpd` binaries + SHA-256 checksums).
- Synced `README.md` with all supported runtimes (`js`, `go`, `c`, `sql`, `jq`, `wasm`, plus on-demand `py`, `php`, `ruby` WASI packs).

## v1.3.0
- Initial public commit: on-device sandboxed multi-language compiler & Streamable-HTTP MCP server Android app + Go daemon (`libmcpd.so`).
