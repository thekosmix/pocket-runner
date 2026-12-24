package runner

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing/fstest"
)

//go:embed assets/picoc.wasm
var picocWasmBytes []byte

var (
	reCMainFunc       = regexp.MustCompile(`\bmain\s*\(`)
	rePicoCUndefIdent = regexp.MustCompile(`main\.c:(\d+):\d+\s+VariableGet Ident:\s+'([^']+)'\s+is undefined`)
	rePicoCLineErr    = regexp.MustCompile(`main\.c:(\d+):\d+\s+(.+)`)
	reCIdent          = regexp.MustCompile(`\b[A-Za-z_][A-Za-z0-9_]*\b`)
	reCLongLong       = regexp.MustCompile(`\blong\s+long\b`)
	reCCppHeader      = regexp.MustCompile(`#\s*include\s*<\s*(?:iostream|vector|algorithm|map|set|string|queue|stack|bits/stdc\+\+\.h)\s*>`)
)

var cKeywords = map[string]bool{
	"auto": true, "break": true, "case": true, "char": true, "const": true, "continue": true,
	"default": true, "do": true, "double": true, "else": true, "enum": true, "extern": true,
	"float": true, "for": true, "goto": true, "if": true, "int": true, "long": true,
	"register": true, "return": true, "short": true, "signed": true, "sizeof": true, "static": true,
	"struct": true, "switch": true, "typedef": true, "union": true, "unsigned": true, "void": true,
	"volatile": true, "while": true, "include": true, "define": true, "stdio": true, "stdlib": true,
	"string": true, "math": true, "limits": true, "stdint": true, "stdbool": true, "ctype": true,
	"printf": true, "scanf": true, "malloc": true, "calloc": true, "realloc": true, "free": true,
	"main": true, "NULL": true, "INT_MIN": true, "INT_MAX": true, "true": true, "false": true, "bool": true,
}

func runC(ctx context.Context, code string, userArgs []string, maxMemMB int, stdin io.Reader, stdout, stderr io.Writer) int {
	if strings.TrimSpace(code) == "" {
		fmt.Fprintln(stderr, "error: empty C code")
		return 1
	}

	// Ensure trailing newline for PicoC's lexer
	src := code
	if !strings.HasSuffix(src, "\n") {
		src += "\n"
	}

	// Ephemeral read-only in-memory FS containing ONLY main.c (zero host filesystem access!)
	memFS := fstest.MapFS{
		"main.c": &fstest.MapFile{
			Data: []byte(src),
			Mode: 0o444,
		},
	}

	args := []string{"picoc"}
	if !reCMainFunc.MatchString(src) {
		// Script mode: allows quick top-level C snippets without int main()
		args = append(args, "-s")
	}
	args = append(args, "main.c")
	if len(userArgs) > 0 {
		args = append(args, "-")
		args = append(args, userArgs...)
	}

	var outBuf, errBuf bytes.Buffer
	exitCode := runWasmBytesWithFS(
		ctx,
		picocWasmBytes,
		args,
		nil,
		memFS,
		maxMemMB,
		"",
		stdin,
		io.MultiWriter(stdout, &outBuf),
		io.MultiWriter(stderr, &errBuf),
	)
	if exitCode != 0 {
		if hint := picoCDiagnosticHint(src, outBuf.String()+"\n"+errBuf.String()); hint != "" {
			fmt.Fprintln(stderr, hint)
		}
	}
	return exitCode
}

func picoCDiagnosticHint(src, combinedOut string) string {
	srcLines := strings.Split(src, "\n")
	getContextLines := func(lineNo int) string {
		var parts []string
		// PicoC line numbers can be off by 1 depending on preprocessor/headers
		for _, idx := range []int{lineNo - 2, lineNo - 1, lineNo} {
			if idx >= 0 && idx < len(srcLines) {
				parts = append(parts, srcLines[idx])
			}
		}
		// Also include the echoed error lines from PicoC itself
		parts = append(parts, combinedOut)
		return strings.Join(parts, "\n")
	}

	var hints []string

	if m := rePicoCUndefIdent.FindStringSubmatch(combinedOut); len(m) == 3 {
		lineNo, _ := strconv.Atoi(m[1])
		ident := m[2]
		ctxText := getContextLines(lineNo)
		reVLA := regexp.MustCompile(`\b(?:int|long|short|char|float|double|unsigned|signed|int64_t|int32_t)\s+[A-Za-z_]\w*\s*\[\s*` + regexp.QuoteMeta(ident) + `(?:\s*[+\-*/]\s*\w+)?\s*\]`)
		if reVLA.MatchString(ctxText) {
			hints = append(hints, fmt.Sprintf(
				"Hint: PicoC does not support C99 variable-length arrays (like 'a[%s]'). Use a fixed-size array (e.g. int a[100005];) or malloc(), or switch to language \"py\" (Python 3).",
				ident,
			))
		} else if suggestion := closestCIdentifier(src, ident); suggestion != "" {
			hints = append(hints, fmt.Sprintf("Did you mean: '%s'?", suggestion))
		}
	}

	if m := rePicoCLineErr.FindStringSubmatch(combinedOut); len(m) == 3 {
		lineNo, _ := strconv.Atoi(m[1])
		ctxText := getContextLines(lineNo)
		if reCLongLong.MatchString(ctxText) && (strings.Contains(m[2], "identifier expected") || strings.Contains(m[2], "can't define") || strings.Contains(m[2], "expected")) {
			hints = append(hints, "Hint: PicoC does not support 'long long' (64-bit int). Use 'double' or switch to language \"py\" (Python 3) for arbitrary-precision integers.")
		}
	}

	if reCCppHeader.MatchString(src) || strings.Contains(combinedOut, "cannot find include file") {
		hints = append(hints, "Hint: The C runner uses PicoC (C89 only, not C++). Use standard C headers (<stdio.h>, <stdlib.h>, <string.h>, <math.h>, <limits.h>) or switch to language \"py\" (Python 3) or \"js\".")
	}

	return strings.Join(hints, "\n")
}

func closestCIdentifier(src, target string) string {
	counts := map[string]int{}
	for _, tok := range reCIdent.FindAllString(src, -1) {
		if tok == target || cKeywords[tok] || len(tok) < 2 {
			continue
		}
		counts[tok]++
	}
	if len(counts) == 0 {
		return ""
	}
	candidates := make([]string, 0, len(counts))
	for k := range counts {
		candidates = append(candidates, k)
	}
	sort.Strings(candidates)

	norm := func(s string) string {
		return strings.ToLower(strings.ReplaceAll(s, "_", ""))
	}
	targetNorm := norm(target)

	best := ""
	bestScore := 999
	for _, cand := range candidates {
		if norm(cand) == targetNorm {
			return cand
		}
		if len(target) < 4 || len(cand) < 4 {
			continue
		}
		d := levenshtein(strings.ToLower(target), strings.ToLower(cand))
		maxAllowed := 2
		if len(target) <= 4 {
			maxAllowed = 1
		}
		if d <= maxAllowed && d < bestScore {
			bestScore = d
			best = cand
		}
	}
	return best
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		curr[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 0
			if ra[i-1] != rb[j-1] {
				cost = 1
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[len(rb)]
}
