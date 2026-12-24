# Pocket Runner

A lightweight, self-contained **sideloaded Android app** (zero Termux, zero file uploader, zero storage permissions) that turns an Android phone into a **strictly contained Online Compiler & Streamable-HTTP MCP server** on your local Wi-Fi (`http://192.168.x.x:8090`).

Designed to pair directly with **OlliteRT** / **OlliteRT-WebUI**, **`../go-local-mcp`**, or any local LLM client that needs safe code execution and web lookup tools on a small mobile footprint.

---

## Architecture

```mermaid
flowchart TB
    subgraph Clients["Clients on Wi-Fi LAN (192.168.x.x) or Localhost"]
        WebUI["OlliteRT-WebUI / Local LLM Client"]
        GoMCP["../go-local-mcp (optional bridge)"]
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
            Yaegi["Go Runner (Yaegi: Pure-Compute Stdlib Only)"]
            Wazero["WASM & Python 3.12 WASI (Wazero ARM64 JIT + Disk Cache)"]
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
    PackMgr -.->|"python-3.12.0.wasm"| Worker
```

### Why This Design Works Without Termux
- The Go execution + MCP engine compiles as a static ARM64 binary (`CGO_ENABLED=0 GOOS=linux GOARCH=arm64`) packaged at `android/app/src/main/jniLibs/arm64-v8a/libmcpd.so` with `useLegacyPackaging = true`.
- Android extracts `libmcpd.so` into the app's read-only executable `nativeLibraryDir`, which is permitted on modern Android (verified on Android 17 / Pixel 7 Pro).
- Compiling with `GOOS=linux GOARCH=arm64` enables **`wazero`'s native ARM64 JIT compiler + persistent compilation cache**, making Python 3.12 WASI execute in ~1.2s on-device instead of slow interpreter fallback, while `RunnerForegroundService` injects the phone's active DNS server (`-dns`) for pack downloads and web tools.

---

## Security & Process Containment Model

| Control | Guarantee |
| :--- | :--- |
| **No File Uploader / No Local File Reading** | No upload endpoints exist anywhere; `read_local_document` is intentionally omitted; zero Android storage permissions requested. |
| **Isolated Worker Process** | Every code run executes inside a short-lived `libmcpd.so --exec` child process in its own process group (`Setpgid: true`), empty `Env`, read-only (`0500`) ephemeral scratch dir, and `RLIMIT_FSIZE = 0` (cannot write a single byte to disk). |
| **Infinite Loop & Output Flood Defense** | Hard wall-clock timeout (default `5s`, max `15s`) sends `SIGKILL` to the entire worker process group (`-pid`). Output is capped at `32KB` and flooders are terminated immediately. |
| **Go (`yaegi`) Sandbox** | Strict pure-compute stdlib allowlist (`fmt`, `math`, `strings`, `encoding/json`, `regexp`, `sort`, etc.). `os`, `os/exec`, `io/fs`, `path/filepath`, `net/*`, `syscall`, and `unsafe` are completely excluded. |
| **Python & WASM (`wazero`) Sandbox** | WASI Preview 1 with **zero host filesystem mounts**, **zero network sockets**, `128MB` linear memory page limit, and `WithCloseOnContextDone(true)`. |
| **SSRF Guard on `fetch_url_content`** | Blocks non-`http`/`https` schemes and rejects loopback (`127.0.0.0/8`, `::1`, `localhost`), RFC1918 LAN (`192.168.0.0/16`, `10.0.0.0/8`, `172.16.0.0/12`), link-local (`169.254.0.0/16`), and CGNAT (`100.64.0.0/10`) both before dialing and after DNS resolution/redirects. |
| **LAN Authentication** | Binds `0.0.0.0:8090` (`http://192.168.x.x:8090`) by default with an auto-generated 192-bit **Bearer Token** required on LAN (toggleable in the UI for trusted home Wi-Fi). |

---

## Folder Structure

```text
pocket-runner/
├── Makefile                                  # Pre-build test gate (check), desktop/android builds, apk, install
├── README.md                                 # Architecture, folder overview, and test/run examples
├── mcpd/                                     # Standalone Go HTTP/MCP daemon & sandbox worker
│   ├── go.mod / go.sum
│   ├── cmd/mcpd/main.go                      # Entrypoint: daemon mode + --exec worker mode
│   └── internal/
│       ├── api/
│       │   ├── api.go                        # HTTP router, CORS, LAN Bearer auth, REST & SSE log endpoints
│       │   └── api_test.go                   # Containment, WASM, Python WASI, MCP, and LAN auth integration tests
│       ├── config/config.go                  # Runtime flags, persisted Bearer token, tool toggles, Android DNS helper
│       ├── logbus/logbus.go                  # Thread-safe ring buffer & SSE broadcaster
│       ├── mcpserver/mcpserver.go            # Streamable-HTTP MCP (/mcp: code_compiler, run_wasm, search, fetch_url_content)
│       ├── packs/packs.go                    # SHA-256 verified on-demand Runtime Pack manager (python-wasi)
│       ├── runner/
│       │   ├── types.go                      # ExecRequest/ExecResult + language normalization
│       │   ├── supervisor.go                 # Concurrency limit, PGID SIGKILL supervisor, worker RLIMITs
│       │   ├── go_yaegi.go                   # Curated pure-compute Yaegi Go interpreter
│       │   └── wasm_wazero.go                # Wazero WASI runner + persistent compilation cache warmup
│       └── tools/
│           ├── web.go                        # DuckDuckGo HTML search + SSRF-guarded fetch_url_content
│           └── web_test.go                   # SSRF block, HTML stripping, truncation, and search parsing tests
└── android/                                  # Thin Kotlin + Jetpack Compose Android app
    ├── build.gradle.kts / settings.gradle.kts
    └── app/
        ├── build.gradle.kts                  # compileSdk/targetSdk 36, arm64-v8a, Compose BOM, legacy jniLibs packaging
        └── src/main/
            ├── AndroidManifest.xml           # Internet + ForegroundService(dataSync) only (zero storage perms)
            ├── jniLibs/arm64-v8a/libmcpd.so  # Cross-compiled Go binary (built via `make apk`)
            └── java/dev/pocketrunner/
                ├── service/RunnerForegroundService.kt  # Supervises libmcpd.so, LAN IP & DNS detection, prefs/token
                ├── data/McpdClient.kt                  # Loopback HTTP client for Compose UI
                └── ui/MainActivity.kt                  # 4 tabs: Server, Playground, Packs, Logs
```

---

## Endpoints & MCP Tools

### REST API (Minimal: Code Run + Health/Control Only)
| Method & Path | Purpose |
| :--- | :--- |
| `GET /health` | Server status, uptime, bind address, `auth_enabled`, installed languages, active runs, tools, packs |
| `POST /v1/run` | Execute sandboxed code (`go`, `py`, `wasm`) with optional `stdin` and `timeout_ms` |
| `GET` / `PATCH /v1/tools` | Inspect or toggle MCP tools dynamically |
| `GET` / `PATCH /v1/search-config` | Configure MCP `search` provider (`auto`, `tavily`, `serper`, `brave`, `searxng`) |
| `GET /v1/packs` | List available/installed runtime packs |
| `POST /v1/packs/{id}/install` | Download & SHA-256 verify a runtime pack (`?sync=true` to wait until finished) |
| `DELETE /v1/packs/{id}` | Remove an installed runtime pack |
| `GET /v1/logs` / `GET /v1/logs/stream` | Recent events JSON / live SSE stream |

### Built-in Streamable-HTTP MCP (`POST /mcp`)
1. **`code_compiler`** — Runs Go (`go`) or Python (`py`/`python`) inside the strict sandbox (`language`, `code`, `input?`, `timeout_ms?`).
2. **`run_wasm`** — Runs a base64-encoded WASI Preview 1 `.wasm` binary (`wasm_base64`, `input?`, `args?`, `timeout_ms?`).
3. **`search`** — Configurable web search (`query`, `max_results?`): supports **Tavily** (`include_answer: true` + `/extract` fallback on `403`), **Serper.dev** (Google Search JSON API), **Brave Search**, **SearXNG**, or zero-key `auto` fallback (DuckDuckGo Instant Answer + Wikipedia). Configure in the **Server** tab or via `PATCH /v1/search-config`.
4. **`fetch_url_content`** — Fetches a public `http`/`https` webpage (SSRF-guarded, compliant User-Agent, optional Tavily `/extract` fallback on `HTTP 403`) and extracts clean text (`url`, `max_chars?`).

---

### Configure Search Provider via `.env` (Gitignored)

Copy `.env.example` to `.env` (listed in `.gitignore` so keys are never committed). Both desktop `mcpd` and Android APK builds read `.env` automatically (while `mcpd --exec` workers always run with an empty environment so user code can never read API keys):

```bash
cp .env.example .env
# Edit .env and set SEARCH_PROVIDER=tavily and TAVILY_API_KEY=...
```

---

## Build, Pre-Build Checks & Install

Every build target runs `make check` (`go vet ./...` + full Go test suite) first before compiling binaries or packaging the APK.

```bash
# 1. Run vet + all containment, SSRF, MCP, WASM, Python, and LAN auth tests
make check

# Fast offline test pass (skips downloading 25MB python-wasi pack)
make test-short

# 2. Cross-compile libmcpd.so (arm64) + assemble debug APK (runs `make check` first)
make apk

# 3. Install APK onto a connected Android device via ADB
make install
```

---

## Example Runs & Testing

### Option A: Test Locally on Your Laptop (Desktop Linux/macOS)

```bash
# Build and start mcpd locally on 127.0.0.1:8090
make build-desktop
./build/mcpd -host 127.0.0.1 -port 8090 -data-dir /tmp/pr-local
```

Run Go code with stdin:
```bash
curl -sS -X POST http://127.0.0.1:8090/v1/run \
  -H "Content-Type: application/json" \
  -d '{"language":"go","code":"package main\nimport \"fmt\"\nfunc main(){ var n int; fmt.Scan(&n); fmt.Println(n*n) }","stdin":"12"}'
```

Verify containment (local file read blocked + infinite loop killed):
```bash
# Local file read -> blocked (exit_code: 1)
curl -sS -X POST http://127.0.0.1:8090/v1/run \
  -H "Content-Type: application/json" \
  -d '{"language":"go","code":"package main\nimport (\"fmt\"; \"os\")\nfunc main(){ b,_ := os.ReadFile(\"/etc/passwd\"); fmt.Println(string(b)) }"}'

# Infinite loop -> SIGKILL at 1s (exit_code: 124, timed_out: true)
curl -sS -X POST http://127.0.0.1:8090/v1/run \
  -H "Content-Type: application/json" \
  -d '{"language":"go","code":"package main\nfunc main(){ for {} }","timeout_ms":1000}'
```

### Option B: Test Directly Over Wi-Fi LAN Against Your Android Phone (`192.168.x.x:8090`)

1. Open **Pocket Runner** on your phone. It binds to LAN (`0.0.0.0:8090`) by default and displays your phone's IP (e.g., `http://192.168.1.42:8090`) in the **Server** tab.
2. Tap **Token** to copy the Bearer Token (or toggle **Require Bearer Token on LAN** off on trusted home Wi-Fi).
3. *(Optional)* In the **Packs** tab, tap **Install** on **Python 3.12 (WASI)** (~25MB, SHA-256 verified).

```bash
export PHONE_URL="http://192.168.1.42:8090"
export TOKEN="<paste-bearer-token-from-app>"

# 1. Health check (no auth required)
curl -sS "$PHONE_URL/health"

# 2. Run Go on the phone over LAN
curl -sS -X POST "$PHONE_URL/v1/run" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"language":"go","code":"package main\nimport \"fmt\"\nfunc main(){ fmt.Println(\"Hello from Pixel LAN!\") }"}'

# 3. Run Python 3.12 WASI on the phone over LAN
curl -sS -X POST "$PHONE_URL/v1/run" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"language":"python","code":"import math; print(math.factorial(10))"}'

# 4. Call MCP tools/list directly on the phone
curl -sS -X POST "$PHONE_URL/mcp" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list"}'

# 5. Call MCP search on the phone
curl -sS -X POST "$PHONE_URL/mcp" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search","arguments":{"query":"wazero webassembly go"}}}'

# 6. Call MCP fetch_url_content on the phone (and verify SSRF guard)
curl -sS -X POST "$PHONE_URL/mcp" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fetch_url_content","arguments":{"url":"https://example.com"}}}'

# SSRF test -> blocked!
curl -sS -X POST "$PHONE_URL/mcp" \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "Accept: application/json, text/event-stream" \
  -d '{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fetch_url_content","arguments":{"url":"http://192.168.1.1"}}}'
```

### Connecting to `OlliteRT-WebUI`
Tap **Copy OlliteRT-WebUI MCP JSON** in the Pocket Runner **Server** tab and paste it into `OlliteRT-WebUI` → **MCP → Import JSON**:
```json
{
  "mcpServers": {
    "pocket-runner": {
      "transport": "http",
      "url": "http://192.168.1.42:8090/mcp",
      "headers": {
        "Authorization": "Bearer <token>"
      }
    }
  }
}
```

### Connecting `../go-local-mcp` Over LAN (Optional)
```bash
cd ../go-local-mcp
go test -v ./...
POCKET_RUNNER_URL="http://192.168.1.42:8090" \
POCKET_RUNNER_TOKEN="<token>" \
PORT=8088 go run .
```
