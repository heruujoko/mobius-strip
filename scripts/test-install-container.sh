#!/usr/bin/env bash
# Installs mobius in a clean Debian container that has no screen, Go or build
# tools, starts it, requests the dashboard, and uninstalls it.
#
#   scripts/test-install-container.sh                    build the daemon first
#   scripts/test-install-container.sh FILES_DIR VERSION  test existing release files
#
# Needs Go, and docker or podman (set CONTAINER_ENGINE to choose). The release
# is served inside the container's own network, so no port of this machine is used.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
image=docker.io/library/debian:stable-slim
work=""
box="mobius-install-test-$$"
web="$box-web"
engine=${CONTAINER_ENGINE:-}
finished=0

step() { printf '\n== %s\n' "$*"; }
die() {
	printf 'FAILED: %s\n' "$*" >&2
	exit 1
}

if [ -z "$engine" ]; then
	for candidate in docker podman; do
		if "$candidate" info >/dev/null 2>&1; then
			engine=$candidate
			break
		fi
	done
	[ -n "$engine" ] || die "neither docker nor podman works on this machine"
fi

# As the normal user: "docker exec" does not start a login session, so set HOME.
as_user() { "$engine" exec -u tester -e HOME=/home/tester -w /home/tester "$box" "$@"; }

run_installer() {
	"$engine" exec -i -u tester -e HOME=/home/tester -w /home/tester \
		-e MOBIUS_RELEASE_URL=http://127.0.0.1:8080 "$box" sh "$@" <"$root/install.sh"
}

cleanup() {
	if [ "$finished" = 0 ]; then
		printf '\n== Logs\n' >&2
		as_user sh -c 'cat outer.log' >&2 2>/dev/null || true
		"$engine" logs "$web" >&2 2>/dev/null || true
	fi
	"$engine" rm -f "$web" >/dev/null 2>&1 || true
	"$engine" rm -f "$box" >/dev/null 2>&1 || true
	[ -z "$work" ] || rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# wait_until SECONDS COMMAND...: poll until the command succeeds
wait_until() {
	local deadline=$((SECONDS + $1))
	shift
	until "$@" >/dev/null 2>&1; do
		[ "$SECONDS" -lt "$deadline" ] || return 1
		sleep 0.5
	done
}

work=$(mktemp -d "${TMPDIR:-/tmp}/mobius-container.XXXXXX")
arch=$(go env GOHOSTARCH)

case $# in
0)
	version=v0.0.0-ci
	files=$work/files
	step "Build the daemon for linux/$arch"
	"$root/scripts/release-files.sh" daemon "$files" "$version" linux "$arch"
	"$root/scripts/release-files.sh" checksums "$files"
	;;
2)
	files=$1
	version=$2
	;;
*) die "usage: test-install-container.sh [FILES_DIR VERSION]" ;;
esac

step "Prepare the fake release $version"
mkdir -p "$work/site/download/$version" "$work/server"
cp "$files"/checksums.txt "$files"/*.tar.gz "$work/site/download/$version/"
cat >"$work/server/main.go" <<'GO'
// A stand-in for GitHub Releases: files, and the redirect from /latest.
package main

import (
	"log"
	"net/http"
	"os"
)

func main() {
	http.Handle("/", http.FileServer(http.Dir("/site")))
	http.Handle("/latest", http.RedirectHandler("/tag/"+os.Args[1], http.StatusFound))
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", nil))
}
GO
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -o "$work/fake-release" "$work/server/main.go"

step "Start a clean container with $engine"
"$engine" run -d --name "$box" "$image" sleep infinity >/dev/null
"$engine" exec "$box" sh -c '
	apt-get -qq -o Acquire::Retries=3 update &&
	DEBIAN_FRONTEND=noninteractive apt-get -qq -o Acquire::Retries=3 install -y --no-install-recommends curl ca-certificates >/dev/null 2>&1 &&
	useradd -m tester'
# Copied, not mounted: works with every engine and keeps the user out of the files.
"$engine" create --name "$web" --network "container:$box" "$image" /fake-release "$version" >/dev/null
"$engine" cp "$work/fake-release" "$web:/fake-release"
"$engine" cp "$work/site" "$web:/site"
"$engine" start "$web" >/dev/null
wait_until 30 as_user curl -fsS "http://127.0.0.1:8080/download/$version/checksums.txt" ||
	die "the fake release is not reachable"

step "Check that the container is bare"
# shellcheck disable=SC2016 # expands inside the container
as_user sh -c '
	fail() { echo "unexpected: $*" >&2; exit 1; }
	[ "$(id -u)" != 0 ] || fail "running as root"
	[ -z "${DISPLAY+set}" ] || fail "DISPLAY is set"
	[ -z "${WAYLAND_DISPLAY+set}" ] || fail "WAYLAND_DISPLAY is set"
	for tool in go gcc cc make mobius; do
		! command -v "$tool" || fail "$tool is installed"
	done
	[ ! -e /usr/local/go ] || fail "/usr/local/go exists"
	[ ! -e "$HOME/.mobius" ] || fail "$HOME/.mobius exists"
	. /etc/os-release && echo "$PRETTY_NAME, user $(id -un), no screen, Go or compiler"
' || die "the container is not a clean test machine"

step "Ask for the herdr UI without the herdr app"
if out=$(run_installer -s -- --ui herdr 2>&1); then
	die "--ui herdr succeeded without the herdr app: $out"
fi
[[ $out == *"the herdr app was not found"* ]] || die "unexpected error: $out"
as_user sh -c '[ ! -e .local ] && [ ! -e .mobius ]' || die "the failed install changed something"

step "Install with: sh < install.sh"
out=$(run_installer) || die "the installer failed: $out"
printf '%s\n' "$out"
[[ $out == *"installing headless"*"UI: headless"* ]] || die "the first install without a terminal is not headless"
got=$(as_user .local/bin/mobius version)
[ "$got" = "mobius $version" ] || die "expected 'mobius $version', got '$got'"
as_user test ! -e .local/bin/mobius-desktop || die "the window was installed without a screen"

step "Start mobius outer and request the dashboard"
"$engine" exec -d -u tester -e HOME=/home/tester -w /home/tester "$box" sh -c '
	.local/bin/mobius outer >outer.log 2>&1 &
	echo $! >outer.pid
	wait $!
	echo $? >outer.exit'
dashboard=http://127.0.0.1:7745
wait_until 30 as_user curl -fsS "$dashboard/healthz" || die "the dashboard did not answer in 30 s"
page=$(as_user curl -fsS "$dashboard/")
[[ $page == *"<title>mobius</title>"*"<h2>Board</h2>"* ]] || die "the page is not the dashboard: $page"
script=$(as_user curl -fsS "$dashboard/app.js")
[[ $script == *"/v1/outer/board"* ]] || die "the dashboard's script is missing"
board=$(as_user curl -fsS "$dashboard/v1/outer/board")
[[ $board == *'"columns":'*'"github"'* && $board == *'"clickup"'* ]] || die "unexpected board: $board"
printf 'Page: %s bytes. Board: %s\n' "${#page}" "$board"

step "Stop it"
# shellcheck disable=SC2016 # expands inside the container
as_user sh -c 'kill -TERM "$(cat outer.pid)"'
wait_until 30 as_user test -s outer.exit || die "mobius outer did not stop in 30 s"
code=$(as_user cat outer.exit)
[ "$code" = 0 ] || die "mobius outer stopped with exit code $code"
if as_user curl -sS -o /dev/null "$dashboard/" 2>/dev/null; then
	die "the dashboard still answers"
fi

step "Switch to the herdr app plugin and back"
as_user mkdir -p .config/herdr-app # all that the installer asks of the app
out=$(run_installer -s -- --ui herdr) || die "switching to the plugin failed: $out"
printf '%s\n' "$out"
[[ $out == *"UI: herdr app plugin"* ]] || die "the plugin is not the UI"
as_user .local/bin/mobius herdr status || die "the plugin is not complete"
mod=.config/herdr-app/mods/mobius
[ "$(as_user cat $mod/config.js)" = 'export const MOBIUS = "/home/tester/.local/bin/mobius";' ] || die "the plugin has the wrong path"
out=$(as_user .local/bin/mobius board --json) && die "the board answers without a daemon: $out"
[[ $out == *'"kind":"unreachable"'* ]] || die "unexpected board: $out"
run_installer -s -- --ui headless || die "switching back failed"
as_user test ! -e $mod || die "the plugin is left"

step "Uninstall"
run_installer -s -- --ui herdr >/dev/null || die "installing the plugin again failed"
as_user rm .local/bin/mobius # the plugin must go without it
run_installer -s -- --uninstall || die "uninstalling the plugin without mobius failed"
as_user test ! -e $mod || die "the plugin is left without mobius"
run_installer >/dev/null || die "installing again failed"
before=$(as_user find .mobius | sort)
run_installer -s -- --uninstall || die "uninstalling failed"
as_user sh -c '[ ! -e .local/bin/mobius ] && [ ! -e .local/bin/mobius-desktop ]' || die "a program is left"
as_user test -s .mobius/outer.db || die ".mobius/outer.db is gone"
[ "$(as_user find .mobius | sort)" = "$before" ] || die "uninstalling changed ~/.mobius"

finished=1
printf '\nPASSED: %s on %s (%s)\n' "$version" "$image" "$engine"
