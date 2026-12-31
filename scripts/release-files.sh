#!/usr/bin/env bash
# Builds, checks and packs the release files. The release workflow and the local
# checks both use it, so they test the same files.
#
#   scripts/release-files.sh daemon    OUT_DIR VERSION OS ARCH
#   scripts/release-files.sh window    OUT_DIR OS ARCH    (needs that system's C libraries)
#   scripts/release-files.sh checksums OUT_DIR
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

die() {
	printf 'release-files.sh: %s\n' "$*" >&2
	exit 1
}

# check_type PROGRAM OS ARCH: the program is for that system and processor
check_type() {
	local kind format cpu
	kind=$(file -b "$1")
	case $2 in
	linux) format='ELF 64-bit' ;;
	darwin) format='Mach-O 64-bit' ;;
	*) die "unsupported system '$2'" ;;
	esac
	case $3 in
	amd64) cpu='x86[-_]64' ;;
	arm64) cpu='aarch64|arm64' ;;
	*) die "unsupported processor '$3'" ;;
	esac
	[[ $kind == "$format"* && $kind =~ $cpu ]] || die "expected a $2/$3 program, got: $kind"
	printf '%s/%s: %s\n' "$2" "$3" "$kind"
}

# can_run OS ARCH: true when this machine can execute such a program
can_run() {
	[ "$1" = "$(go env GOHOSTOS)" ] || return 1
	[ "$2" = "$(go env GOHOSTARCH)" ] && return 0
	# An ARM Mac runs Intel programs when Rosetta is installed.
	[ "$1/$2" = darwin/amd64 ] && arch -x86_64 /usr/bin/true 2>/dev/null
}

# pack PROGRAM OS ARCH: archive $work/PROGRAM with the license, then unpack it
# again into $work/unpacked and check what users will get
pack() {
	local archive=$out/$1_$2_$3.tar.gz
	cp "$root/LICENSE" "$work/LICENSE"
	chmod 755 "$work/$1"
	chmod 644 "$work/LICENSE"
	# Without this setting, macOS tar may add "._" files.
	COPYFILE_DISABLE=1 tar -czf "$archive" -C "$work" "$1" LICENSE
	mkdir "$work/unpacked"
	tar -xzf "$archive" -C "$work/unpacked"
	check_type "$work/unpacked/$1" "$2" "$3"
	printf 'Packed %s\n' "$archive"
}

build_daemon() {
	local version=$1 os=$2 arch=$3 got
	(cd "$root" && CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
		-ldflags "-s -w -X main.version=$version" -o "$work/mobius" ./cmd/mobius)
	pack mobius "$os" "$arch"
	if can_run "$os" "$arch"; then
		got=$("$work/unpacked/mobius" version)
		[ "$got" = "mobius $version" ] || die "expected 'mobius $version', the program says '$got'"
		printf 'It reports: %s\n' "$got"
	else
		printf 'Version not checked: this machine cannot run %s/%s programs\n' "$os" "$arch"
	fi
}

build_window() {
	local os=$1 arch=$2 tags=desktop,production
	export CGO_ENABLED=1
	if [ "$os" = linux ]; then
		tags=$tags,webkit2_41
	else
		export CGO_LDFLAGS="-framework UniformTypeIdentifiers"
		# The oldest macOS that Go 1.26 supports. The default is the build machine's.
		export MACOSX_DEPLOYMENT_TARGET=12.0
		if [ "$arch" = amd64 ]; then
			export CC="clang -arch x86_64" CXX="clang++ -arch x86_64"
		fi
	fi
	(cd "$root/desktop" && GOOS=$os GOARCH=$arch go build -trimpath \
		-tags "$tags" -ldflags "-s -w" -o "$work/mobius-desktop" .)
	pack mobius-desktop "$os" "$arch"
}

write_checksums() {
	cd "$out"
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum -- *.tar.gz >checksums.txt
	else
		shasum -a 256 -- *.tar.gz >checksums.txt
	fi
	cat checksums.txt
}

case "${1:-} $#" in
"daemon 5" | "window 4" | "checksums 2") ;;
*) die "usage: daemon OUT_DIR VERSION OS ARCH | window OUT_DIR OS ARCH | checksums OUT_DIR" ;;
esac
command=$1
mkdir -p "$2"
out=$(cd "$2" && pwd)
shift 2

work=$(mktemp -d "${TMPDIR:-/tmp}/mobius-release.XXXXXX")
trap 'rm -rf "$work"' EXIT

case $command in
daemon) build_daemon "$@" ;;
window) build_window "$@" ;;
checksums) write_checksums ;;
esac
