package runner

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunCDiagnosticHints(t *testing.T) {
	ctx := context.Background()

	t.Run("VLA hint", func(t *testing.T) {
		code := `#include <stdio.h>
int main() {
    int n;
    scanf("%d", &n);
    int a[n];
    return 0;
}`
		var out, errBuf bytes.Buffer
		ec := runC(ctx, code, nil, 64, strings.NewReader("3\n1 2 3\n"), &out, &errBuf)
		if ec == 0 {
			t.Fatalf("expected VLA to fail in PicoC")
		}
		if !strings.Contains(errBuf.String(), "variable-length arrays") {
			t.Fatalf("expected VLA hint in stderr, got stdout=%q stderr=%q", out.String(), errBuf.String())
		}
	})

	t.Run("long long hint", func(t *testing.T) {
		code := `#include <stdio.h>
int main() {
    long long x = 1;
    printf("%lld\n", x);
    return 0;
}`
		var out, errBuf bytes.Buffer
		ec := runC(ctx, code, nil, 64, strings.NewReader(""), &out, &errBuf)
		if ec == 0 {
			t.Fatalf("expected long long to fail in PicoC")
		}
		if !strings.Contains(errBuf.String(), "'long long'") {
			t.Fatalf("expected long long hint in stderr, got stdout=%q stderr=%q", out.String(), errBuf.String())
		}
	})

	t.Run("typo did you mean", func(t *testing.T) {
		code := `#include <stdio.h>
int main() {
    int max_sum = 42;
    printf("%d\n", maxsum);
    return 0;
}`
		var out, errBuf bytes.Buffer
		ec := runC(ctx, code, nil, 64, strings.NewReader(""), &out, &errBuf)
		if ec == 0 {
			t.Fatalf("expected typo to fail in PicoC")
		}
		if !strings.Contains(errBuf.String(), "Did you mean: 'max_sum'?") {
			t.Fatalf("expected Did you mean hint in stderr, got stdout=%q stderr=%q", out.String(), errBuf.String())
		}
	})
}
