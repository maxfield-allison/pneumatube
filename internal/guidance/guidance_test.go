package guidance_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/maxfield-allison/pneumatube/internal/guidance"
)

// declaredErrorTypes returns the value of every constant named ErrType... or errType... in the
// non-test files of the package in dir.
func declaredErrorTypes(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, ident := range spec.Names {
				if !strings.HasPrefix(ident.Name, "ErrType") && !strings.HasPrefix(ident.Name, "errType") {
					continue
				}
				lit, ok := spec.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("%s.%s is not a string literal; the completeness check cannot read it", dir, ident.Name)
				}
				value, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				types = append(types, value)
			}
			return true
		})
	}
	return types
}

func TestEveryErrorTypeTheServerAndRunnerDeclareHasARetryAnswer(t *testing.T) {
	var types []string
	for _, dir := range []string{"../runner", "../server"} {
		types = append(types, declaredErrorTypes(t, dir)...)
	}
	if len(types) < 15 {
		t.Fatalf("found only %v; the scan of the declarations is not reading them", types)
	}

	for _, errType := range types {
		if !guidance.KnownType(errType) {
			t.Errorf("error type %q is declared but has no entry in the retry table in guidance.go", errType)
		}
	}
}

func TestEveryKindHasARetryAnswer(t *testing.T) {
	kinds := []guidance.Kind{guidance.KindUnavailable, guidance.KindTimeout, guidance.KindTooLarge, guidance.KindRejected,
		guidance.KindUnauthorized, guidance.KindToolError, guidance.KindRefused}

	for _, kind := range kinds {
		if got := guidance.ForKind(kind); got != guidance.RetryNow && got != guidance.RetryLater && got != guidance.RetryNo {
			t.Errorf("ForKind(%q) = %q, want now, later or no", kind, got)
		}
		if info := guidance.OfKind(kind); info.Kind != kind || info.Retry != guidance.ForKind(kind) {
			t.Errorf("OfKind(%q) = %+v, want the kind and its answer", kind, info)
		}
	}
}

func TestRetryAnswers(t *testing.T) {
	tests := []struct {
		name string
		got  guidance.Retry
		want guidance.Retry
	}{
		{"an unreachable upstream can come back", guidance.ForKind(guidance.KindUnavailable), guidance.RetryLater},
		{"a slow upstream call can be answered later", guidance.ForKind(guidance.KindTimeout), guidance.RetryLater},
		{"a too large response stays too large", guidance.ForKind(guidance.KindTooLarge), guidance.RetryNo},
		{"a rejected request stays rejected", guidance.ForKind(guidance.KindRejected), guidance.RetryNo},
		{"a refused credential stays refused", guidance.ForKind(guidance.KindUnauthorized), guidance.RetryNo},
		{"a tool error repeats", guidance.ForKind(guidance.KindToolError), guidance.RetryNo},
		{"a local refusal repeats", guidance.ForKind(guidance.KindRefused), guidance.RetryNo},
		{"an unknown kind is not worth repeating", guidance.ForKind("made_up"), guidance.RetryNo},
		{"a busy server frees a slot", guidance.ForType("busy"), guidance.RetryLater},
		{"a stopping server does not come back", guidance.ForType("shutting_down"), guidance.RetryNo},
		{"a script that outran its wall time does it again", guidance.ForType("timeout"), guidance.RetryNo},
		{"a runner that did not start may start next time", guidance.ForType("runner_died"), guidance.RetryLater},
		{"a script's own error repeats", guidance.ForType("TypeError"), guidance.RetryNo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Errorf("got %q, want %q", tt.got, tt.want)
			}
		})
	}
}

func TestWrapKeepsTheTextAndTheCauseAndCarriesTheInfo(t *testing.T) {
	cause := errors.New("echo: the upstream is unavailable")
	info := guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 250}

	err := fmt.Errorf("while calling: %w", guidance.Wrap(cause, info))

	got, ok := guidance.Of(err)
	if !ok || got != info {
		t.Fatalf("Of = %+v, %v, want %+v", got, ok, info)
	}
	if !errors.Is(err, cause) {
		t.Error("the wrapped error lost its cause")
	}
	if want := "while calling: echo: the upstream is unavailable"; err.Error() != want {
		t.Errorf("text = %q, want %q", err.Error(), want)
	}
}

func TestWrapWithNothingToSayLeavesTheErrorAlone(t *testing.T) {
	cause := errors.New("canceled")

	err := guidance.Wrap(cause, guidance.Info{})

	if err != cause { //nolint:errorlint // identity is the point: no wrapper is added
		t.Errorf("Wrap with a zero Info returned %v, want the same error", err)
	}
	if _, ok := guidance.Of(cause); ok {
		t.Error("Of found guidance on an error that has none")
	}
	if guidance.Wrap(nil, guidance.OfKind(guidance.KindTimeout)) != nil {
		t.Error("Wrap(nil) must stay nil")
	}
}

func TestWithWaitSetsTheWaitOnlyOnAFailureAPauseCures(t *testing.T) {
	own := guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryLater, RetryAfterMS: 90}
	tests := []struct {
		name string
		info guidance.Info
		wait time.Duration
		want int64
	}{
		{"an unreachable upstream", guidance.OfKind(guidance.KindUnavailable), 5 * time.Second, 5000},
		{"an upstream that timed out", guidance.OfKind(guidance.KindTimeout), 2500 * time.Millisecond, 2500},
		{"a wait it already has", own, 5 * time.Second, 90},
		{"a refused credential", guidance.OfKind(guidance.KindUnauthorized), 5 * time.Second, 0},
		{"a tool error", guidance.OfKind(guidance.KindToolError), 5 * time.Second, 0},
		{"a too large response", guidance.OfKind(guidance.KindTooLarge), 5 * time.Second, 0},
		{"a refused call", guidance.OfKind(guidance.KindRefused), 5 * time.Second, 0},
		{"a failure that says retry no", guidance.Info{Kind: guidance.KindUnavailable, Retry: guidance.RetryNo}, 5 * time.Second, 0},
		{"no guidance", guidance.Info{}, 5 * time.Second, 0},
		{"no wait", guidance.OfKind(guidance.KindUnavailable), 0, 0},
		{"a wait under a millisecond", guidance.OfKind(guidance.KindUnavailable), 900 * time.Microsecond, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.info.WithWait(tt.wait)

			if got.RetryAfterMS != tt.want || got.Kind != tt.info.Kind || got.Retry != tt.info.Retry {
				t.Errorf("WithWait(%s) = %+v, want retry_after_ms %d and the same kind and retry as %+v", tt.wait, got, tt.want, tt.info)
			}
		})
	}
}

func TestNoErrorTypeIsDeclaredTwice(t *testing.T) {
	types := append(declaredErrorTypes(t, "../runner"), declaredErrorTypes(t, "../server")...)
	slices.Sort(types)

	if unique := slices.Compact(slices.Clone(types)); len(unique) != len(types) {
		t.Errorf("an error type is declared twice in %v, so one name means two failures", types)
	}
}
