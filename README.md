# template

A copy of Go's [`text/template`](https://pkg.go.dev/text/template) with a few small patches that
let a caller stop a running template and keep it from crashing the process. It is a drop-in
replacement: change the import path, and everything else stays the same.

```go
import "heckel.io/text/template" // instead of "text/template"
```

It was written for [ntfy](https://github.com/binwiederhier/ntfy), which renders templates that its
users write, and lived in the ntfy repository until it was moved here so that other projects can
depend on it (see [ntfy#2332](https://github.com/binwiederhier/ntfy/issues/2332)).

## Why

`text/template` cannot be interrupted. `Execute` runs until the template is done, and the loop that
walks the template is unexported, so nothing outside the package can stop it. This template needs
no input, writes no output, and evaluates a billion nodes:

```
{{range 1000}}{{range 1000}}{{range 1000}}{{end}}{{end}}{{end}}
```

Closing the output writer does not help (there is no output), and checking a context inside your
own template functions does not help either (there are no function calls). The Go team considers
this out of scope, because `text/template` assumes that template authors are trusted
([golang/go#80380](https://github.com/golang/go/issues/80380)). If your templates come from users,
tenants or third-party charts, the only fix is to patch the executor.

## The patches

The patches live in [`patches/`](patches/) and are applied in order on top of the unmodified
standard library sources. Together they are about 330 lines.

| Patch | What it adds |
|-------|--------------|
| [`0001-exec-context`](patches/0001-exec-context.patch) | `ExecuteContext` and `ExecuteTemplateContext`. Execution stops with `ctx.Err()` when the context is canceled or its deadline passes. |
| [`0002-print-check`](patches/0002-print-check.patch) | `PrintCheck`, a hook that sees every value before an action prints it and can reject it. |
| [`0003-eq-no-value-format`](patches/0003-eq-no-value-format.patch) | `eq` names only the operand types in its "non-comparable" errors, never the values. |
| [`0004-call-check`](patches/0004-call-check.patch) | `CallCheck`, hooks that see every function and method call before and after it runs and can reject it. |
| [`0005-sync-cancel`](patches/0005-sync-cancel.patch) | Check the context’s done channel directly so cancellation takes effect before the next call. |

### ExecuteContext

```go
ctx, cancel := context.WithTimeout(context.Background(), time.Second)
defer cancel()
err := tmpl.ExecuteContext(ctx, w, data)
if errors.Is(err, context.DeadlineExceeded) {
	// The template took too long
}
```

The context is checked for every node the executor walks, and before every function or method
call, so loops without output, long pipelines and deeply nested calls inside a single action are
all stopped. The executor polls `ctx.Done()` directly and skips the poll when that channel is nil. The error is the bare `ctx.Err()`, not
wrapped in an `ExecError`. Output that was written before the context was done stays written.

### PrintCheck

```go
tmpl := template.New("t").PrintCheck(func(values ...any) error {
	// Return an error to stop execution instead of printing the values
	return nil
})
```

The executor prints the result of an action such as `{{.}}` with `fmt`. `fmt` has no cycle
detection and expands shared values in full, so printing a value that contains itself overflows the
stack (a fatal error that `recover` cannot catch), and printing nested shared lists can allocate
without bound. `PrintCheck` is called at the one place all action output goes through.

### eq

Upstream formats both operands into the error when `eq` is called with values that cannot be
compared. With a cyclic operand that is the same fatal stack overflow as above. The patched errors
read `non-comparable types: T1 and T2` and `non-comparable type: T`.

### CallCheck

```go
tmpl := template.New("t").CallCheck(
	func(name string, args []reflect.Value) error {
		// Return an error to stop execution instead of calling the function
		return nil
	},
	func(name string, args []reflect.Value, result reflect.Value) error {
		// Return an error to stop execution instead of using the result
		return nil
	},
)
```

A context stops a template between calls, not inside one, and a single call can allocate without
bound. The first hook can refuse such a call by its arguments, before anything is allocated. The
second one sees the result, so a caller can add up what a template has built so far. Both are called
for builtins too, except `and` and `or`. Methods of the data are named with a leading dot (`.Get`),
and their receiver is the first argument. Either hook can be `nil`.

## What this does not do

- A template that is blocked inside one function call is not interrupted until that call returns.
  Functions that can run long need their own limits.
- It does not limit memory on its own. A function that builds a huge value (repeating a string,
  growing a list) can still exhaust memory before any deadline; that has to be fixed in the function
  map, or refused in a `CallCheck` hook.
- It does not include `html/template`.

## Versions

The copy is generated from the Go release named in [`GENERATED_FROM`](GENERATED_FROM). It includes
`text/template/parse`, so the executor and the parser always come from the same Go release, no
matter which Go the importing program is built with. Code that inspects a parsed template must
import `heckel.io/text/template/parse` instead of `text/template/parse`.

| Tag           | Generated from |
|---------------|----------------|
| `text/v0.1.0` | Go 1.27.5      |

The module lives in the [`text/`](text/) directory of this repository, so its tags carry a `text/`
prefix; `go get heckel.io/text/template@v0.1.0` resolves them (this needs Go 1.25 or newer). The
module is v0: the API is that of `text/template` plus the patches above, and the additions may
still change. It supports the current and the previous Go release, like Go itself.

## Syncing with Go

Every Go file except `text/patches_test.go` is generated; do not edit them by hand. To move to a
new Go release:

```
echo 1.27.6 > .go-version   # The Go release to copy from
scripts/sync.sh update      # Copy from GOROOT, rewrite import paths, apply patches/
(cd text && go test ./...)
```

`scripts/sync.sh update` copies `text/template` (to `text/`), `text/template/parse` (to
`text/parse/`) and `internal/fmtsort` (to `text/internal/fmtsort/`), including upstream's tests,
from the pinned release, which the `go` command downloads if needed.
It then prefixes the three import paths with `heckel.io/`, runs `gofmt`, and applies the patches
without fuzz. If a patch no longer applies, fix it up by hand and regenerate it with `diff -u`.
Upstream's `link_test.go` is left out, because it needs a package that is internal to Go.

`scripts/sync.sh check` regenerates the tree in a temporary directory and fails if it differs from
what is committed. CI runs it on every change, next to upstream's tests and the tests for the
patches (`text/patches_test.go`) on both supported Go releases.

To change a patch or add one: edit the generated file, run the tests, write the difference to
`patches/` as the next numbered patch, and run `scripts/sync.sh update` to confirm the series
reproduces your tree.

## License

The code is copyright The Go Authors and licensed under the [BSD 3-Clause license](LICENSE), like
Go itself. The patches are by [Philipp C. Heckel](https://heckel.io) and contributors, under the
same license.
