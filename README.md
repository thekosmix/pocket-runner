# Pocket Runner

[![CI](https://github.com/thekosmix/pocket-runner/actions/workflows/ci.yml/badge.svg)](https://github.com/thekosmix/pocket-runner/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/thekosmix/pocket-runner)](https://github.com/thekosmix/pocket-runner/releases)
[![Android ARM64](https://img.shields.io/badge/Android-ARM64%20APK-3DDC84?logo=android&logoColor=white)](https://github.com/thekosmix/pocket-runner/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A lightweight, self-contained **sideloaded Android app** (zero Termux, zero file uploader, zero storage permissions) that turns an Android phone into a **strictly sandboxed Multi-Language Code Runner & Streamable-HTTP MCP server** on your local Wi-Fi (`http://192.168.x.x:8090`).

Designed as the flagship companion to **[OlliteRT-WebUI](https://github.com/thekosmix/OlliteRT-WebUI)** (and compatible with **[OlliteRT](https://github.com/NightMean/OlliteRT)**, Ollama, `llama.cpp`, or any MCP client). Need desktop local-document reading alongside Pocket Runner? Pair it optionally with **[go-local-mcp](https://github.com/thekosmix/go-local-mcp)**.

---

## Screenshots

| Server & MCP Pairing | In-App Playground | On-Demand WASI Packs | Live Execution & MCP Logs |
| :---: | :---: | :---: | :---: |
| <img src="docs/screenshots/01-server.png" alt="Pocket Runner Server tab" width="210" /> | <img src="docs/screenshots/02-playground.png" alt="Pocket Runner Playground tab" width="210" /> | <img src="docs/screenshots/03-packs.png" alt="Pocket Runner Runtime Packs tab" width="210" /> | <img src="docs/screenshots/04-logs.png" alt="Pocket Runner Live Logs tab" width="210" /> |

---

## Supported Runtimes & Tools

### Built-In Languages (Instant, Zero Extra Downloads)
| Language | Aliases | Engine | Sandbox Guarantees |
| :--- | :--- | :--- | :--- |
| **JavaScript** | `js`, `javascript`, `node` | **Sobek** (ES6+ Go VM) | Pure compute, zero host FS/network, strict timeout |
| **Go** | `go`, `golang` | **Yaegi** | Pure-compute stdlib allowlist (`os`, `net`, `syscall`, `unsafe` excluded) |
| **C** | `c`, `c99`, `ansi-c` | **PicoC** (C89) | In-process sandboxed C89 interpreter, zero host FS/network |
| **SQL** | `sql`, `sqlite`, `sqlite3` | **SQLite** (in-memory) | Pure in-memory DB (`:memory:`), zero disk access |
| **jq** | `jq` | **gojq** | Pure JSON query/transform over `stdin` |
| **WASM** | `wasm`, `wasi` | **Wazero** (ARM64 JIT) | WASI Preview 1, zero host FS mounts, zero sockets, 128 MB cap |

### On-Demand Runtime Packs (SHA-256 Verified in the **Packs** Tab)
| Language | Aliases | Runtime Pack | Download Size |
| :--- | :--- | :--- | :--- |
| **Python 3.12** | `py`, `python`, `python3` | `python-wasi` (Wazero ARM64 JIT + compilation cache) | ~25 MB |
| **PHP 8.2** | `php`, `php8` | `php-wasi` (Slim WASI) | ~6 MB |
| **Ruby 3.2** | `ruby`, `rb` | `ruby-wasi` (Slim WASI) | ~8 MB |

### Built-In MCP Web Tools (`POST /mcp`)
- **`search`** — Configurable provider (`tavily`, `serper`, `brave`, `searxng`, or zero-key `auto` DuckDuckGo + Wikipedia fallback).
- **`fetch_url_content`** — SSRF-guarded public `http`/`https` webpage text extractor (optional Tavily `/extract` fallback on HTTP 403).

---

## Architecture

```mermaid
flowchart TB
    subgraph Clients["Clients on Wi-Fi LAN (192.168.x.x) or Localhost"]
        WebUI["OlliteRT-WebUI / Any MCP Client"]
        GoMCP["go-local-mcp (optional desktop companion)"]
        Curl["curl / scripts / In-App Playground"]
    end

    subgraph AndroidApp["Pocket Runner APK (Kotlin + Jetpack Compose, targetSdk 36)"]
        UI["Compose UI (Server / Playground / Packs / Logs)"]
        FGS["RunnerForegroundService (Auto-starts & supervises libmcpd.so)"]

        subgraph Daemon["libmcpd.so (Go ARM64 Binary, 0.0.0.0:8090)"]
            Auth["CORS + Bearer Auth (Toggleable on LAN)"]
            RunAPI["REST: POST /v1/run, GET /health, /v1/tools, /v1/packs, /v1/logs"]
            MCP["Streamable-HTTP MCP: POST /mcp"]
            WebTools["Web Tools: search, fetch_url_content (SSRF Guarded)"]
            PackMgr["Runtime Pack Manager (SHA-256 Verified)"]
        end

        subgraph Worker["libmcpd.so --exec (Isolated Worker PGID, Empty Env, SIGKILL)"]
            Native["Built-in VMs: JS (Sobek), Go (Yaegi), C (PicoC), SQL (SQLite), jq"]
            Wazero["WASM & WASI Packs: Python 3.12, PHP 8.2, Ruby 3.2 (Wazero ARM64 JIT)"]
        end
    end

    WebUI -->|"POST /mcp + Bearer"| Auth
    GoMCP -->|"POST /v1/run + Bearer"| Auth
    Curl -->|"HTTP + Bearer"| Auth
    UI <-->|"Loopback"| Auth
    UI <--> FGS
    FGS -->|"Supervises"| Daemon
    Auth --> RunAPI
    Auth --> MCP
    MCP --> WebTools
    MCP -->|"Spawn + Hard SIGKILL"| Worker
    RunAPI -->|"Spawn + Hard SIGKILL"| Worker
    PackMgr -.->|"*.wasm packs"| Worker
```

### Why This Design Works Without Termux
- The Go execution + MCP daemon compiles as a static ARM64 binary (`CGO_ENABLED=0 GOOS=linux GOARCH=arm64`) packaged at `android/app/src/main/jniLibs/arm64-v8a/libmcpd.so` with `useLegacyPackaging = true`.
- Android extracts `libmcpd.so` into the app's read-only executable `nativeLibraryDir`, permitted on modern Android (verified on Android 17 / Pixel 7 Pro).
- Compiling with `GOOS=linux GOARCH=arm64` enables **`wazero`'s native ARM64 JIT compiler + persistent compilation cache**, making Python 3.12 WASI run in ~1.2s on-device, while `RunnerForegroundService` injects the phone's active DNS server (`-dns`) for pack downloads and web tools.

---

## Security & Process Containment Model

| Control | Guarantee |
| :--- | :--- |
| **No File Uploader / No Local File Reading** | No upload endpoints exist anywhere; `read_local_document` is intentionally omitted; zero Android storage permissions requested. |
| **Isolated Worker Process** | Every code run executes inside a short-lived `libmcpd.so --exec` child process in its own process group (`Setpgid: true`), empty `Env`, read-only (`0500`) ephemeral scratch dir, and `RLIMIT_FSIZE = 0` (cannot write a single byte to disk). |
| **Infinite Loop & Output Flood Defense** | Hard wall-clock timeout (default `5s`, max `15s`) sends `SIGKILL` to the entire worker process group (`-pid`). Output is capped at `32KB` and flooders are terminated immediately. |
| **Language Sandboxes** | Pure-compute VMs (`sobek`, `yaegi` allowlist, `picoc`, in-memory `sqlite`, `gojq`) and WASI Preview 1 (`wazero`) with **zero host filesystem mounts**, **zero network sockets**, and `128MB` linear memory cap. |
| **SSRF Guard on `fetch_url_content`** | Blocks non-`http`/`https` schemes and rejects loopback (`127.0.0.0/8`, `::1`, `localhost`), RFC1918 LAN (`192.168.0.0/16`, `10.0.0.0/8`, `172.16.0.0/12`), link-local (`169.254.0.0/16`), and CGNAT (`100.64.0.0/10`) both before dialing and after DNS resolution/redirects. |
| **LAN Authentication** | Binds `0.0.0.0:8090` (`http://192.168.x.x:8090`) by default with an auto-generated 192-bit **Bearer Token** required on LAN (toggleable in the UI for trusted home Wi-Fi). |
| **Clean Public Releases** | Local `.env` search keys are **only** seeded in local `debug` builds and are strictly excluded from CI and `release` APKs. |

---

## Quick Start (Install Prebuilt APK)

1. Download the latest ARM64 APK from **[GitHub Releases](https://github.com/thekosmix/pocket-runner/releases)** and sideload it onto your Android phone (or install via `adb install pocket-runner-v*.apk`).
2. Open **Pocket Runner**. It binds to your Wi-Fi IP (e.g. `http://192.168.1.42:8090`) and generates a Bearer token automatically.
3. *(Optional)* Open the **Packs** tab to install **Python 3.12**, **PHP 8.2**, or **Ruby 3.2** (SHA-256 verified).
4. Tap **Copy OlliteRT-WebUI MCP JSON** in the **Server** tab and paste it straight into **[OlliteRT-WebUI](https://github.com/thekosmix/OlliteRT-WebUI)**'s **Connect Pocket Runner** onboarding card (or **MCP → Import JSON**).

> Want to run `mcpd` on Linux or macOS without an Android phone? Grab a prebuilt `pocket-runner-mcpd-*` binary from **[GitHub Releases](https://github.com/thekosmix/pocket-runner/releases)**!

---

## Endpoints & MCP Tools

### REST API
| Method & Path | Purpose |
| :--- | :--- |
| `GET /health` | Server status, uptime, bind address, `auth_enabled`, installed languages, active runs, tools, packs |
| `POST /v1/run` | Execute sandboxed code (`py`, `js`, `go`, `c`, `sql`, `jq`, `php`, `ruby`, `wasm`) with optional `stdin` and `timeout_ms` |
| `GET` / `PATCH /v1/tools` | Inspect or toggle MCP tools dynamically |
| `GET` / `PATCH /v1/search-config` | Configure MCP `search` provider (`auto`, `tavily`, `serper`, `brave`, `searxng`) |
| `GET /v1/packs` | List available/installed runtime packs |
| `POST /v1/packs/{id}/install` | Download & SHA-256 verify a runtime pack (`?sync=true` to wait until finished) |
| `DELETE /v1/packs/{id}` | Remove an installed runtime pack |
| `GET /v1/logs` / `GET /v1/logs/stream` | Recent events JSON / live SSE stream |

### Built-in Streamable-HTTP MCP (`POST /mcp`)
1. **`code_compiler`** — Runs `py`, `js`, `go`, `c`, `sql`, `jq`, `php`, or `ruby` inside the strict sandbox (`language`, `code`, `input?`/`stdin?`, `timeout_ms?`).
2. **`run_wasm`** — Runs a base64-encoded WASI Preview 1 `.wasm` binary (`wasm_base64`, `input?`, `args?`, `timeout_ms?`).
3. **`search`** — Configurable web search (`query`, `max_results?`).
4. **`fetch_url_content`** — SSRF-guarded public webpage text extractor (`url`, `max_chars?`).

---

## Build from Source & Testing

Every `Makefile` build target runs `make check` (`go vet ./...` + Go test suite) before compiling binaries or packaging the APK.

```bash
# 1. Run vet + full containment, SSRF, MCP, WASM, Python, and LAN auth tests
make check

# Fast offline test pass (skips downloading 25MB python-wasi pack)
make test-short

# 2. Build desktop mcpd locally
make build-desktop
./build/mcpd -host 127.0.0.1 -port 8090 -data-dir /tmp/pr-local

# 3. Cross-compile libmcpd.so (arm64) + assemble debug APK (uses bundled ./gradlew)
make apk

# 4. Install debug APK onto a connected Android device via ADB
make install
```

### Optional Local `.env` for Developer Debug Builds
Copy `.env.example` to `.env` (gitignored) to pre-seed a search provider in desktop `mcpd` or local `debug` builds. Release builds and CI ignore `.env` automatically:
```bash
cp .env.example .env
```

### Setting Up Signed Release APKs in GitHub Actions
To publish signed release APKs automatically on `git tag v1.4.0 && git push --tags`:
1. Generate a keystore locally (keep the `.jks` file private and backed up — never commit it):
   ```bash
   keytool -genkey -v -keystore pocket-runner-release.jks \
     -keyalg RSA -keysize 2048 -validity 10000 -alias pocketrunner
   base64 -w 0 pocket-runner-release.jks > keystore.b64
   ```
2. Add four **GitHub Actions Secrets** in your repository settings:
   - `ANDROID_KEYSTORE_BASE64` (contents of `keystore.b64`)
   - `ANDROID_KEYSTORE_PASSWORD`
   - `ANDROID_KEY_ALIAS` (`pocketrunner`)
   - `ANDROID_KEY_PASSWORD`

---

## Quick `curl` Smoke Tests

```bash
export PHONE_URL="http://192.168.1.42:8090"
export TOKEN="<paste-bearer-token-from-app>"

# Health check (no auth required)
curl -sS "$PHONE_URL/health"

# Run JavaScript on the phone over LAN
curl -sS -X POST "$PHONE_URL/v1/run" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"language":"js","code":"console.log([1,2,3,4].reduce((a,b)=>a+b, 0))"}'

# Run Python 3.12 WASI on the phone (after installing python-wasi pack)
curl -sS -X POST "$PHONE_URL/v1/run" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"language":"py","code":"import math; print(math.factorial(10))"}'

# List MCP tools directly
curl -sS -X POST "$PHONE_URL/mcp" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'
```

---

## License

[MIT](LICENSE)
