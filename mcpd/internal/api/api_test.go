package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pocket-runner/mcpd/internal/api"
	"pocket-runner/mcpd/internal/config"
	"pocket-runner/mcpd/internal/logbus"
	"pocket-runner/mcpd/internal/packs"
	"pocket-runner/mcpd/internal/runner"
)

func TestMain(m *testing.M) {
	for _, arg := range os.Args[1:] {
		if arg == "--exec" {
			os.Exit(runner.RunWorker())
		}
	}
	os.Exit(m.Run())
}

func newTestServer(t *testing.T, dataDir string) (*httptest.Server, *config.Config, *packs.Manager) {
	t.Helper()
	if dataDir == "" {
		dataDir = t.TempDir()
	}
	cfg := config.Default()
	cfg.DataDir = dataDir
	cfg.Token = "test-secret-token-1234567890"
	cfg.DefaultTimeoutMs = 8000
	cfg.MaxTimeoutMs = 15000

	bus := logbus.New(100)
	packMgr, err := packs.NewManager(cfg.PacksDir(), bus, nil)
	if err != nil {
		t.Fatalf("packs.NewManager: %v", err)
	}
	sup := runner.NewSupervisor(cfg, packMgr, bus)
	srv := api.New(cfg, sup, packMgr, bus)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts, cfg, packMgr
}

func postRun(t *testing.T, baseURL string, req runner.ExecRequest) runner.ExecResult {
	t.Helper()
	b, _ := json.Marshal(req)
	resp, err := http.Post(baseURL+"/v1/run", "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("POST /v1/run failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var res runner.ExecResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("decode ExecResult: %v", err)
	}
	return res
}

func TestGoHelloAndStdin(t *testing.T) {
	ts, _, _ := newTestServer(t, "")
	res := postRun(t, ts.URL, runner.ExecRequest{
		Language: "golang",
		Code: `package main
import (
	"fmt"
	"encoding/json"
)
func main() {
	var name string
	fmt.Scan(&name)
	b, _ := json.Marshal(map[string]any{"hello": name, "sum": 2 + 3})
	fmt.Println(string(b))
}`,
		Stdin: "PocketRunner",
	})
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d: stderr=%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, `"hello":"PocketRunner"`) || !strings.Contains(res.Stdout, `"sum":5`) {
		t.Fatalf("unexpected stdout: %q", res.Stdout)
	}
}

func TestGoContainmentBlocksOSNetExecUnsafe(t *testing.T) {
	ts, _, _ := newTestServer(t, "")
	cases := []struct {
		name string
		code string
	}{
		{
			name: "block_os_readfile",
			code: `package main
import ("fmt"; "os")
func main() { b, _ := os.ReadFile("/etc/passwd"); fmt.Println(string(b)) }`,
		},
		{
			name: "block_os_exec",
			code: `package main
import ("fmt"; "os/exec")
func main() { out, _ := exec.Command("id").Output(); fmt.Println(string(out)) }`,
		},
		{
			name: "block_net_http",
			code: `package main
import ("fmt"; "net/http")
func main() { r, _ := http.Get("https://example.com"); fmt.Println(r) }`,
		},
		{
			name: "block_syscall",
			code: `package main
import ("fmt"; "syscall")
func main() { fmt.Println(syscall.Getpid()) }`,
		},
		{
			name: "block_unsafe",
			code: `package main
import ("fmt"; "unsafe")
func main() { var x int; fmt.Println(unsafe.Sizeof(x)) }`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := postRun(t, ts.URL, runner.ExecRequest{
				Language: "go",
				Code:     tc.code,
			})
			if res.ExitCode == 0 {
				t.Fatalf("expected %s to be BLOCKED (non-zero exit), got exit=0 stdout=%q", tc.name, res.Stdout)
			}
			if strings.Contains(res.Stdout, "root:") {
				t.Fatalf("SECURITY VIOLATION: leaked /etc/passwd in %s", tc.name)
			}
		})
	}
}

func TestGoInfiniteLoopKilled(t *testing.T) {
	ts, _, _ := newTestServer(t, "")
	start := time.Now()
	res := postRun(t, ts.URL, runner.ExecRequest{
		Language:  "go",
		Code:      `package main; func main() { for {} }`,
		TimeoutMs: 1000,
	})
	elapsed := time.Since(start)
	if !res.TimedOut || res.ExitCode != 124 {
		t.Fatalf("expected timeout (timed_out=true, exit=124), got timed_out=%v exit=%d stderr=%q", res.TimedOut, res.ExitCode, res.Stderr)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("infinite loop took too long to kill: %v", elapsed)
	}
}

func TestGoOutputFloodContained(t *testing.T) {
	ts, _, _ := newTestServer(t, "")
	res := postRun(t, ts.URL, runner.ExecRequest{
		Language:  "go",
		Code:      `package main; import "fmt"; func main() { for { fmt.Println("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") } }`,
		TimeoutMs: 3000,
	})
	if !res.Truncated {
		t.Fatalf("expected truncated=true on output flood")
	}
	if len(res.Stdout) > 40*1024 {
		t.Fatalf("stdout exceeded safe limit: %d bytes", len(res.Stdout))
	}
}

func TestWasmExecutionAndContainment(t *testing.T) {
	ts, _, _ := newTestServer(t, "")

	// Build a real WASI wasm binary using Go toolchain that tries both stdin/stdout and reading /etc/passwd
	tmpDir := t.TempDir()
	src := `package main
import (
	"fmt"
	"os"
)
func main() {
	var s string
	fmt.Scan(&s)
	fmt.Println("wasm_echo:" + s)
	if _, err := os.ReadFile("/etc/passwd"); err != nil {
		fmt.Println("passwd_blocked:true")
	} else {
		fmt.Println("passwd_blocked:false")
	}
}`
	srcPath := filepath.Join(tmpDir, "main.go")
	wasmPath := filepath.Join(tmpDir, "prog.wasm")
	if err := os.WriteFile(srcPath, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	buildCmd := exec.Command("go", "build", "-o", wasmPath, srcPath)
	buildCmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build wasip1 test binary: %v\n%s", err, string(out))
	}
	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}

	res := postRun(t, ts.URL, runner.ExecRequest{
		Language:   "wasm",
		WasmBase64: base64.StdEncoding.EncodeToString(wasmBytes),
		Stdin:      "hello_wasi",
	})
	if res.ExitCode != 0 {
		t.Fatalf("wasm exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "wasm_echo:hello_wasi") {
		t.Fatalf("missing wasm echo: %q", res.Stdout)
	}
	if !strings.Contains(res.Stdout, "passwd_blocked:true") {
		t.Fatalf("SECURITY VIOLATION: wasm was able to read /etc/passwd: %q", res.Stdout)
	}
}

func TestMCPStreamableHTTP(t *testing.T) {
	ts, _, _ := newTestServer(t, "")

	callMCP := func(payload map[string]any) string {
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("MCP POST failed: %v", err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("MCP status %d: %s", resp.StatusCode, buf.String())
		}
		return buf.String()
	}

	// 1. tools/list — verify default tools exposed and run_wasm / read_local_document are NOT exposed by default
	listBody := callMCP(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/list",
	})
	for _, name := range []string{"code_compiler", "search", "fetch_url_content"} {
		if !strings.Contains(listBody, name) {
			t.Fatalf("tools/list missing expected tool %q: %s", name, listBody)
		}
	}
	if strings.Contains(listBody, `"name":"run_wasm"`) {
		t.Fatalf("expected run_wasm to be disabled from MCP by default: %s", listBody)
	}
	if strings.Contains(listBody, "read_local_document") {
		t.Fatalf("SECURITY VIOLATION: read_local_document should not be exposed: %s", listBody)
	}

	// 2. tools/call code_compiler
	callBody := callMCP(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "code_compiler",
			"arguments": map[string]any{
				"language": "go",
				"code":     `package main; import "fmt"; func main() { fmt.Println(6 * 7) }`,
			},
		},
	})
	if !strings.Contains(callBody, "42") {
		t.Fatalf("MCP tools/call missing 42: %s", callBody)
	}

	// 3. tools/call fetch_url_content SSRF block (192.168.1.1 & localhost must be rejected)
	ssrfBody := callMCP(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "fetch_url_content",
			"arguments": map[string]any{
				"url": "http://192.168.1.1/admin",
			},
		},
	})
	if !strings.Contains(ssrfBody, "blocked") || !strings.Contains(ssrfBody, `"isError":true`) {
		t.Fatalf("expected SSRF block on 192.168.1.1, got: %s", ssrfBody)
	}

	// 4. Dynamic tool toggle hides disabled tools on next tools/list
	toggleReq, _ := http.NewRequest(http.MethodPatch, ts.URL+"/v1/tools", strings.NewReader(`{"code_compiler":true,"run_wasm":false,"search":false,"fetch_url_content":true}`))
	toggleReq.Header.Set("Content-Type", "application/json")
	toggleResp, err := http.DefaultClient.Do(toggleReq)
	if err != nil {
		t.Fatal(err)
	}
	toggleResp.Body.Close()
	if toggleResp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /v1/tools status %d", toggleResp.StatusCode)
	}
	listAfter := callMCP(map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/list",
	})
	if strings.Contains(listAfter, `"name":"search"`) || strings.Contains(listAfter, `"name":"run_wasm"`) {
		t.Fatalf("expected search and run_wasm to be hidden after toggle: %s", listAfter)
	}
	if !strings.Contains(listAfter, `"name":"code_compiler"`) || !strings.Contains(listAfter, `"name":"fetch_url_content"`) {
		t.Fatalf("expected code_compiler and fetch_url_content to remain enabled: %s", listAfter)
	}
}

func TestLANAuthToggle(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.Token = "lan-secret-token-abcdef123456"
	cfg.AuthEnabled = true

	bus := logbus.New(50)
	packMgr, err := packs.NewManager(cfg.PacksDir(), bus, nil)
	if err != nil {
		t.Fatal(err)
	}
	sup := runner.NewSupervisor(cfg, packMgr, bus)
	handler := api.New(cfg, sup, packMgr, bus).Handler()

	// Simulated LAN client IP 192.168.1.55 without token -> 401 when AuthEnabled=true
	req := httptest.NewRequest(http.MethodPost, "/v1/run", strings.NewReader(`{"language":"go","code":"package main; func main(){}"}`))
	req.RemoteAddr = "192.168.1.55:54321"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for LAN request without token, got %d", rec.Code)
	}

	// Same LAN IP with valid Bearer token -> 200
	reqAuth := httptest.NewRequest(http.MethodPost, "/v1/run", strings.NewReader(`{"language":"go","code":"package main; import \"fmt\"; func main(){ fmt.Println(\"lan-ok\") }"}`))
	reqAuth.RemoteAddr = "192.168.1.55:54321"
	reqAuth.Header.Set("Authorization", "Bearer "+cfg.Token)
	recAuth := httptest.NewRecorder()
	handler.ServeHTTP(recAuth, reqAuth)
	if recAuth.Code != http.StatusOK || !strings.Contains(recAuth.Body.String(), "lan-ok") {
		t.Fatalf("expected 200 lan-ok, got %d: %s", recAuth.Code, recAuth.Body.String())
	}

	// Same LAN IP without token when AuthEnabled=false -> 200
	cfg.AuthEnabled = false
	reqOpen := httptest.NewRequest(http.MethodPost, "/v1/run", strings.NewReader(`{"language":"go","code":"package main; import \"fmt\"; func main(){ fmt.Println(\"open-ok\") }"}`))
	reqOpen.RemoteAddr = "192.168.1.55:54321"
	recOpen := httptest.NewRecorder()
	handler.ServeHTTP(recOpen, reqOpen)
	if recOpen.Code != http.StatusOK || !strings.Contains(recOpen.Body.String(), "open-ok") {
		t.Fatalf("expected 200 open-ok when AuthEnabled=false, got %d: %s", recOpen.Code, recOpen.Body.String())
	}
}

func TestPythonWASIPackAndContainment(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping python-wasi download/execution test in -short mode")
	}
	// Cache downloaded python.wasm in /tmp/pocket-runner-test-cache so repeated test runs are instant
	cacheDir := "/tmp/pocket-runner-test-cache"
	ts, _, packMgr := newTestServer(t, cacheDir)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := packMgr.Install(ctx, packs.PackPythonWASI); err != nil {
		t.Fatalf("failed to install python-wasi pack: %v", err)
	}

	// 1. Basic Python + stdin + stdlib json/math
	res := postRun(t, ts.URL, runner.ExecRequest{
		Language: "python",
		Code: `import json, math
name = input().strip()
print(json.dumps({"name": name, "sqrt": math.isqrt(144)}))`,
		Stdin: "Alice\n",
	})
	if res.ExitCode != 0 {
		t.Fatalf("python exit=%d stderr=%q stdout=%q", res.ExitCode, res.Stderr, res.Stdout)
	}
	if !strings.Contains(res.Stdout, `"name": "Alice"`) || !strings.Contains(res.Stdout, `"sqrt": 12`) {
		t.Fatalf("unexpected python stdout: %q", res.Stdout)
	}

	// 2. Containment: block reading /etc/passwd
	resFile := postRun(t, ts.URL, runner.ExecRequest{
		Language: "py",
		Code:     `print(open('/etc/passwd').read())`,
	})
	if resFile.ExitCode == 0 || strings.Contains(resFile.Stdout, "root:") {
		t.Fatalf("SECURITY VIOLATION: python read /etc/passwd: exit=%d stdout=%q", resFile.ExitCode, resFile.Stdout)
	}

	// 3. Containment: infinite loop killed cleanly
	resLoop := postRun(t, ts.URL, runner.ExecRequest{
		Language:  "py",
		Code:      `while True: pass`,
		TimeoutMs: 1200,
	})
	if !resLoop.TimedOut || resLoop.ExitCode != 124 {
		t.Fatalf("expected python infinite loop timeout, got timed_out=%v exit=%d stderr=%q", resLoop.TimedOut, resLoop.ExitCode, resLoop.Stderr)
	}

	// 4. Rich tracebacks: runtime and syntax errors include the offending source line and fuzzy "Did you mean" hint
	resErr := postRun(t, ts.URL, runner.ExecRequest{
		Language: "py",
		Code:     "def kadane_algorithm(a):\n    return sum(a)\nprint(kadanealgorithm([1, 2]))\n",
	})
	if resErr.ExitCode == 0 {
		t.Fatalf("expected NameError non-zero exit")
	}
	if !strings.Contains(resErr.Stderr, "kadanealgorithm([1, 2])") || !strings.Contains(resErr.Stderr, "Did you mean: 'kadane_algorithm'?") {
		t.Fatalf("expected Python traceback to include source line and fuzzy suggestion, got: %q", resErr.Stderr)
	}
}

func TestBearerAuthRequiredWhenConfigured(t *testing.T) {
	ts, cfg, _ := newTestServer(t, "")
	cfg.RequireLoopAuth = true

	// Without token -> 401
	resp, err := http.Post(ts.URL+"/v1/run", "application/json", strings.NewReader(`{"language":"go","code":"package main; func main(){}"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", resp.StatusCode)
	}

	// With token -> 200
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/run", strings.NewReader(`{"language":"go","code":"package main; import \"fmt\"; func main(){ fmt.Println(\"ok\") }"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got %d", resp2.StatusCode)
	}
}

func TestJavaScriptExecutionAndContainment(t *testing.T) {
	ts, _, _ := newTestServer(t, "")

	// 1. Modern JS + stdin via readInput() and fs.readFileSync(0)
	res := postRun(t, ts.URL, runner.ExecRequest{
		Language: "javascript",
		Code: `const fs = require("fs");
const raw = fs.readFileSync(0, "utf8").trim();
const nums = raw.split(/\s+/).map(Number);
const sum = nums.reduce((a, b) => a + b, 0);
console.log("js_sum=" + sum, "len=" + nums.length);`,
		Stdin: "10 20 12\n",
	})
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "js_sum=42 len=3") {
		t.Fatalf("unexpected js result: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}

	// 2. Containment: block reading /etc/passwd
	resBlock := postRun(t, ts.URL, runner.ExecRequest{
		Language: "js",
		Code:     `const fs = require("fs"); console.log(fs.readFileSync("/etc/passwd", "utf8"));`,
	})
	if resBlock.ExitCode == 0 || strings.Contains(resBlock.Stdout, "root:") {
		t.Fatalf("SECURITY VIOLATION: js read /etc/passwd: exit=%d stdout=%q", resBlock.ExitCode, resBlock.Stdout)
	}

	// 3. Containment: infinite loop killed
	resLoop := postRun(t, ts.URL, runner.ExecRequest{
		Language:  "js",
		Code:      `while (true) {}`,
		TimeoutMs: 1000,
	})
	if !resLoop.TimedOut || resLoop.ExitCode != 124 {
		t.Fatalf("expected js timeout, got timed_out=%v exit=%d stderr=%q", resLoop.TimedOut, resLoop.ExitCode, resLoop.Stderr)
	}
}

func TestCExecutionAndContainment(t *testing.T) {
	ts, _, _ := newTestServer(t, "")

	// 1. Standard C with stdio, math, limits, and stdin
	res := postRun(t, ts.URL, runner.ExecRequest{
		Language: "c",
		Code: `#include <stdio.h>
#include <math.h>
#include <limits.h>
int main() {
    int n = 0;
    scanf("%d", &n);
    printf("c_sq=%d max_ok=%d\n", n * n, INT_MAX > 0 ? 1 : 0);
    return 0;
}`,
		Stdin: "12\n",
	})
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "c_sq=144 max_ok=1") {
		t.Fatalf("unexpected C result: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}

	// 2. Containment: block reading /etc/passwd
	resBlock := postRun(t, ts.URL, runner.ExecRequest{
		Language: "c",
		Code: `#include <stdio.h>
int main() {
    FILE *f = fopen("/etc/passwd", "r");
    printf("opened=%d\n", f != NULL ? 1 : 0);
    return 0;
}`,
	})
	if strings.Contains(resBlock.Stdout, "root:") || strings.Contains(resBlock.Stdout, "opened=1") {
		t.Fatalf("SECURITY VIOLATION: C opened /etc/passwd: stdout=%q stderr=%q", resBlock.Stdout, resBlock.Stderr)
	}

	// 3. Containment: infinite loop killed
	resLoop := postRun(t, ts.URL, runner.ExecRequest{
		Language:  "c",
		Code:      `int main() { while (1) {} return 0; }`,
		TimeoutMs: 1000,
	})
	if !resLoop.TimedOut || resLoop.ExitCode != 124 {
		t.Fatalf("expected C timeout, got timed_out=%v exit=%d stderr=%q", resLoop.TimedOut, resLoop.ExitCode, resLoop.Stderr)
	}
}

func TestSQLiteExecutionAndContainment(t *testing.T) {
	ts, _, _ := newTestServer(t, "")

	// 1. Multi-statement SQLite in-memory query + window function + stdin_lines
	res := postRun(t, ts.URL, runner.ExecRequest{
		Language: "sql",
		Code: `CREATE TABLE items (name TEXT, price INT);
INSERT INTO items VALUES ('apple', 3), ('book', 12), ('pen', 5);
SELECT name, price, SUM(price) OVER () AS total FROM items ORDER BY price DESC;`,
	})
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "book") || !strings.Contains(res.Stdout, "20") {
		t.Fatalf("unexpected sql result: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}

	// 2. Containment: block ATTACH DATABASE
	resAttach := postRun(t, ts.URL, runner.ExecRequest{
		Language: "sqlite",
		Code:     `ATTACH DATABASE '/etc/passwd' AS p;`,
	})
	if resAttach.ExitCode == 0 {
		t.Fatalf("SECURITY VIOLATION: expected ATTACH DATABASE to be blocked")
	}
}

func TestJQExecution(t *testing.T) {
	ts, _, _ := newTestServer(t, "")

	// 1. Transform JSON stdin
	res := postRun(t, ts.URL, runner.ExecRequest{
		Language: "jq",
		Code:     `.items | map(.price * .qty) | add`,
		Stdin:    `{"items":[{"price":4,"qty":3},{"price":10,"qty":2}]}`,
	})
	if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "32" {
		t.Fatalf("unexpected jq result: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}

	// 2. Null-input expression without stdin
	resNull := postRun(t, ts.URL, runner.ExecRequest{
		Language: "jq",
		Code:     `[range(1;6)] | add`,
	})
	if resNull.ExitCode != 0 || strings.TrimSpace(resNull.Stdout) != "15" {
		t.Fatalf("unexpected jq null-input result: exit=%d stdout=%q stderr=%q", resNull.ExitCode, resNull.Stdout, resNull.Stderr)
	}
}

func TestPHPAndRubyWASIPacksAndContainment(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping php/ruby wasi pack download/execution test in -short mode")
	}
	cacheDir := "/tmp/pocket-runner-test-cache"
	ts, _, packMgr := newTestServer(t, cacheDir)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := packMgr.Install(ctx, packs.PackPHPWASI); err != nil {
		t.Fatalf("failed to install php-wasi pack: %v", err)
	}
	if err := packMgr.Install(ctx, packs.PackRubyWASI); err != nil {
		t.Fatalf("failed to install ruby-wasi pack: %v", err)
	}

	// 1. PHP execution + stdin
	resPHP := postRun(t, ts.URL, runner.ExecRequest{
		Language: "php",
		Code: `<?php
$name = trim(file_get_contents('php://stdin'));
echo "php_hello=" . $name . " sum=" . array_sum([2, 4, 6]) . "\n";`,
		Stdin: "Pixel\n",
	})
	if resPHP.ExitCode != 0 || !strings.Contains(resPHP.Stdout, "php_hello=Pixel sum=12") {
		t.Fatalf("unexpected PHP result: exit=%d stdout=%q stderr=%q", resPHP.ExitCode, resPHP.Stdout, resPHP.Stderr)
	}

	// PHP containment: block /etc/passwd
	resPHPBlock := postRun(t, ts.URL, runner.ExecRequest{
		Language: "php",
		Code:     `<?php echo @file_get_contents('/etc/passwd');`,
	})
	if strings.Contains(resPHPBlock.Stdout, "root:") {
		t.Fatalf("SECURITY VIOLATION: PHP read /etc/passwd: %q", resPHPBlock.Stdout)
	}

	// 2. Ruby execution + stdin
	resRuby := postRun(t, ts.URL, runner.ExecRequest{
		Language: "ruby",
		Code: `name = STDIN.read.strip
puts "ruby_hello=#{name} sum=#{(1..5).sum}"`,
		Stdin: "Pixel\n",
	})
	if resRuby.ExitCode != 0 || !strings.Contains(resRuby.Stdout, "ruby_hello=Pixel sum=15") {
		t.Fatalf("unexpected Ruby result: exit=%d stdout=%q stderr=%q", resRuby.ExitCode, resRuby.Stdout, resRuby.Stderr)
	}

	// Ruby containment: block /etc/passwd
	resRubyBlock := postRun(t, ts.URL, runner.ExecRequest{
		Language: "rb",
		Code:     `puts File.read('/etc/passwd')`,
	})
	if resRubyBlock.ExitCode == 0 || strings.Contains(resRubyBlock.Stdout, "root:") {
		t.Fatalf("SECURITY VIOLATION: Ruby read /etc/passwd: exit=%d stdout=%q", resRubyBlock.ExitCode, resRubyBlock.Stdout)
	}
}
