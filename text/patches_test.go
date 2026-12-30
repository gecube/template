package template

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These tests are ours, not upstream's: they cover the patches in patches/, and are kept across
// "scripts/sync.sh update" runs (which replaces every other Go file).

const (
	testSlowCallCount = 300
	testSlowCallSleep = time.Millisecond
	testSlowTimeout   = 20 * time.Millisecond
	testSlowMaxCalls  = 100

	// A billion node evaluations that write no output; runs for minutes if not interrupted
	testEndlessLoop    = "{{range 1000}}{{range 1000}}{{range 1000}}{{end}}{{end}}{{end}}"
	testEndlessTimeout = 50 * time.Millisecond
	testEndlessMaxWait = 5 * time.Second
)

func TestExecuteContext_DeadlineStopsLoopWithoutOutput(t *testing.T) {
	tmpl := Must(New("t").Parse(testEndlessLoop))
	ctx, cancel := context.WithTimeout(context.Background(), testEndlessTimeout)
	defer cancel()
	start := time.Now()
	err := tmpl.ExecuteContext(ctx, io.Discard, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > testEndlessMaxWait {
		t.Fatalf("expected execution to stop at the deadline, but it took %s", elapsed)
	}
}

func TestExecuteContext_CancelStopsLoop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmpl := Must(New("t").Funcs(FuncMap{"cancel": func() string {
		cancel()
		return ""
	}}).Parse("{{cancel}}" + testEndlessLoop))
	err := tmpl.ExecuteContext(ctx, io.Discard, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestExecuteContext_AlreadyCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out strings.Builder
	err := Must(New("t").Parse("hello")).ExecuteContext(ctx, &out, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected no output, got %q", out.String())
	}
}

func TestExecuteContext_ErrorIsNotWrapped(t *testing.T) {
	tmpl := Must(New("t").Parse(testEndlessLoop))
	ctx, cancel := context.WithTimeout(context.Background(), testEndlessTimeout)
	defer cancel()
	err := tmpl.ExecuteContext(ctx, io.Discard, nil)
	if err != context.DeadlineExceeded {
		t.Fatalf("expected the bare context.DeadlineExceeded, got %T: %v", err, err)
	}
}

func TestExecuteTemplateContext_DeadlineStopsNestedTemplate(t *testing.T) {
	tmpl := Must(New("outer").Parse(`{{define "inner"}}` + testEndlessLoop + `{{end}}{{template "inner"}}`))
	ctx, cancel := context.WithTimeout(context.Background(), testEndlessTimeout)
	defer cancel()
	err := tmpl.ExecuteTemplateContext(ctx, io.Discard, "outer", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestExecuteTemplateContext_UnknownTemplate(t *testing.T) {
	err := Must(New("t").Parse("hello")).ExecuteTemplateContext(context.Background(), io.Discard, "nope", nil)
	if err == nil || !strings.Contains(err.Error(), `no template "nope"`) {
		t.Fatalf("expected a no-template error, got %v", err)
	}
}

func TestExecuteContext_LongPipelineInSingleAction(t *testing.T) {
	// A single action node is one walk step, so the per-node check alone never fires inside it
	calls, slow := newSlowFunc()
	text := "{{0" + strings.Repeat(" | slow", testSlowCallCount) + "}}"
	err := executeSlow(t, text, slow)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v (calls: %d)", err, calls.Load())
	}
	if n := calls.Load(); n >= testSlowMaxCalls {
		t.Fatalf("expected execution to stop early, but slow was called %d times", n)
	}
}

func TestExecuteContext_NestedCallsInSingleAction(t *testing.T) {
	calls, slow := newSlowFunc()
	text := "{{" + strings.Repeat("slow (", testSlowCallCount) + "0" + strings.Repeat(")", testSlowCallCount) + "}}"
	err := executeSlow(t, text, slow)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v (calls: %d)", err, calls.Load())
	}
	if n := calls.Load(); n >= testSlowMaxCalls {
		t.Fatalf("expected execution to stop early, but slow was called %d times", n)
	}
}

func TestExecuteContext_NoDeadlineRunsToCompletion(t *testing.T) {
	calls, slow := newSlowFunc()
	text := "{{0" + strings.Repeat(" | slow", 5) + "}}"
	tmpl := Must(New("t").Funcs(FuncMap{"slow": slow}).Parse(text))
	var out strings.Builder
	if err := tmpl.ExecuteContext(context.Background(), &out, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.String() != "5" || calls.Load() != 5 {
		t.Fatalf("expected output 5 after 5 calls, got %q after %d calls", out.String(), calls.Load())
	}
}

func TestPrintCheck_ErrorStopsExecution(t *testing.T) {
	errUnprintable := errors.New("value is not printable")
	var checked []any
	check := func(values ...any) error {
		checked = append(checked, values...)
		if values[0] == "bad" {
			return errUnprintable
		}
		return nil
	}
	tmpl := Must(New("t").PrintCheck(check).Parse("{{.Good}} {{.Bad}} {{.Never}}"))
	var out strings.Builder
	err := tmpl.Execute(&out, map[string]string{"Good": "good", "Bad": "bad", "Never": "never"})
	if err == nil || !strings.Contains(err.Error(), "can't print") || !strings.Contains(err.Error(), errUnprintable.Error()) {
		t.Fatalf("expected a can't-print error with the check's message, got %v", err)
	}
	if out.String() != "good " {
		t.Fatalf("expected output to stop before the rejected value, got %q", out.String())
	}
	if len(checked) != 2 || checked[0] != "good" || checked[1] != "bad" {
		t.Fatalf("expected the check to see good and bad, got %v", checked)
	}
}

func TestPrintCheck_CyclicValueIsNotPrinted(t *testing.T) {
	// fmt has no cycle detection: printing this map without a check overflows the stack
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	check := func(values ...any) error {
		if _, ok := values[0].(map[string]any); ok {
			return errors.New("maps are not printable")
		}
		return nil
	}
	tmpl := Must(New("t").PrintCheck(check).Parse("{{.}}"))
	if err := tmpl.Execute(io.Discard, cyclic); err == nil {
		t.Fatal("expected an error, got nil")
	}
}

func TestPrintCheck_UnsetPrintsEverything(t *testing.T) {
	var out strings.Builder
	if err := Must(New("t").Parse("{{.}}")).Execute(&out, []int{1, 2}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.String() != "[1 2]" {
		t.Fatalf("expected [1 2], got %q", out.String())
	}
}

func TestCallCheck_SeesNameArgsAndResult(t *testing.T) {
	var log []string
	format := func(args []reflect.Value) (values []any) {
		for _, arg := range args {
			values = append(values, arg.Interface()) // fmt prints a nested reflect.Value as its type
		}
		return values
	}
	before := func(name string, args []reflect.Value) error {
		log = append(log, fmt.Sprintf("before %s %v", name, format(args)))
		return nil
	}
	after := func(name string, args []reflect.Value, result reflect.Value) error {
		log = append(log, fmt.Sprintf("after %s %v = %v", name, format(args), result))
		return nil
	}
	funcs := FuncMap{"add": func(a, b int) int { return a + b }}
	tmpl := Must(New("t").Funcs(funcs).CallCheck(before, after).Parse(`{{add 1 2 | printf "%d"}}`))
	var out strings.Builder
	if err := tmpl.Execute(&out, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	expected := []string{"before add [1 2]", "after add [1 2] = 3", "before printf [%d 3]", "after printf [%d 3] = 3"}
	if out.String() != "3" || !slices.Equal(log, expected) {
		t.Fatalf("expected output 3 and calls %q, got %q and %q", expected, out.String(), log)
	}
}

func TestCallCheck_BeforeErrorPreventsCall(t *testing.T) {
	errRefused := errors.New("refused")
	called := false
	tmpl := Must(New("t").Funcs(FuncMap{"boom": func() string { called = true; return "" }}).
		CallCheck(func(string, []reflect.Value) error { return errRefused }, nil).
		Parse("{{boom}}"))
	err := tmpl.Execute(io.Discard, nil)
	if !errors.Is(err, errRefused) || !strings.Contains(err.Error(), "error calling boom") {
		t.Fatalf("expected an error calling boom that wraps the check's error, got %v", err)
	}
	if called {
		t.Fatal("expected the function not to be called")
	}
}

func TestCallCheck_AfterErrorStopsExecution(t *testing.T) {
	errTooLarge := errors.New("too large")
	after := func(_ string, _ []reflect.Value, result reflect.Value) error {
		if result.Kind() == reflect.String && result.Len() > 3 {
			return errTooLarge
		}
		return nil
	}
	tmpl := Must(New("t").Funcs(FuncMap{"id": func(s string) string { return s }}).
		CallCheck(nil, after).
		Parse(`{{id "ok"}} {{id "long"}} never`))
	var out strings.Builder
	err := tmpl.Execute(&out, nil)
	if !errors.Is(err, errTooLarge) || !strings.Contains(err.Error(), "error calling id") {
		t.Fatalf("expected an error calling id that wraps the check's error, got %v", err)
	}
	if out.String() != "ok " {
		t.Fatalf("expected output to stop before the rejected result, got %q", out.String())
	}
}

func TestCallCheck_AfterIsNotCalledOnError(t *testing.T) {
	errFailed := errors.New("failed")
	after := func(string, []reflect.Value, reflect.Value) error {
		t.Error("expected after not to be called")
		return nil
	}
	tmpl := Must(New("t").Funcs(FuncMap{"fail": func() (string, error) { return "", errFailed }}).
		CallCheck(nil, after).
		Parse("{{fail}}"))
	if err := tmpl.Execute(io.Discard, nil); !errors.Is(err, errFailed) {
		t.Fatalf("expected the function's error, got %v", err)
	}
}

func TestCallCheck_BuiltinResultIsUnwrapped(t *testing.T) {
	// The builtins index and slice return a reflect.Value; the check must see the value inside
	var kind reflect.Kind
	after := func(_ string, _ []reflect.Value, result reflect.Value) error {
		kind = result.Kind()
		return nil
	}
	tmpl := Must(New("t").CallCheck(nil, after).Parse("{{index . 0}}"))
	if err := tmpl.Execute(io.Discard, []string{"a"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if kind != reflect.String {
		t.Fatalf("expected a string result, got %s", kind)
	}
}

type testMethodData struct{}

func (testMethodData) Hello() string { return "hello" }

func (testMethodData) Repeat(s string, n int) string { return strings.Repeat(s, n) }

func TestCallCheck_MethodHasDotAndReceiver(t *testing.T) {
	var log []string
	before := func(name string, args []reflect.Value) error {
		if _, ok := args[0].Interface().(testMethodData); !ok {
			t.Errorf("expected the receiver as the first argument, got %s", args[0].Type())
		}
		log = append(log, fmt.Sprintf("before %s %d", name, len(args)))
		return nil
	}
	after := func(name string, args []reflect.Value, result reflect.Value) error {
		log = append(log, fmt.Sprintf("after %s %d = %v", name, len(args), result))
		return nil
	}
	var out strings.Builder
	tmpl := Must(New("t").CallCheck(before, after).Parse(`{{.Hello}} {{.Repeat "a" 3}}`))
	if err := tmpl.Execute(&out, testMethodData{}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	expected := []string{"before .Hello 1", "after .Hello 1 = hello", "before .Repeat 3", "after .Repeat 3 = aaa"}
	if out.String() != "hello aaa" || !slices.Equal(log, expected) {
		t.Fatalf("expected output hello aaa and calls %q, got %q and %q", expected, out.String(), log)
	}
}

func TestCallCheck_BeforeErrorPreventsMethodCall(t *testing.T) {
	errRefused := errors.New("refused")
	refuse := func(string, []reflect.Value) error { return errRefused }
	var out strings.Builder
	err := Must(New("t").CallCheck(refuse, nil).Parse("{{.Hello}}")).Execute(&out, testMethodData{})
	if !errors.Is(err, errRefused) || !strings.Contains(err.Error(), "error calling Hello") {
		t.Fatalf("expected an error calling Hello that wraps the check's error, got %v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("expected no output, got %q", out.String())
	}
}

func TestEq_NonComparableErrorHasTypesOnly(t *testing.T) {
	tests := []struct {
		name string
		text string
	}{
		{"different kinds", "{{eq .Map .Slice}}"},
		{"same non-comparable type", "{{eq .Map .Map}}"},
	}
	data := map[string]any{
		"Map":   map[string]any{"key": "operand-value"},
		"Slice": []any{"operand-value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Must(New("t").Parse(tt.text)).Execute(io.Discard, data)
			if err == nil || !strings.Contains(err.Error(), "non-comparable type") {
				t.Fatalf("expected a non-comparable error, got %v", err)
			}
			if strings.Contains(err.Error(), "operand-value") {
				t.Fatalf("expected the error to name types only, got %v", err)
			}
		})
	}
}

func TestEq_CyclicOperandDoesNotOverflowStack(t *testing.T) {
	// Formatting a cyclic operand into the error recurses until the runtime aborts the process
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	err := Must(New("t").Parse("{{eq . .}}")).Execute(io.Discard, cyclic)
	if err == nil || !strings.Contains(err.Error(), "non-comparable type") {
		t.Fatalf("expected a non-comparable error, got %v", err)
	}
}

func newSlowFunc() (*atomic.Int64, func(int) int) {
	calls := new(atomic.Int64)
	slow := func(x int) int {
		calls.Add(1)
		time.Sleep(testSlowCallSleep)
		return x + 1
	}
	return calls, slow
}

func executeSlow(t *testing.T, text string, slow func(int) int) error {
	t.Helper()
	tmpl := Must(New("t").Funcs(FuncMap{"slow": slow}).Parse(text))
	ctx, cancel := context.WithTimeout(context.Background(), testSlowTimeout)
	defer cancel()
	return tmpl.ExecuteContext(ctx, io.Discard, nil)
}

func TestExecuteContext_CancelBeforeNextCall(t *testing.T) {
	for _, body := range []string{"{{stop}}", "{{stop}}{{next}}", "{{stop | next}}", "{{next (stop)}}"} {
		t.Run(body, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tmpl := Must(New("t").Funcs(FuncMap{
				"stop": func() string { cancel(); return "" },
				"next": func(...string) string { t.Error("called next after cancellation"); return "" },
			}).Parse(body))
			if err := tmpl.ExecuteContext(ctx, io.Discard, nil); err != context.Canceled {
				t.Fatalf("got %v, want context.Canceled", err)
			}
		})
	}
}

func TestExecuteContext_CancelInCallCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tmpl := Must(New("t").Funcs(FuncMap{"next": func() string { t.Error("called next after cancellation"); return "" }}).
		CallCheck(func(string, []reflect.Value) error { cancel(); return nil }, nil).Parse("{{next}}"))
	if err := tmpl.ExecuteContext(ctx, io.Discard, nil); err != context.Canceled {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}
