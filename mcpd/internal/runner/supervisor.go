package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"pocket-runner/mcpd/internal/config"
	"pocket-runner/mcpd/internal/logbus"
	"pocket-runner/mcpd/internal/packs"
)

type Supervisor struct {
	cfg      *config.Config
	packs    *packs.Manager
	bus      *logbus.Bus
	sem      chan struct{}
	active   atomic.Int32
	warmupMu sync.Mutex
}

func NewSupervisor(cfg *config.Config, packMgr *packs.Manager, bus *logbus.Bus) *Supervisor {
	maxConc := cfg.MaxConcurrency
	if maxConc <= 0 {
		maxConc = 2
	}
	return &Supervisor{
		cfg:   cfg,
		packs: packMgr,
		bus:   bus,
		sem:   make(chan struct{}, maxConc),
	}
}

func (s *Supervisor) ActiveRuns() int {
	return int(s.active.Load())
}

func (s *Supervisor) AvailableLanguages() []string {
	langs := []string{"go", "js", "c", "sql", "jq"}
	if _, ok := s.packs.InstalledPath(packs.PackPythonWASI); ok {
		langs = append(langs, "py")
	}
	if _, ok := s.packs.InstalledPath(packs.PackPHPWASI); ok {
		langs = append(langs, "php")
	}
	if _, ok := s.packs.InstalledPath(packs.PackRubyWASI); ok {
		langs = append(langs, "ruby")
	}
	return langs
}

func (s *Supervisor) resolveAndWarmWasmPack(ctx context.Context, packID, langName string) (string, string, string) {
	p, ok := s.packs.InstalledPath(packID)
	if !ok {
		return "", "", fmt.Sprintf("%s runtime pack ('%s') is not installed yet; install it from the Packs tab or POST /v1/packs/%s/install", langName, packID, packID)
	}
	cacheDir := filepath.Join(filepath.Dir(p), "wazero-cache")
	warmedMarker := filepath.Join(cacheDir, ".warmed-v1")
	if _, err := os.Stat(warmedMarker); err != nil {
		s.warmupMu.Lock()
		if _, err2 := os.Stat(warmedMarker); err2 != nil {
			warmCtx, warmCancel := context.WithTimeout(ctx, 90*time.Second)
			if werr := WarmupWasmCache(warmCtx, p, cacheDir, s.cfg.MaxMemMB); werr == nil {
				_ = os.WriteFile(warmedMarker, []byte("ok\n"), 0o600)
			}
			warmCancel()
		}
		s.warmupMu.Unlock()
	}
	return p, cacheDir, ""
}

type limitedWriter struct {
	mu          sync.Mutex
	buf         bytes.Buffer
	limit       int
	hardKillAt  int
	totalSeen   int
	truncated   bool
	onFloodKill func()
	killed      bool
}

func newLimitedWriter(limit int, onFloodKill func()) *limitedWriter {
	if limit <= 0 {
		limit = 32 * 1024
	}
	return &limitedWriter{
		limit:       limit,
		hardKillAt:  limit * 8,
		onFloodKill: onFloodKill,
	}
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.totalSeen += len(p)
	remaining := w.limit - w.buf.Len()
	if remaining > 0 {
		if len(p) <= remaining {
			w.buf.Write(p)
		} else {
			w.buf.Write(p[:remaining])
			w.truncated = true
		}
	} else if len(p) > 0 {
		w.truncated = true
	}
	if !w.killed && w.totalSeen > w.hardKillAt && w.onFloodKill != nil {
		w.killed = true
		go w.onFloodKill()
	}
	return len(p), nil
}

func (w *limitedWriter) String() (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String(), w.truncated
}

func (s *Supervisor) Execute(ctx context.Context, req ExecRequest) ExecResult {
	start := time.Now()
	lang := NormalizeLanguage(req.Language)
	res := ExecResult{Language: lang}

	if lang == "" {
		res.ExitCode = 1
		res.Error = "language is required"
		res.Stderr = res.Error
		res.Output = res.Error
		return res
	}

	var runtimeWasmPath string
	var wasmCacheDir string
	switch lang {
	case "go", "js", "c", "sql", "jq":
		if strings.TrimSpace(req.Code) == "" {
			res.ExitCode = 1
			res.Error = fmt.Sprintf("code is required for %s", lang)
			res.Stderr = res.Error
			res.Output = res.Error
			return res
		}
	case "wasm":
		if strings.TrimSpace(req.WasmBase64) == "" {
			res.ExitCode = 1
			res.Error = "wasm_base64 is required for wasm"
			res.Stderr = res.Error
			res.Output = res.Error
			return res
		}
	case "py":
		if strings.TrimSpace(req.Code) == "" {
			res.ExitCode = 1
			res.Error = "code is required for python"
			res.Stderr = res.Error
			res.Output = res.Error
			return res
		}
		var errMsg string
		runtimeWasmPath, wasmCacheDir, errMsg = s.resolveAndWarmWasmPack(ctx, packs.PackPythonWASI, "python")
		if errMsg != "" {
			res.ExitCode = 1
			res.Error = errMsg
			res.Stderr = errMsg
			res.Output = errMsg
			return res
		}
	case "php":
		if strings.TrimSpace(req.Code) == "" {
			res.ExitCode = 1
			res.Error = "code is required for php"
			res.Stderr = res.Error
			res.Output = res.Error
			return res
		}
		var errMsg string
		runtimeWasmPath, wasmCacheDir, errMsg = s.resolveAndWarmWasmPack(ctx, packs.PackPHPWASI, "php")
		if errMsg != "" {
			res.ExitCode = 1
			res.Error = errMsg
			res.Stderr = errMsg
			res.Output = errMsg
			return res
		}
	case "ruby":
		if strings.TrimSpace(req.Code) == "" {
			res.ExitCode = 1
			res.Error = "code is required for ruby"
			res.Stderr = res.Error
			res.Output = res.Error
			return res
		}
		var errMsg string
		runtimeWasmPath, wasmCacheDir, errMsg = s.resolveAndWarmWasmPack(ctx, packs.PackRubyWASI, "ruby")
		if errMsg != "" {
			res.ExitCode = 1
			res.Error = errMsg
			res.Stderr = errMsg
			res.Output = errMsg
			return res
		}
	default:
		res.ExitCode = 1
		res.Error = fmt.Sprintf("unsupported language '%s'; available: %s", lang, strings.Join(s.AvailableLanguages(), ", "))
		res.Stderr = res.Error
		res.Output = res.Error
		return res
	}

	// Acquire concurrency slot
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-ctx.Done():
		res.ExitCode = 1
		res.Error = "request cancelled while waiting for execution slot"
		res.Stderr = res.Error
		res.Output = res.Error
		return res
	}
	s.active.Add(1)
	defer s.active.Add(-1)

	timeoutMs := req.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = s.cfg.DefaultTimeoutMs
	}
	if timeoutMs > s.cfg.MaxTimeoutMs {
		timeoutMs = s.cfg.MaxTimeoutMs
	}

	// Create an empty read-only working directory inside DataDir/tmp (works on both Linux and Android)
	tmpRoot := filepath.Join(s.cfg.DataDir, "tmp")
	_ = os.MkdirAll(tmpRoot, 0o700)
	scratchDir, err := os.MkdirTemp(tmpRoot, "pr-run-*")
	if err != nil {
		res.ExitCode = 1
		res.Error = fmt.Sprintf("failed to create sandbox dir: %v", err)
		res.Stderr = res.Error
		res.Output = res.Error
		return res
	}
	_ = os.Chmod(scratchDir, 0o500)
	defer func() {
		_ = os.Chmod(scratchDir, 0o700)
		_ = os.RemoveAll(scratchDir)
	}()

	exePath, err := os.Executable()
	if err != nil {
		res.ExitCode = 1
		res.Error = fmt.Sprintf("failed to locate worker binary: %v", err)
		res.Stderr = res.Error
		res.Output = res.Error
		return res
	}

	payload := WorkerPayload{
		Language:        lang,
		Code:            req.Code,
		WasmBase64:      req.WasmBase64,
		Args:            req.Args,
		TimeoutMs:       timeoutMs,
		MaxMemMB:        s.cfg.MaxMemMB,
		RuntimeWasmPath: runtimeWasmPath,
		WasmCacheDir:    wasmCacheDir,
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		res.ExitCode = 1
		res.Error = fmt.Sprintf("marshal worker payload: %v", err)
		res.Stderr = res.Error
		res.Output = res.Error
		return res
	}

	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		res.ExitCode = 1
		res.Error = fmt.Sprintf("create worker pipe: %v", err)
		res.Stderr = res.Error
		res.Output = res.Error
		return res
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	cmd := exec.Command(exePath, "--exec")
	cmd.Dir = scratchDir
	cmd.Env = []string{} // Strict: zero host env variables leaked into worker
	cmd.Stdin = strings.NewReader(req.Stdin)
	cmd.ExtraFiles = []*os.File{rPipe} // FD 3 in child
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}

	var killOnce sync.Once
	var flooded atomic.Bool
	killGroup := func() {
		killOnce.Do(func() {
			if cmd.Process != nil && cmd.Process.Pid > 0 {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		})
	}

	stdoutBuf := newLimitedWriter(s.cfg.MaxOutputBytes, func() {
		flooded.Store(true)
		killGroup()
	})
	stderrBuf := newLimitedWriter(s.cfg.MaxOutputBytes, func() {
		flooded.Store(true)
		killGroup()
	})
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		rPipe.Close()
		wPipe.Close()
		res.ExitCode = 1
		res.Error = fmt.Sprintf("failed to start worker: %v", err)
		res.Stderr = res.Error
		res.Output = res.Error
		return res
	}
	// Parent closes read end and writes payload asynchronously then closes write end
	rPipe.Close()
	go func() {
		_, _ = wPipe.Write(payloadBytes)
		_ = wPipe.Close()
	}()

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- cmd.Wait()
	}()

	var waitErr error
	timedOut := false
	select {
	case waitErr = <-doneCh:
	case <-runCtx.Done():
		timedOut = true
		killGroup()
		waitErr = <-doneCh
	}

	// Ensure no stray child process survives in the worker's process group
	killGroup()

	stdoutStr, outTrunc := stdoutBuf.String()
	stderrStr, errTrunc := stderrBuf.String()

	res.DurationMs = time.Since(start).Milliseconds()
	res.Stdout = stdoutStr
	res.Stderr = stderrStr
	res.Truncated = outTrunc || errTrunc
	res.TimedOut = timedOut

	if timedOut {
		res.ExitCode = 124
		res.Error = fmt.Sprintf("execution timed out after %dms", timeoutMs)
		if res.Stderr != "" && !strings.HasSuffix(res.Stderr, "\n") {
			res.Stderr += "\n"
		}
		res.Stderr += res.Error
	} else if flooded.Load() {
		res.ExitCode = 137
		res.Truncated = true
		res.Error = "output limit exceeded; process terminated"
		if res.Stderr != "" && !strings.HasSuffix(res.Stderr, "\n") {
			res.Stderr += "\n"
		}
		res.Stderr += res.Error
	} else if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = 1
			res.Error = waitErr.Error()
		}
	} else {
		res.ExitCode = 0
	}

	if res.Truncated {
		if outTrunc {
			res.Stdout += "\n... [output truncated]"
		}
		if errTrunc {
			res.Stderr += "\n... [stderr truncated]"
		}
	}

	// Combined output matching online_compiler expectations
	switch {
	case res.Stdout != "" && res.Stderr != "":
		res.Output = strings.TrimRight(res.Stdout, "\n") + "\n" + res.Stderr
	case res.Stdout != "":
		res.Output = res.Stdout
	default:
		res.Output = res.Stderr
	}

	if s.bus != nil {
		level := "info"
		if res.ExitCode != 0 {
			level = "warn"
		}
		msg := fmt.Sprintf("Ran %s (exit=%d, %dms)", lang, res.ExitCode, res.DurationMs)
		if res.TimedOut {
			msg = fmt.Sprintf("Timed out %s after %dms", lang, res.DurationMs)
		}
		s.bus.Publish(logbus.Event{
			Level:      level,
			Kind:       "run",
			Language:   lang,
			DurationMs: res.DurationMs,
			ExitCode:   res.ExitCode,
			TimedOut:   res.TimedOut,
			Message:    msg,
		})
	}

	return res
}

// RunWorker executes inside the isolated `mcpd --exec` child process.
func RunWorker() int {
	reqFile := os.NewFile(3, "worker-req")
	if reqFile == nil {
		fmt.Fprintln(os.Stderr, "worker error: missing request fd")
		return 1
	}
	raw, err := io.ReadAll(io.LimitReader(reqFile, 16*1024*1024))
	_ = reqFile.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "worker error: read payload: %v\n", err)
		return 1
	}

	var payload WorkerPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		fmt.Fprintf(os.Stderr, "worker error: invalid payload: %v\n", err)
		return 1
	}

	applyWorkerLimits(payload.TimeoutMs, payload.MaxMemMB)

	timeout := time.Duration(payload.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	switch payload.Language {
	case "go":
		return runGoYaegi(ctx, payload.Code, os.Stdin, os.Stdout, os.Stderr)
	case "js":
		return runJavaScript(ctx, payload.Code, os.Stdin, os.Stdout, os.Stderr)
	case "c":
		return runC(ctx, payload.Code, payload.Args, payload.MaxMemMB, os.Stdin, os.Stdout, os.Stderr)
	case "sql":
		return runSQLite(ctx, payload.Code, os.Stdin, os.Stdout, os.Stderr)
	case "jq":
		return runJQ(ctx, payload.Code, os.Stdin, os.Stdout, os.Stderr)
	case "wasm":
		return runWasmBase64(ctx, payload.WasmBase64, payload.Args, payload.MaxMemMB, os.Stdin, os.Stdout, os.Stderr)
	case "py":
		return runPythonWasm(ctx, payload.RuntimeWasmPath, payload.WasmCacheDir, payload.Code, payload.Args, payload.MaxMemMB, os.Stdin, os.Stdout, os.Stderr)
	case "php":
		return runPHPWasm(ctx, payload.RuntimeWasmPath, payload.WasmCacheDir, payload.Code, payload.Args, payload.MaxMemMB, os.Stdin, os.Stdout, os.Stderr)
	case "ruby":
		return runRubyWasm(ctx, payload.RuntimeWasmPath, payload.WasmCacheDir, payload.Code, payload.Args, payload.MaxMemMB, os.Stdin, os.Stdout, os.Stderr)
	default:
		fmt.Fprintf(os.Stderr, "unsupported language: %s\n", payload.Language)
		return 1
	}
}

func applyWorkerLimits(timeoutMs, maxMemMB int) {
	if maxMemMB > 0 {
		// Soft Go heap limit (leave room for host wazero metadata alongside guest WASI memory cap)
		debug.SetMemoryLimit(int64(maxMemMB+128) << 20)
	}
	// Wall-clock timeout + SIGKILL strictly bounds real time; RLIMIT_CPU is a backstop allowing multi-thread Go GC
	cpuSec := uint64((timeoutMs/1000)*4 + 10)
	if cpuSec < 12 {
		cpuSec = 12
	}
	_ = syscall.Setrlimit(syscall.RLIMIT_CPU, &syscall.Rlimit{Cur: cpuSec, Max: cpuSec})
	// RLIMIT_FSIZE = 0: strictly forbid writing any file bytes to disk inside the worker!
	_ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 0, Max: 0})
}
