package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"

	"github.com/traefik/yaegi/interp"
	"github.com/traefik/yaegi/stdlib"
)

// allowedGoPackages is a strict allowlist of pure-compute Go standard library packages.
// Intentionally EXCLUDES: os, os/exec, os/signal, os/user, io/fs, io/ioutil, path/filepath,
// net, net/*, syscall, unsafe, plugin, runtime, runtime/debug, log/syslog, embed.
var allowedGoPackages = map[string]bool{
	"bufio":             true,
	"bytes":             true,
	"cmp":               true,
	"container/heap":    true,
	"container/list":    true,
	"container/ring":    true,
	"context":           true,
	"crypto":            true,
	"crypto/hmac":       true,
	"crypto/md5":        true,
	"crypto/sha1":       true,
	"crypto/sha256":     true,
	"crypto/sha512":     true,
	"encoding":          true,
	"encoding/ascii85":  true,
	"encoding/base32":   true,
	"encoding/base64":   true,
	"encoding/binary":   true,
	"encoding/csv":      true,
	"encoding/gob":      true,
	"encoding/hex":      true,
	"encoding/json":     true,
	"encoding/xml":      true,
	"errors":            true,
	"fmt":               true,
	"hash":              true,
	"hash/adler32":      true,
	"hash/crc32":        true,
	"hash/crc64":        true,
	"hash/fnv":          true,
	"html":              true,
	"io":                true,
	"iter":              true,
	"maps":              true,
	"math":              true,
	"math/big":          true,
	"math/bits":         true,
	"math/cmplx":        true,
	"math/rand":         true,
	"math/rand/v2":      true,
	"path":              true,
	"regexp":            true,
	"regexp/syntax":     true,
	"slices":            true,
	"sort":              true,
	"strconv":           true,
	"strings":           true,
	"sync":              true,
	"sync/atomic":       true,
	"text/scanner":      true,
	"text/tabwriter":    true,
	"text/template":     true,
	"time":              true,
	"unicode":           true,
	"unicode/utf16":     true,
	"unicode/utf8":      true,
}

func safeStdlibSymbols() interp.Exports {
	filtered := make(interp.Exports, len(allowedGoPackages))
	for key, syms := range stdlib.Symbols {
		// Yaegi stdlib keys are formatted as "<import-path>/<pkg-name>", e.g. "encoding/json/json" or "fmt/fmt".
		lastSlash := strings.LastIndex(key, "/")
		if lastSlash <= 0 {
			continue
		}
		importPath := key[:lastSlash]
		if allowedGoPackages[importPath] {
			filtered[key] = syms
		}
	}
	return filtered
}

func runGoYaegi(ctx context.Context, code string, stdin io.Reader, stdout, stderr io.Writer) int {
	if strings.TrimSpace(code) == "" {
		fmt.Fprintln(stderr, "error: empty Go code")
		return 1
	}

	i := interp.New(interp.Options{
		GoPath:       "",
		Unrestricted: false,
		Env:          []string{},
		Stdin:        stdin,
		Stdout:       stdout,
		Stderr:       stderr,
	})

	if err := i.Use(safeStdlibSymbols()); err != nil {
		fmt.Fprintf(stderr, "sandbox init error: %v\n", err)
		return 1
	}

	// Provide a safe, read-only Stdin helper package if needed, without exposing os.*
	if err := i.Use(interp.Exports{
		"sandbox/sandbox": map[string]reflect.Value{
			"Stdin": reflect.ValueOf(os.Stdin),
		},
	}); err != nil {
		fmt.Fprintf(stderr, "sandbox helper error: %v\n", err)
		return 1
	}

	if _, err := i.EvalWithContext(ctx, code); err != nil {
		fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	return 0
}
