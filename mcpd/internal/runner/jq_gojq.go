package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/itchyny/gojq"
)

func runJQ(ctx context.Context, filter string, stdin io.Reader, stdout, stderr io.Writer) int {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		fmt.Fprintln(stderr, "error: empty jq filter")
		return 1
	}

	query, err := gojq.Parse(filter)
	if err != nil {
		fmt.Fprintf(stderr, "jq parse error: %v\n", err)
		return 1
	}
	// Pure compute: no WithEnvironLoader, no WithModuleLoader
	compiled, err := gojq.Compile(query)
	if err != nil {
		fmt.Fprintf(stderr, "jq compile error: %v\n", err)
		return 1
	}

	stdinBytes, _ := io.ReadAll(io.LimitReader(stdin, 2*1024*1024))
	trimmed := bytes.TrimSpace(stdinBytes)

	var inputs []any
	if len(trimmed) == 0 {
		// Null input mode (like jq -n) so pure expressions work without stdin
		inputs = []any{nil}
	} else {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		for {
			var v any
			if err := dec.Decode(&v); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				fmt.Fprintf(stderr, "jq stdin JSON error: %v\n", err)
				return 1
			}
			inputs = append(inputs, normalizeJQInput(v))
		}
		if len(inputs) == 0 {
			inputs = []any{nil}
		}
	}

	for _, inp := range inputs {
		iter := compiled.RunWithContext(ctx, inp)
		for {
			v, ok := iter.Next()
			if !ok {
				break
			}
			if err, isErr := v.(error); isErr {
				if ctx.Err() != nil {
					fmt.Fprintln(stderr, "execution timed out")
					return 124
				}
				var haltErr *gojq.HaltError
				if errors.As(err, &haltErr) && haltErr.Value() == nil {
					return haltErr.ExitCode()
				}
				fmt.Fprintf(stderr, "jq runtime error: %v\n", err)
				return 1
			}
			outBytes, err := json.MarshalIndent(v, "", "  ")
			if err != nil {
				fmt.Fprintf(stderr, "jq encode error: %v\n", err)
				return 1
			}
			fmt.Fprintln(stdout, string(outBytes))
		}
	}
	return 0
}

func normalizeJQInput(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i)
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case []any:
		for i := range x {
			x[i] = normalizeJQInput(x[i])
		}
		return x
	case map[string]any:
		for k, val := range x {
			x[k] = normalizeJQInput(val)
		}
		return x
	default:
		return v
	}
}
