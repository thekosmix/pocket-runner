package runner

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing/fstest"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

func runWasmBytes(ctx context.Context, wasmBytes []byte, args []string, env map[string]string, maxMemMB int, cacheDir string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runWasmBytesWithFS(ctx, wasmBytes, args, env, nil, maxMemMB, cacheDir, stdin, stdout, stderr)
}

func runWasmBytesWithFS(ctx context.Context, wasmBytes []byte, args []string, env map[string]string, memFS fs.FS, maxMemMB int, cacheDir string, stdin io.Reader, stdout, stderr io.Writer) int {
	if maxMemMB <= 0 {
		maxMemMB = 128
	}
	// Each WebAssembly memory page is 64KiB (16 pages = 1 MiB).
	maxPages := uint32(maxMemMB * 16)

	rtCfg := wazero.NewRuntimeConfig().
		WithMemoryLimitPages(maxPages).
		WithCloseOnContextDone(true)

	if cacheDir != "" {
		if cache, err := wazero.NewCompilationCacheWithDir(cacheDir); err == nil {
			defer cache.Close(context.Background())
			rtCfg = rtCfg.WithCompilationCache(cache)
		}
	}

	rt := wazero.NewRuntimeWithConfig(ctx, rtCfg)
	defer rt.Close(context.Background())

	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		fmt.Fprintf(stderr, "wasi init error: %v\n", err)
		return 1
	}

	// Strict capability isolation:
	// - Zero host filesystem mounts (only optional ephemeral read-only in-memory fs.FS)
	// - Zero network sockets
	// - Explicitly controlled args and env only
	modCfg := wazero.NewModuleConfig().
		WithStdin(stdin).
		WithStdout(stdout).
		WithStderr(stderr).
		WithSysWalltime().
		WithSysNanotime().
		WithSysNanosleep()

	if memFS != nil {
		modCfg = modCfg.WithFSConfig(wazero.NewFSConfig().WithFSMount(memFS, "/"))
	}
	if len(args) > 0 {
		modCfg = modCfg.WithArgs(args...)
	}
	for k, v := range env {
		modCfg = modCfg.WithEnv(k, v)
	}

	mod, err := rt.InstantiateWithConfig(ctx, wasmBytes, modCfg)
	if err != nil {
		var exitErr *sys.ExitError
		if errors.As(err, &exitErr) {
			return int(exitErr.ExitCode())
		}
		if ctx.Err() != nil {
			fmt.Fprintf(stderr, "execution timed out\n")
			return 124
		}
		fmt.Fprintf(stderr, "wasm execution error: %v\n", err)
		return 1
	}
	_ = mod.Close(context.Background())
	return 0
}

func runWasmBase64(ctx context.Context, wasmB64 string, userArgs []string, maxMemMB int, stdin io.Reader, stdout, stderr io.Writer) int {
	if wasmB64 == "" {
		fmt.Fprintln(stderr, "error: wasm_base64 is required for wasm execution")
		return 1
	}
	raw, err := base64.StdEncoding.DecodeString(wasmB64)
	if err != nil {
		fmt.Fprintf(stderr, "error: invalid wasm_base64: %v\n", err)
		return 1
	}
	args := append([]string{"program.wasm"}, userArgs...)
	return runWasmBytes(ctx, raw, args, nil, maxMemMB, "", stdin, stdout, stderr)
}

func runPythonWasm(ctx context.Context, pythonWasmPath, cacheDir, code string, userArgs []string, maxMemMB int, stdin io.Reader, stdout, stderr io.Writer) int {
	if pythonWasmPath == "" {
		fmt.Fprintln(stderr, "error: python runtime pack is not installed (install 'python-wasi' in Packs tab)")
		return 1
	}
	if code == "" {
		fmt.Fprintln(stderr, "error: empty Python code")
		return 1
	}
	wasmBytes, err := os.ReadFile(pythonWasmPath)
	if err != nil {
		fmt.Fprintf(stderr, "error reading python runtime pack: %v\n", err)
		return 1
	}
	// Run via a zero-import wrapper so Python prints the exact offending source line AND
	// "Did you mean: '<name>'?" hints on NameError/UnboundLocalError without importing slow
	// stdlib modules inside WASI. User stdin remains untouched (code in argv[1]).
	const pyWrapper = `import sys
_src = sys.argv[1]
sys.argv = ["<main>"] + sys.argv[2:]
_ns = {"__name__": "__main__", "__file__": "<main>"}
def _edit_dist(a, b):
    if abs(len(a) - len(b)) > 2:
        return 3
    prev = list(range(len(b) + 1))
    for i, ca in enumerate(a, 1):
        cur = [i]
        for j, cb in enumerate(b, 1):
            cur.append(min(cur[-1] + 1, prev[j] + 1, prev[j - 1] + (0 if ca == cb else 1)))
        prev = cur
    return prev[-1]
def _suggest(bad, frame):
    if not bad:
        return None
    cands = set(_ns.keys())
    if frame is not None:
        cands.update(frame.f_locals.keys())
        cands.update(frame.f_globals.keys())
    bad_norm = bad.replace("_", "").lower()
    best_name, best_score = None, 99
    for name in cands:
        if name.startswith("_") or name == bad:
            continue
        if name.replace("_", "").lower() == bad_norm:
            return name
        d = _edit_dist(bad.lower(), name.lower())
        if d <= 2 and d < best_score:
            best_score, best_name = d, name
    return best_name
try:
    exec(compile(_src, "<main>", "exec"), _ns)
except SystemExit:
    raise
except SyntaxError as _e:
    _lines = _src.splitlines()
    _ln = _e.lineno or 1
    sys.stderr.write(f'  File "<main>", line {_ln}\n')
    if 1 <= _ln <= len(_lines):
        _line = _lines[_ln - 1]
        sys.stderr.write(f'    {_line}\n')
        if _e.offset and _e.offset > 0:
            sys.stderr.write('    ' + ' ' * (_e.offset - 1) + '^\n')
    sys.stderr.write(f'{type(_e).__name__}: {_e.msg}\n')
    sys.exit(1)
except BaseException as _e:
    _lines = _src.splitlines()
    sys.stderr.write('Traceback (most recent call last):\n')
    _tb = _e.__traceback__.tb_next if _e.__traceback__ else None
    _last_frame = None
    while _tb is not None:
        _f = _tb.tb_frame
        _last_frame = _f
        _fn = _f.f_code.co_filename
        _ln = _tb.tb_lineno
        sys.stderr.write(f'  File "{_fn}", line {_ln}, in {_f.f_code.co_name}\n')
        if _fn == "<main>" and 1 <= _ln <= len(_lines):
            sys.stderr.write(f'    {_lines[_ln - 1].strip()}\n')
        _tb = _tb.tb_next
    _msg = f'{type(_e).__name__}: {_e}'
    if isinstance(_e, (NameError, UnboundLocalError)):
        _bad = getattr(_e, "name", None)
        if not _bad:
            _parts = str(_e).split("'")
            if len(_parts) >= 2:
                _bad = _parts[1]
        _hint = _suggest(_bad, _last_frame)
        if _hint:
            _msg += f". Did you mean: '{_hint}'?"
    sys.stderr.write(_msg + '\n')
    sys.exit(1)
`
	// -I: isolated mode (ignore env/user site), -B: don't write .pyc, -c: execute wrapper
	args := []string{"python", "-I", "-B", "-c", pyWrapper, code}
	args = append(args, userArgs...)
	env := map[string]string{
		"PYTHONUNBUFFERED":        "1",
		"PYTHONDONTWRITEBYTECODE": "1",
	}
	return runWasmBytes(ctx, wasmBytes, args, env, maxMemMB, cacheDir, stdin, stdout, stderr)
}

func runPHPWasm(ctx context.Context, phpWasmPath, cacheDir, code string, userArgs []string, maxMemMB int, stdin io.Reader, stdout, stderr io.Writer) int {
	if phpWasmPath == "" {
		fmt.Fprintln(stderr, "error: php runtime pack ('php-wasi') is not installed yet (install it in Packs tab)")
		return 1
	}
	if strings.TrimSpace(code) == "" {
		fmt.Fprintln(stderr, "error: empty PHP code")
		return 1
	}
	wasmBytes, err := os.ReadFile(phpWasmPath)
	if err != nil {
		fmt.Fprintf(stderr, "error reading php runtime pack: %v\n", err)
		return 1
	}
	stdinBytes, _ := io.ReadAll(io.LimitReader(stdin, 2*1024*1024))
	src := code
	if !strings.Contains(src, "<?php") && !strings.Contains(src, "<?=") {
		src = "<?php\n" + src + "\n"
	}
	// php-cgi doesn't register php://stdin; map it cleanly to our in-memory /stdin file
	src = strings.ReplaceAll(src, "php://stdin", "/stdin")
	prelude := "<?php if (!defined('STDIN')) { define('STDIN', fopen('/stdin', 'r')); }\n"
	memFS := fstest.MapFS{
		"main.php": &fstest.MapFile{
			Data: []byte(src),
			Mode: 0o444,
		},
		"_prelude.php": &fstest.MapFile{
			Data: []byte(prelude),
			Mode: 0o444,
		},
		"stdin": &fstest.MapFile{
			Data: stdinBytes,
			Mode: 0o444,
		},
	}
	// -q suppresses CGI HTTP headers; -d display_errors=stderr keeps stdout clean
	args := []string{
		"php-cgi", "-q",
		"-d", "display_errors=stderr",
		"-d", "html_errors=0",
		"-d", "error_reporting=E_ALL",
		"-d", "auto_prepend_file=/_prelude.php",
		"/main.php",
	}
	args = append(args, userArgs...)
	return runWasmBytesWithFS(ctx, wasmBytes, args, nil, memFS, maxMemMB, cacheDir, strings.NewReader(string(stdinBytes)), stdout, stderr)
}

func runRubyWasm(ctx context.Context, rubyWasmPath, cacheDir, code string, userArgs []string, maxMemMB int, stdin io.Reader, stdout, stderr io.Writer) int {
	if rubyWasmPath == "" {
		fmt.Fprintln(stderr, "error: ruby runtime pack ('ruby-wasi') is not installed yet (install it in Packs tab)")
		return 1
	}
	if strings.TrimSpace(code) == "" {
		fmt.Fprintln(stderr, "error: empty Ruby code")
		return 1
	}
	wasmBytes, err := os.ReadFile(rubyWasmPath)
	if err != nil {
		fmt.Fprintf(stderr, "error reading ruby runtime pack: %v\n", err)
		return 1
	}
	args := []string{"ruby", "--disable=gems,did_you_mean,syntax_suggest,error_highlight", "-e", code}
	if len(userArgs) > 0 {
		args = append(args, "--")
		args = append(args, userArgs...)
	}
	return runWasmBytes(ctx, wasmBytes, args, nil, maxMemMB, cacheDir, stdin, stdout, stderr)
}

// WarmupWasmCache pre-compiles a WASM binary into a persistent wazero compilation cache directory.
// RuntimeConfig options affecting generated code (e.g. WithCloseOnContextDone) MUST match runWasmBytes.
func WarmupWasmCache(ctx context.Context, wasmPath, cacheDir string, maxMemMB int) error {
	if maxMemMB <= 0 {
		maxMemMB = 128
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return err
	}
	wasmBytes, err := os.ReadFile(wasmPath)
	if err != nil {
		return err
	}
	cache, err := wazero.NewCompilationCacheWithDir(cacheDir)
	if err != nil {
		return err
	}
	defer cache.Close(context.Background())

	rtCfg := wazero.NewRuntimeConfig().
		WithMemoryLimitPages(uint32(maxMemMB * 16)).
		WithCloseOnContextDone(true).
		WithCompilationCache(cache)

	rt := wazero.NewRuntimeWithConfig(ctx, rtCfg)
	defer rt.Close(context.Background())

	compiled, err := rt.CompileModule(ctx, wasmBytes)
	if err != nil {
		return err
	}
	return compiled.Close(context.Background())
}
