#!/bin/sh
# Collects the licence notices of everything linked into a Go binary:
#
#	sh third-party-licenses.sh <binary> <output dir> <module dir>
#
# The modules come from the binary's build info (go version -m), so exactly what
# was linked is covered, never the whole module graph. For each dependency the
# licence and notice files at the top level of the module (LICENSE, LICENCE,
# COPYING, NOTICE, PATENTS, AUTHORS or CONTRIBUTORS, any case, optionally with a -<suffix> such as
# LICENSE-SQLITE and with no extension or .txt, .md or .rst; not license.go) are
# copied from the module cache, or from the directory of an absolute local
# replace, to <output dir>/<module path>/. Go's own LICENSE and PATENTS (the
# standard library and runtime are linked too) go to <output dir>/go/.
# <output dir>/INDEX.txt has one tab-separated line per module: module, version,
# then one field per file. A dependency without a LICENSE, LICENCE or COPYING
# file fails the run (a licence kept only in a subdirectory, such as a REUSE
# style LICENSES/, is not found: fail closed). The output directory must not
# exist or be empty, so no stale entry survives.
#
# <module dir> is the directory the binary was built from: go runs there, so it
# selects the same toolchain (go.mod's toolchain line, GOTOOLCHAIN), and the run
# fails if that toolchain is not the one recorded in the binary. Needs only a
# POSIX shell and the go command.
set -eu

if [ $# -ne 3 ]; then
	echo "usage: $0 <binary> <output dir> <module dir>" >&2
	exit 2
fi
bin=$1
out=$2
moddir=$3
# go runs in <module dir>, so the binary's path must not be relative
case $bin in
/*) ;;
*) bin=$(pwd)/$bin ;;
esac

if [ -d "$out" ] && [ -n "$(ls -A "$out")" ]; then
	echo "third-party-licenses: $out is not empty" >&2
	exit 1
fi

info=$(go -C "$moddir" version -m "$bin")
modcache=$(go -C "$moddir" env GOMODCACHE)
goroot=$(go -C "$moddir" env GOROOT)
# the toolchain that built the binary (first line: "<bin>: go1.x.y")
gover=$(printf '%s\n' "$info" | sed -n '1s/.*: //p')
have=$(go -C "$moddir" env GOVERSION)
if [ "$gover" != "$have" ]; then
	echo "third-party-licenses: $bin was built with $gover, but the go toolchain in $moddir is $have" >&2
	exit 1
fi
mkdir -p "$out"

suffix='(-[a-z0-9_-]+)?(\.(txt|md|rst))?$'
# besides the licences: NOTICE, PATENTS and the AUTHORS or CONTRIBUTORS files that
# BSD-style licences name as the copyright holders ("The X Authors")
notice_re="^(licen[cs]e|copying|notice|patents|authors|contributors)$suffix"
license_re="^(licen[cs]e|copying)$suffix"
tab=$(printf '\t')

# copy_notices <source dir> <module path>: copies the notice files, prints their names
copy_notices() {
	src=$1
	dst=$out/$2
	mkdir -p "$dst"
	for f in "$src"/*; do
		[ -f "$f" ] || continue
		name=${f##*/}
		printf '%s\n' "$name" | LC_ALL=C grep -Eiq "$notice_re" || continue
		cp "$f" "$dst/$name"
		chmod 0644 "$dst/$name"
		printf '%s\n' "$name"
	done
}

# index_line <module> <version> <prefix> <file names, one per line>
index_line() {
	line="$1$tab$2"
	while IFS= read -r f; do
		[ -n "$f" ] && line="$line$tab$3/$f"
	done <<EOF_FILES
$4
EOF_FILES
	printf '%s\n' "$line" >>"$index"
}

# the module cache escapes upper-case letters as '!' plus the lower-case letter
escape() {
	printf '%s' "$1" | LC_ALL=C sed 's/[[:upper:]]/!&/g' | LC_ALL=C tr '[:upper:]' '[:lower:]'
}

index=$out/INDEX.txt
printf 'module\tversion\tfiles\n' >"$index"
files=$(copy_notices "$goroot" go)
printf '%s\n' "$files" | LC_ALL=C grep -Eiq "$license_re" || {
	echo "third-party-licenses: no LICENSE in GOROOT $goroot" >&2
	exit 1
}
index_line std "$gover" go "$files"

missing=
# a dep line may be followed by a "=>" line naming its replacement, so a dep is
# collected once the next line shows where its files are
mod=
ver=
src=
flush() {
	[ -n "$mod" ] || return 0
	if [ ! -d "$src" ]; then
		echo "third-party-licenses: $mod $ver: source directory $src not found" >&2
		missing="$missing $mod"
	else
		files=$(copy_notices "$src" "$mod")
		if ! printf '%s\n' "$files" | LC_ALL=C grep -Eiq "$license_re"; then
			echo "third-party-licenses: $mod $ver has no LICENSE, LICENCE or COPYING file" >&2
			missing="$missing $mod"
		fi
		index_line "$mod" "$ver" "$mod" "$files"
	fi
	mod=
}

# tab is IFS white space: the leading tab is dropped, so the first field is the kind
while IFS=$tab read -r kind a b _; do
	case $kind in
	dep)
		flush
		mod=$a
		ver=$b
		src=$modcache/$(escape "$a")@$(escape "$b")
		;;
	"=>")
		# a module replacement (with a version) lives in the module cache; a
		# directory replacement (no version) is read where it is
		[ -n "$mod" ] || continue
		case $a in
		/*) src=$a ;;
		.*)
			echo "third-party-licenses: $mod is replaced by the relative path $a; use an absolute path" >&2
			missing="$missing $mod"
			mod=
			;;
		*)
			src=$modcache/$(escape "$a")@$(escape "$b")
			ver="$ver => $a $b"
			;;
		esac
		;;
	*) flush ;;
	esac
done <<EOF_INFO
$info
EOF_INFO
flush

if [ -n "$missing" ]; then
	echo "third-party-licenses: no usable licence for:$missing" >&2
	exit 1
fi
echo "third-party-licenses: $(($(wc -l <"$index") - 1)) entries in $out"
