#!/bin/sh
# Tests third-party-licenses.sh: it must collect a licence for every module linked into the
# sidecar binary plus Go's own, and fail for a linked module without a licence file.
# Run from anywhere: sh backend/scripts/third-party-licenses-test.sh (make third-party-licenses-test).
set -eu

here=$(cd "$(dirname "$0")" && pwd)
backend=$(cd "$here/.." && pwd)
gen=$here/third-party-licenses.sh
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

fail() {
	echo "FAIL: $*" >&2
	exit 1
}

# 1. The sidecar binary: every dep has a licence file and an index line, Go's licence is there.
go build -C "$backend" -trimpath -o "$tmp/ocis-agent" ./cmd/ocis-agent
sh "$gen" "$tmp/ocis-agent" "$tmp/out" "$backend" >/dev/null || fail "the generator failed on the sidecar binary"
index=$tmp/out/INDEX.txt
test -f "$index" || fail "no INDEX.txt"
deps=$(go version -m "$tmp/ocis-agent" | awk -F'\t' '$2 == "dep" { print $3 " " $4 }')
test -n "$deps" || fail "the sidecar binary lists no dependencies"
echo "$deps" | while read -r mod ver; do
	ls "$tmp/out/$mod" 2>/dev/null | grep -Eiq '^(licen[cs]e|copying)' || fail "no licence file for $mod"
	awk -F'\t' -v m="$mod" -v v="$ver" '$1 == m && $2 == v { found = 1 } END { exit !found }' "$index" ||
		fail "INDEX.txt has no line for $mod $ver"
done
# the toolchain of the module directory, which is the one that built the binary
cmp -s "$tmp/out/go/LICENSE" "$(go -C "$backend" env GOROOT)/LICENSE" || fail "Go's own LICENSE is missing or differs"
# one file per tab-separated field, so file names with spaces stay unambiguous
awk -F'\t' -v v="$(go -C "$backend" env GOVERSION)" '$1 == "std" && $2 == v && $3 == "go/LICENSE" && $4 == "go/PATENTS" { found = 1 } END { exit !found }' "$index" ||
	fail "INDEX.txt has no tab-separated line for the standard library"
if grep -q '^golang.org/x/sys	' "$index"; then
	awk -F'\t' '$1 == "golang.org/x/sys" && $3 == "golang.org/x/sys/LICENSE" && $4 == "golang.org/x/sys/PATENTS" { found = 1 } END { exit !found }' "$index" ||
		fail "INDEX.txt does not list golang.org/x/sys's files in separate fields"
fi
if grep -q '^golang.org/x/' "$index"; then
	for d in "$tmp"/out/golang.org/x/*; do
		test -f "$d/PATENTS" || fail "no PATENTS for golang.org/x/$(basename "$d")"
	done
fi
# the AUTHORS and CONTRIBUTORS files that BSD-style licences name as the holders, not source files
for f in github.com/oklog/ulid/v2/AUTHORS.md github.com/google/uuid/CONTRIBUTORS modernc.org/sqlite/AUTHORS modernc.org/sqlite/CONTRIBUTORS; do
	grep -q "^${f%/*}	" "$index" || continue
	test -f "$tmp/out/$f" || fail "$f was not copied"
done
for f in modernc.org/sqlite/authorizer.go modernc.org/sqlite/CONTRIBUTING.md; do
	test ! -e "$tmp/out/$f" || fail "$f was copied"
done
if grep -q '^github.com/owncloud/ocis-agent' "$index"; then fail "INDEX.txt lists the main module"; fi
sh "$gen" "$tmp/ocis-agent" "$tmp/out" "$backend" >/dev/null 2>&1 && fail "the generator overwrote a non-empty output directory"

# A go command whose toolchain differs from the binary's is refused (Go's LICENSE would be another one's).
mkdir -p "$tmp/fakego"
realgo=$(command -v go)
cat >"$tmp/fakego/go" <<EOF_GO
#!/bin/sh
case " \$* " in
*" env GOVERSION "*) echo go0.0.1 ;;
*) exec "$realgo" "\$@" ;;
esac
EOF_GO
chmod +x "$tmp/fakego/go"
if PATH="$tmp/fakego:$PATH" sh "$gen" "$tmp/ocis-agent" "$tmp/toolchain-out" "$backend" >/dev/null 2>"$tmp/err"; then
	fail "the generator accepted a go command of another toolchain"
fi
grep -q 'toolchain' "$tmp/err" || fail "the toolchain error does not say so: $(cat "$tmp/err")"

# 2. A linked module without a licence file fails the run and is named.
mkdir -p "$tmp/fake/nolicense" "$tmp/fake/main"
printf 'module example.com/nolicense\n\ngo 1.22\n' >"$tmp/fake/nolicense/go.mod"
printf 'package nolicense\n\nfunc X() int { return 1 }\n' >"$tmp/fake/nolicense/x.go"
# source files with licence-like names are not licences
printf 'package nolicense\n' >"$tmp/fake/nolicense/license.go"
printf 'package nolicense\n' >"$tmp/fake/nolicense/notice_test.go"
printf 'package nolicense\n' >"$tmp/fake/nolicense/authors.go"
echo "The Fake Authors" >"$tmp/fake/nolicense/AUTHORS.md"
printf 'module example.com/main\n\ngo 1.22\n\nrequire example.com/nolicense v1.0.0\n\nreplace example.com/nolicense => %s\n' \
	"$tmp/fake/nolicense" >"$tmp/fake/main/go.mod"
printf 'package main\n\nimport "example.com/nolicense"\n\nfunc main() { println(nolicense.X()) }\n' >"$tmp/fake/main/main.go"
build_fake() {
	GOWORK=off GOPROXY=off GOFLAGS=-mod=mod go build -C "$tmp/fake/main" -o "$tmp/fake/bin" .
}
build_fake
if sh "$gen" "$tmp/fake/bin" "$tmp/fake-out" "$tmp/fake/main" >/dev/null 2>"$tmp/err"; then
	fail "the generator accepted a module without a licence file"
fi
grep -q 'example.com/nolicense' "$tmp/err" || fail "the error does not name the module: $(cat "$tmp/err")"

# 3. The same module with a licence (and a NOTICE) is collected from its replacement directory.
echo "fake licence" >"$tmp/fake/nolicense/LICENSE"
echo "fake notice" >"$tmp/fake/nolicense/NOTICE"
build_fake
rm -rf "$tmp/fake-out"
echo "suffixed licence" >"$tmp/fake/nolicense/LICENSE-3RD-PARTY.md"
echo "Someone" >"$tmp/fake/nolicense/CONTRIBUTORS"
sh "$gen" "$tmp/fake/bin" "$tmp/fake-out" "$tmp/fake/main" >/dev/null || fail "the generator failed for a module with a licence"
for f in LICENSE NOTICE LICENSE-3RD-PARTY.md AUTHORS.md CONTRIBUTORS; do
	test -f "$tmp/fake-out/example.com/nolicense/$f" || fail "the replacement's $f was not copied"
done
# relative paths are relative to the current directory, not to the module directory
(cd "$tmp/fake" && sh "$gen" bin rel-paths-out main >/dev/null) || fail "the generator failed for relative paths"
test -f "$tmp/fake/rel-paths-out/example.com/nolicense/LICENSE" || fail "relative paths: no LICENSE"
for f in license.go notice_test.go authors.go; do
	test ! -e "$tmp/fake-out/example.com/nolicense/$f" || fail "the source file $f was copied as a licence"
done

# A relative directory replacement is refused (it is relative to a directory the binary does not record).
mkdir -p "$tmp/fake/relmain"
printf 'module example.com/relmain\n\ngo 1.22\n\nrequire example.com/nolicense v1.0.0\n\nreplace example.com/nolicense => ../nolicense\n' >"$tmp/fake/relmain/go.mod"
cp "$tmp/fake/main/main.go" "$tmp/fake/relmain/main.go"
GOWORK=off GOPROXY=off GOFLAGS=-mod=mod go build -C "$tmp/fake/relmain" -o "$tmp/fake/relbin" .
if sh "$gen" "$tmp/fake/relbin" "$tmp/rel-out" "$tmp/fake/relmain" >/dev/null 2>"$tmp/err"; then
	fail "the generator accepted a relative replacement"
fi
grep -q 'relative path' "$tmp/err" || fail "the error does not name the relative replacement: $(cat "$tmp/err")"

# 4. A module from the module cache whose path has upper-case letters (escaped as '!' plus the
# lower-case letter in the cache), served by a file proxy into a temporary module cache.
proxy=$tmp/proxy/example.com/!upper/@v
mkdir -p "$proxy" "$tmp/zip/example.com/Upper@v1.0.0" "$tmp/fake/upper"
printf 'module example.com/Upper\n\ngo 1.22\n' >"$proxy/v1.0.0.mod"
printf '{"Version":"v1.0.0"}\n' >"$proxy/v1.0.0.info"
cp "$proxy/v1.0.0.mod" "$tmp/zip/example.com/Upper@v1.0.0/go.mod"
printf 'package upper\n\nfunc X() int { return 2 }\n' >"$tmp/zip/example.com/Upper@v1.0.0/x.go"
echo "upper licence" >"$tmp/zip/example.com/Upper@v1.0.0/COPYING"
(cd "$tmp/zip" && zip -qrD "$proxy/v1.0.0.zip" .)
printf 'module example.com/upmain\n\ngo 1.22\n\nrequire example.com/Upper v1.0.0\n' >"$tmp/fake/upper/go.mod"
printf 'package main\n\nimport "example.com/Upper"\n\nfunc main() { println(upper.X()) }\n' >"$tmp/fake/upper/main.go"
export GOMODCACHE="$tmp/modcache" GOPROXY="file://$tmp/proxy" GOSUMDB=off GOWORK=off GOFLAGS="-mod=mod -modcacherw"
go build -C "$tmp/fake/upper" -o "$tmp/fake/upbin" .
sh "$gen" "$tmp/fake/upbin" "$tmp/up-out" "$tmp/fake/upper" >/dev/null || fail "the generator failed for a cached module with upper-case letters"
test -f "$tmp/up-out/example.com/Upper/COPYING" || fail "the cached module's COPYING was not copied"

# 5. A module replaced by another module version is collected from the replacement in the cache.
mkdir -p "$tmp/fake/repl"
printf 'module example.com/replmain\n\ngo 1.22\n\nrequire example.com/orig v1.0.0\n\nreplace example.com/orig => example.com/Upper v1.0.0\n' >"$tmp/fake/repl/go.mod"
printf 'package main\n\nimport upper "example.com/orig"\n\nfunc main() { println(upper.X()) }\n' >"$tmp/fake/repl/main.go"
go build -C "$tmp/fake/repl" -o "$tmp/fake/replbin" .
sh "$gen" "$tmp/fake/replbin" "$tmp/repl-out" "$tmp/fake/repl" >/dev/null || fail "the generator failed for a module replacement"
test -f "$tmp/repl-out/example.com/orig/COPYING" || fail "the replacement module's COPYING was not copied"
awk -F'\t' '$1 == "example.com/orig" && $2 == "v1.0.0 => example.com/Upper v1.0.0" && $3 == "example.com/orig/COPYING" { found = 1 } END { exit !found }' "$tmp/repl-out/INDEX.txt" ||
	fail "INDEX.txt does not record the replacement: $(cat "$tmp/repl-out/INDEX.txt")"
unset GOMODCACHE GOPROXY GOSUMDB GOWORK GOFLAGS

echo "third-party-licenses: ok"
