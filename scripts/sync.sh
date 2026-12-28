#!/usr/bin/env bash
#
# Keeps this repository in sync with the Go standard library. All Go files except
# text/patches_test.go are generated: a copy of text/template (in text/), text/template/parse (in
# text/parse/) and internal/fmtsort (in text/internal/fmtsort/) from the Go release pinned in
# .go-version, with the import paths rewritten and patches/*.patch applied in order.
#
#   scripts/sync.sh update   Regenerate the tree (after editing .go-version or patches/)
#   scripts/sync.sh check    Fail if the tree differs from what "update" would generate
#
set -euo pipefail

cd "$(dirname "$0")/.."

prefix="heckel.io" # text/template becomes heckel.io/text/template
pinned="go$(cat .go-version)"

# Files and directories that "update" leaves alone and "check" does not compare
own=(.git .github .gitignore .go-version GENERATED_FROM LICENSE README.md go.mod patches patches_test.go scripts)

# Always generate from the pinned release; the go command downloads it if it is not installed
export GOTOOLCHAIN="$pinned"

# copy_package copies the Go files (including tests) of a standard library package to a directory.
# Files are enumerated with "go list", so files added or removed upstream are picked up. GOROOT can
# be read-only (module cache), so the copies do not keep the mode.
copy_package() {
	local pkg="$1" dest="$2" src files
	src="$(go env GOROOT)/src/$pkg"
	files="$(go list -f '{{range .GoFiles}}{{.}} {{end}}{{range .TestGoFiles}}{{.}} {{end}}{{range .XTestGoFiles}}{{.}} {{end}}' "$pkg")"
	mkdir -p "$dest"
	for f in $files; do
		install -m 0644 "$src/$f" "$dest/$f"
	done
	if [ -d "$src/testdata" ]; then
		cp -r --no-preserve=mode "$src/testdata" "$dest/"
	fi
}

# generate writes the generated tree to a directory
generate() {
	local dest="$1" root="$PWD"

	# Copy the packages
	copy_package text/template "$dest/text"
	copy_package text/template/parse "$dest/text/parse"
	copy_package internal/fmtsort "$dest/text/internal/fmtsort"

	# link_test.go needs internal/testenv, which cannot be imported from outside of GOROOT
	rm -f "$dest/text/link_test.go"

	# Rewrite the import paths, and let gofmt re-sort the imports
	find "$dest/text" -name '*.go' -print0 | xargs -0 sed -i \
		-e "s#\"text/template\"#\"$prefix/text/template\"#" \
		-e "s#\"text/template/parse\"#\"$prefix/text/template/parse\"#" \
		-e "s#\"internal/fmtsort\"#\"$prefix/text/template/internal/fmtsort\"#"
	gofmt -w "$dest/text"

	# Apply the patches (no fuzz: a patch that does not apply exactly must be refreshed by hand)
	for p in "$root"/patches/*.patch; do
		echo "Applying $(basename "$p")"
		patch -d "$dest" -p1 -F0 -s --no-backup-if-mismatch < "$p"
	done
}

update() {
	# Remove the generated files, keep our own
	find text -maxdepth 1 -name '*.go' ! -name 'patches_test.go' -delete
	rm -rf text/parse text/testdata text/internal

	generate .
	go env GOVERSION > GENERATED_FROM
	echo "Regenerated from $pinned; review with 'git diff' and run 'go test ./...' in text/."
}

check() {
	local tmp excludes=()

	# Marker check
	if [ "$(cat GENERATED_FROM)" != "$pinned" ]; then
		echo "ERROR: tree was generated from $(cat GENERATED_FROM), but .go-version pins $pinned. Run 'scripts/sync.sh update'." >&2
		exit 1
	fi

	# Content check
	tmp="$(mktemp -d)"
	trap "rm -rf '$tmp'" EXIT
	generate "$tmp" > /dev/null
	for f in "${own[@]}"; do
		excludes+=(-x "$f")
	done
	if ! diff -rq "${excludes[@]}" "$tmp" .; then
		echo "ERROR: tree differs from $pinned + patches (see above). Run 'scripts/sync.sh update'." >&2
		exit 1
	fi
	echo "OK: tree equals $pinned + patches"
}

case "${1:-}" in
update) update ;;
check) check ;;
*)
	echo "Usage: $0 update|check" >&2
	exit 2
	;;
esac
