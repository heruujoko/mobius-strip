#!/usr/bin/env bash
# Checks "mobius service" against the real systemd or launchd: install, crash,
# reinstall, uninstall.
#
#   scripts/test-service.sh            build mobius first
#   scripts/test-service.sh PROGRAM    use this mobius program
#
# It changes the current user's services, so it runs only on a throwaway CI
# machine, with CI=true. Linux needs a systemd user session (XDG_RUNTIME_DIR).
set -euo pipefail

if [ "${CI:-}" != true ]; then
	echo "test-service.sh: refusing to run: it installs and removes this user's mobius service. Only for CI machines (CI=true)." >&2
	exit 2
fi

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
os=$(uname -s)
unit="mobius-outer.service"
label=io.github.heruujoko.mobius.outer
url=http://127.0.0.1:7745
# The service managers wait about 10 s before a restart.
timeout=60
work=""
mobius=""
installed=0
finished=0

case $os in
Linux) service_file=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/$unit ;;
Darwin) service_file=$HOME/Library/LaunchAgents/$label.plist ;;
*)
	echo "test-service.sh: unsupported system $os" >&2
	exit 2
	;;
esac

step() { printf '\n== %s\n' "$*"; }
die() {
	printf 'FAILED: %s\n' "$*" >&2
	exit 1
}

show_logs() {
	printf '\n== State and logs\n'
	"$mobius" service status || true
	if [ "$os" = Linux ]; then
		systemctl --user status "$unit" --no-pager --lines=0 || true
		journalctl --user -u "$unit" --no-pager -n 100 || true
	else
		# Only these lines: the full output holds the service's environment.
		launchctl print "gui/$(id -u)/$label" | grep -E '^[[:space:]]*(state|pid|runs|last exit code) = ' || true
		tail -n 100 "$HOME/.mobius/logs/outer.log" || true
	fi
}

cleanup() {
	if [ "$finished" = 0 ] && [ "$installed" = 1 ]; then
		show_logs >&2
		"$mobius" service uninstall >&2 || true
	fi
	[ -z "$work" ] || rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The process that the service manager started
service_pid() {
	if [ "$os" = Linux ]; then
		systemctl --user show -p MainPID --value "$unit"
	else
		launchctl print "gui/$(id -u)/$label" 2>/dev/null | awk '$1 == "pid" && $2 == "=" && !seen++ { print $3 }'
	fi
}

# The process that listens on the dashboard's port
listener_pid() {
	if [ "$os" = Linux ]; then
		ss -ltnpH 'sport = :7745' | sed -n 's/.*pid=\([0-9]*\).*/\1/p' | sed -n 1p
	else
		lsof -nP -iTCP:7745 -sTCP:LISTEN -t | sed -n 1p
	fi
}

# served_by_new_pid OLD: the dashboard answers from the service's process, which
# is not OLD. Sets pid.
served_by_new_pid() {
	pid=$(service_pid) || return 1
	case $pid in
	'' | 0 | "$1") return 1 ;;
	esac
	[ "$(listener_pid)" = "$pid" ] || return 1
	[[ $(curl -fsS --max-time 5 "$url/" 2>/dev/null) == *"<title>mobius</title>"* ]]
}

nothing_listens() {
	[ -z "$(listener_pid)" ] && ! curl -s --max-time 5 -o /dev/null "$url/"
}

# wait_until COMMAND...: poll until the command succeeds or time is up
wait_until() {
	local deadline=$((SECONDS + timeout))
	until "$@"; do
		[ "$SECONDS" -lt "$deadline" ] || return 1
		sleep 0.5
	done
}

# expect_status CODE: "mobius service status" exits with CODE
expect_status() {
	local code=0
	"$mobius" service status || code=$?
	[ "$code" = "$1" ] || die "status exits $code, expected $1"
}

work=$(mktemp -d "${TMPDIR:-/tmp}/mobius-service.XXXXXX")
if [ $# -gt 0 ]; then
	mobius=$1
else
	mobius=$work/mobius
	(cd "$root" && go build -o "$mobius" ./cmd/mobius)
fi

step "Before: no service and a free port"
expect_status 4
nothing_listens || die "port 7745 is already in use"

step "Install"
installed=1
"$mobius" service install || die "installing failed"
wait_until served_by_new_pid "" || die "the dashboard did not answer in $timeout s"
first=$pid
[ -f "$service_file" ] || die "$service_file is missing"
expect_status 0
echo "Process $first serves the dashboard."

step "Crash: kill -9 $first"
kill -9 "$first"
wait_until served_by_new_pid "$first" || die "the service did not come back in $timeout s"
second=$pid
expect_status 0
echo "Process $second serves the dashboard."

step "Install again"
"$mobius" service install || die "reinstalling failed"
wait_until served_by_new_pid "$second" || die "reinstalling did not restart the service in $timeout s"
expect_status 0
echo "Process $pid serves the dashboard."

step "Uninstall"
"$mobius" service uninstall || die "uninstalling failed"
wait_until nothing_listens || die "something still listens on port 7745"
if [ -e "$service_file" ] || [ -L "$service_file" ]; then
	die "$service_file is left"
fi
expect_status 4
# The service manager must have forgotten it too, or it could start again.
if [ "$os" = Linux ]; then
	state=$(systemctl --user show -p LoadState --value "$unit")
	[ "$state" = not-found ] || die "systemd still knows the service ($state)"
elif launchctl print "gui/$(id -u)/$label" >/dev/null 2>&1; then
	die "launchd still knows the service"
fi

finished=1
printf '\nPASSED on %s\n' "$os"
