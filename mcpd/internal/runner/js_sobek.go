package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/grafana/sobek"
)

type jsExitError struct {
	code int
}

func (e jsExitError) Error() string {
	return fmt.Sprintf("process.exit(%d)", e.code)
}

func runJavaScript(ctx context.Context, code string, stdin io.Reader, stdout, stderr io.Writer) int {
	if strings.TrimSpace(code) == "" {
		fmt.Fprintln(stderr, "error: empty JavaScript code")
		return 1
	}

	stdinBytes, _ := io.ReadAll(io.LimitReader(stdin, 2*1024*1024))
	stdinStr := string(stdinBytes)
	stdinLines := strings.Split(strings.TrimSuffix(stdinStr, "\n"), "\n")
	if stdinStr == "" {
		stdinLines = nil
	}
	lineIdx := 0

	vm := sobek.New()
	vm.SetMaxCallStackSize(2048)

	// Interrupt JS execution cleanly on context timeout/cancel
	stopCh := make(chan struct{})
	defer close(stopCh)
	go func() {
		select {
		case <-ctx.Done():
			vm.Interrupt("execution timed out")
		case <-stopCh:
		}
	}()

	formatArgs := func(args []sobek.Value) string {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = formatJSValue(vm, a)
		}
		return strings.Join(parts, " ")
	}

	consoleObj := vm.NewObject()
	_ = consoleObj.Set("log", func(call sobek.FunctionCall) sobek.Value {
		fmt.Fprintln(stdout, formatArgs(call.Arguments))
		return sobek.Undefined()
	})
	_ = consoleObj.Set("info", func(call sobek.FunctionCall) sobek.Value {
		fmt.Fprintln(stdout, formatArgs(call.Arguments))
		return sobek.Undefined()
	})
	_ = consoleObj.Set("warn", func(call sobek.FunctionCall) sobek.Value {
		fmt.Fprintln(stderr, formatArgs(call.Arguments))
		return sobek.Undefined()
	})
	_ = consoleObj.Set("error", func(call sobek.FunctionCall) sobek.Value {
		fmt.Fprintln(stderr, formatArgs(call.Arguments))
		return sobek.Undefined()
	})
	_ = vm.Set("console", consoleObj)

	_ = vm.Set("print", func(call sobek.FunctionCall) sobek.Value {
		fmt.Fprintln(stdout, formatArgs(call.Arguments))
		return sobek.Undefined()
	})

	_ = vm.Set("readInput", func(call sobek.FunctionCall) sobek.Value {
		return vm.ToValue(stdinStr)
	})
	_ = vm.Set("readline", func(call sobek.FunctionCall) sobek.Value {
		if lineIdx >= len(stdinLines) {
			return sobek.Null()
		}
		line := strings.TrimSuffix(stdinLines[lineIdx], "\r")
		lineIdx++
		return vm.ToValue(line)
	})

	// Minimal sandboxed process object (no host env, no host fs)
	procObj := vm.NewObject()
	_ = procObj.Set("env", vm.NewObject())
	_ = procObj.Set("argv", []string{"js", "<main>"})
	_ = procObj.Set("exit", func(call sobek.FunctionCall) sobek.Value {
		code := 0
		if len(call.Arguments) > 0 && !sobek.IsUndefined(call.Arguments[0]) {
			code = int(call.Arguments[0].ToInteger())
		}
		panic(vm.ToValue(jsExitError{code: code}))
	})
	stdoutObj := vm.NewObject()
	_ = stdoutObj.Set("write", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) > 0 {
			fmt.Fprint(stdout, call.Arguments[0].String())
		}
		return vm.ToValue(true)
	})
	_ = procObj.Set("stdout", stdoutObj)
	stderrObj := vm.NewObject()
	_ = stderrObj.Set("write", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) > 0 {
			fmt.Fprint(stderr, call.Arguments[0].String())
		}
		return vm.ToValue(true)
	})
	_ = procObj.Set("stderr", stderrObj)
	_ = vm.Set("process", procObj)

	// Sandboxed require() supporting ONLY fs.readFileSync(0 | '/dev/stdin') for stdin
	fsMod := vm.NewObject()
	_ = fsMod.Set("readFileSync", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			panic(vm.NewTypeError("fs.readFileSync requires a path or fd"))
		}
		arg := call.Arguments[0]
		if arg.String() == "0" || arg.String() == "/dev/stdin" {
			return vm.ToValue(stdinStr)
		}
		panic(vm.NewGoError(fmt.Errorf("sandbox error: filesystem access to %q is blocked (only stdin fd 0 is permitted)", arg.String())))
	})
	_ = vm.Set("require", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 {
			panic(vm.NewTypeError("require() expects a module name"))
		}
		modName := call.Arguments[0].String()
		if modName == "fs" || modName == "node:fs" {
			return fsMod
		}
		panic(vm.NewGoError(fmt.Errorf("sandbox error: module %q is not available in sandbox", modName)))
	})

	_, err := vm.RunScript("<main>.js", code)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "execution timed out")
			return 124
		}
		var exErr *sobek.Exception
		if errors.As(err, &exErr) {
			if exported := exErr.Value().Export(); exported != nil {
				if exitErr, ok := exported.(jsExitError); ok {
					return exitErr.code
				}
			}
			fmt.Fprintln(stderr, exErr.String())
			return 1
		}
		var intErr *sobek.InterruptedError
		if errors.As(err, &intErr) {
			fmt.Fprintln(stderr, intErr.String())
			return 124
		}
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	return 0
}

func formatJSValue(vm *sobek.Runtime, v sobek.Value) string {
	if v == nil || sobek.IsUndefined(v) {
		return "undefined"
	}
	if sobek.IsNull(v) {
		return "null"
	}
	exported := v.Export()
	switch val := exported.(type) {
	case string:
		return val
	case int64, float64, bool:
		return v.String()
	default:
		if b, err := json.Marshal(exported); err == nil {
			return string(b)
		}
		return v.String()
	}
}
