#!/bin/sh
# Mobius Strip installer. POSIX sh; needs curl, tar, and sha256sum or shasum.
#
#   curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/heruujoko/mobius-strip/main/install.sh | sh -s -- --ui desktop --service
#
# Nothing runs until the last line (main), so a cut-off download does nothing.
# It never uses sudo, installs packages or edits shell profiles.

set -u

DEFAULT_BASE="https://github.com/heruujoko/mobius-strip/releases"

want_ui="" # "", desktop, herdr or headless (from --ui)
want_service=0
version=""
do_uninstall=0

workdir=""
dir=""
swap_done=0
svc_failed=0
ui_error=""

# Set by decide_ui.
chosen=0  # 1 when the user chose a UI, so that the others are removed
window=no # yes: install the desktop window
plugin=no # yes: install the herdr app plugin

say() {
	printf '%s\n' "$*"
}

warn() {
	printf 'install.sh: warning: %s\n' "$*" >&2
}

die() {
	printf 'install.sh: error: %s\n' "$*" >&2
	exit 1
}

usage_error() {
	printf 'install.sh: %s\n' "$1" >&2
	printf 'Run with --help to see the options.\n' >&2
	exit 2
}

usage() {
	cat <<'EOF'
Usage: install.sh [options]

Installs the mobius daemon from a GitHub release, with one of three UIs.
Running it again upgrades, and can switch the UI. It never uses sudo, installs
packages or edits shell profiles.

Options:
  --ui UI            Use this UI and remove the others:
                       desktop   a window (mobius-desktop)
                       herdr     a plugin of the herdr app (herdr.dev/app)
                       headless  only the daemon, with its browser dashboard
  --service          Also run "mobius service install" (a background service).
  --version vX.Y.Z   Install that release instead of the latest.
  --uninstall        Remove the service, the herdr app plugin, mobius and
                     mobius-desktop.
                     ~/.mobius is kept.
  -h, --help         Show this help.

Without --ui the script asks. With no terminal to ask, it keeps the installed
UI, and a first install is headless.

Environment:
  MOBIUS_INSTALL_DIR   Install folder (absolute path). Default: ~/.local/bin
  HERDR_APP_HOME       Folder of the herdr app (absolute path).
                       Default: ~/.config/herdr-app
  MOBIUS_RELEASE_URL   Download base replacing
                       https://github.com/heruujoko/mobius-strip/releases
                       (for mirrors and tests). When unset, only HTTPS is used.
EOF
}

# Backups (.old files) go only once the swap is final. If restoring failed, the
# user needs them.
cleanup() {
	if [ -n "$dir" ]; then
		rm -f "$dir/.mobius.new.$$" "$dir/.mobius-desktop.new.$$" 2>/dev/null
		if [ "$swap_done" = 1 ]; then
			rm -f "$dir/.mobius.old.$$" "$dir/.mobius-desktop.old.$$" 2>/dev/null
		fi
	fi
	if [ -n "$workdir" ]; then
		rm -rf "$workdir" 2>/dev/null
	fi
}

# set_ui VALUE : handle the value of --ui
set_ui() {
	case $1 in
	desktop | herdr | headless) ;;
	*) usage_error "--ui needs one of desktop, herdr or headless" ;;
	esac
	if [ -n "$want_ui" ] && [ "$want_ui" != "$1" ]; then
		usage_error "--ui was given twice; choose one of desktop, herdr or headless"
	fi
	want_ui=$1
}

parse_args() {
	while [ $# -gt 0 ]; do
		case $1 in
		--ui)
			set_ui "${2:-}"
			shift
			;;
		--ui=*) set_ui "${1#--ui=}" ;;
		--service) want_service=1 ;;
		--uninstall) do_uninstall=1 ;;
		--version)
			[ $# -ge 2 ] || usage_error "--version needs a value such as v1.2.3"
			[ -n "$2" ] || usage_error "--version needs a value such as v1.2.3"
			version=$2
			shift
			;;
		--version=*)
			version=${1#--version=}
			[ -n "$version" ] || usage_error "--version needs a value such as v1.2.3"
			;;
		-h | --help)
			usage
			exit 0
			;;
		*) usage_error "unknown option: $1" ;;
		esac
		shift
	done
	if [ "$do_uninstall" = 1 ] && { [ -n "$want_ui" ] || [ "$want_service" = 1 ] || [ -n "$version" ]; }; then
		usage_error "--uninstall cannot be combined with other options"
	fi
}

valid_version() {
	case $1 in
	*[!0-9A-Za-z.+-]*) return 1 ;; # also a newline, which grep would split at
	esac
	printf '%s\n' "$1" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+([-+.][0-9A-Za-z.+-]*)?$'
}

set_install_dir() {
	if [ -n "${MOBIUS_INSTALL_DIR:-}" ]; then
		dir=$MOBIUS_INSTALL_DIR
	else
		[ -n "${HOME:-}" ] || die "HOME is not set. Set HOME or MOBIUS_INSTALL_DIR to an absolute folder and run again."
		dir=$HOME/.local/bin
	fi
	case $dir in
	/*) ;;
	*) die "install folder '$dir' is not an absolute path. Set MOBIUS_INSTALL_DIR to one, for example /home/you/.local/bin." ;;
	esac
	dir=${dir%/}
	[ -n "$dir" ] || die "install folder cannot be the root folder. Set MOBIUS_INSTALL_DIR to another folder."
}

# Sets os, arch. Stops before any download on anything unsupported.
detect_system() {
	un_s=$(uname -s 2>/dev/null) || un_s=""
	un_m=$(uname -m 2>/dev/null) || un_m=""
	case $un_s in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) die "unsupported operating system '$un_s'. This installer supports Linux and macOS; build from source instead (see the README)." ;;
	esac
	case $un_m in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "unsupported processor '$un_m'. This installer supports x86-64 and ARM64; build from source instead (see the README)." ;;
	esac
}

need_tools() {
	command -v curl >/dev/null 2>&1 || die "curl is required but was not found. Install curl and run again."
	command -v tar >/dev/null 2>&1 || die "tar is required but was not found. Install tar and run again."
	if command -v sha256sum >/dev/null 2>&1; then
		sha_tool=sha256sum
	elif command -v shasum >/dev/null 2>&1; then
		sha_tool="shasum -a 256"
	else
		die "sha256sum or shasum is required but neither was found. Install one and run again."
	fi
}

has_screen() {
	case $os in
	linux)
		[ -n "${DISPLAY:-}" ] || [ -n "${WAYLAND_DISPLAY:-}" ]
		;;
	*)
		[ -z "${SSH_CONNECTION:-}${SSH_CLIENT:-}${SSH_TTY:-}" ]
		;;
	esac
}

# Sets app_dir, plugin_dir and has_plugin. The marker file tells, so this also
# works when mobius is missing, broken or old. A plugin folder without it, or a
# link, is not ours.
detect_plugin() {
	has_plugin=no
	app_dir=${HERDR_APP_HOME:-}
	[ -n "$app_dir" ] || app_dir=${HOME:+$HOME/.config/herdr-app}
	case $app_dir in
	/*) ;;
	*)
		app_dir=""
		return
		;;
	esac
	plugin_dir=$app_dir/mods/mobius
	if [ -d "$plugin_dir" ] && [ ! -L "$plugin_dir" ] &&
		[ -f "$plugin_dir/.mobius-mod" ] && [ ! -L "$plugin_dir/.mobius-mod" ]; then
		has_plugin=yes
	fi
}

# herdr_ready : false when there is no herdr app to take the plugin
herdr_ready() {
	[ -n "$app_dir" ] || return 1
	command -v herdr-app >/dev/null 2>&1 || [ -x "${HOME:-}/.local/bin/herdr-app" ] || [ -d "$app_dir" ]
}

# remove_plugin : after detect_plugin found it. The rename comes first, so that
# an interruption cannot leave a folder without its marker; signals wait.
remove_plugin() (
	trap '' HUP INT TERM
	trash=$app_dir/mods/.mobius-removed
	rm -rf "$trash" && mv -f "$plugin_dir" "$trash" && rm -rf "$trash"
)

# ask_ui : sets ui from the answers on descriptor 3
ask_ui() {
	desktop_note=""
	herdr_note=""
	headless_note=""
	[ "$has_window" = no ] || desktop_note=" (installed)"
	[ "$has_plugin" = no ] || herdr_note=" (installed)"
	herdr_ready || herdr_note="$herdr_note (herdr app not found)"
	if [ "$has_window" = yes ]; then
		default=1
	elif [ "$has_plugin" = yes ]; then
		default=2
	elif [ -e "$dir/mobius" ]; then
		default=3
		headless_note=" (installed)"
	elif has_screen; then
		default=1
	elif herdr_ready; then
		default=2
	else
		default=3
	fi
	say "Which UI do you want?"
	say "  1) Desktop window$desktop_note"
	say "  2) Herdr app plugin$herdr_note"
	say "  3) Headless (background program and browser dashboard)$headless_note"
	for try in 1 2 3; do
		[ "$try" = 1 ] || say "Please answer 1, 2 or 3."
		printf 'Choice [%s]: ' "$default"
		read -r ans <&3 || {
			ans=""
			say ""
		}
		case $(printf '%s' "${ans:-$default}" | tr '[:upper:]' '[:lower:]') in
		1 | desktop) ui=desktop ;;
		2 | herdr) ui=herdr ;;
		3 | headless) ui=headless ;;
		*) continue ;;
		esac
		return
	done
	usage_error "no valid answer; nothing was changed. Choose with --ui desktop, --ui herdr or --ui headless."
}

# ui_name : print the UI that decide_ui settled on
ui_name() {
	case $window$plugin in
	yesno) echo "desktop window" ;;
	yesyes) echo "desktop window and herdr app plugin" ;;
	noyes) echo "herdr app plugin" ;;
	*) echo "headless" ;;
	esac
}

# Sets chosen, window and plugin.
decide_ui() {
	detect_plugin
	has_window=no
	[ ! -e "$dir/mobius-desktop" ] || has_window=yes
	ui=$want_ui
	# MOBIUS_INSTALL_TTY exists only so tests can supply a terminal; it is not documented.
	tty=${MOBIUS_INSTALL_TTY:-/dev/tty}
	if [ -z "$ui" ] && (exec 3<"$tty") 2>/dev/null; then
		ask_ui 3<"$tty"
	fi
	case $ui in
	"")
		window=$has_window
		plugin=$has_plugin
		if [ "$window$plugin" = nono ] && [ ! -e "$dir/mobius" ]; then
			say "No terminal to ask on; installing headless. To add a UI, pass --ui desktop or --ui herdr."
		else
			say "No terminal to ask on; keeping the installed UI: $(ui_name). To switch, pass --ui."
		fi
		return
		;;
	desktop) window=yes ;;
	herdr)
		[ -n "$app_dir" ] ||
			die "the folder of the herdr app is unknown. Set HERDR_APP_HOME to an absolute path, or unset it and set HOME. Nothing was changed."
		herdr_ready ||
			die "the herdr app was not found. Install it (https://herdr.dev/app; the terminal herdr is another program) and run again, or choose --ui desktop or --ui headless. Nothing was changed."
		plugin=yes
		;;
	esac
	chosen=1
}

# Sets base_url.
set_source() {
	base_url=${MOBIUS_RELEASE_URL:-$DEFAULT_BASE}
	base_url=${base_url%/}
}

# run_curl ARGS : only HTTPS is accepted, also in redirects, unless the base was replaced
run_curl() {
	if [ -n "${MOBIUS_RELEASE_URL:-}" ]; then
		curl --connect-timeout 20 "$@" </dev/null
	else
		curl --proto =https --proto-redir =https --tlsv1.2 --connect-timeout 20 "$@" </dev/null
	fi
}

resolve_version() {
	if [ -n "$version" ]; then
		valid_version "$version" || usage_error "invalid version '$version'; use a release such as v1.2.3"
		return
	fi
	out=$(run_curl -sS -o /dev/null -w '%{http_code} %{redirect_url}' "$base_url/latest") ||
		die "could not reach $base_url/latest. Check your network, or pass --version vX.Y.Z."
	code=${out%% *}
	loc=${out#* }
	case $code in
	301 | 302 | 303 | 307 | 308) ;;
	*) die "could not find the latest release at $base_url/latest (HTTP $code). Pass --version vX.Y.Z." ;;
	esac
	loc=${loc%/}
	version=${loc##*/}
	case ${loc%/*} in
	*/tag) ;;
	*) die "unexpected redirect from $base_url/latest. Pass --version vX.Y.Z." ;;
	esac
	valid_version "$version" || die "latest release name '$version' is not a version like v1.2.3. Pass --version vX.Y.Z."
}

# fetch URL DEST [EXTRA]
fetch() {
	run_curl -fsSL --retry 2 -o "$2" "$1" ||
		die "download failed: $1. Check your network and that release $version has this file.${3:+ $3}"
}

# verify_checksum SUMS NAME FILE
verify_checksum() {
	res=$(awk -v f="$2" '{ n = $2; sub(/^\*/, "", n); if (n == f) { c++; h = $1 } } END { print c + 0, h }' "$1")
	cnt=${res%% *}
	want=${res#* }
	case $cnt in
	1) ;;
	0) die "checksums.txt has no entry for $2. The release looks incomplete; nothing was installed." ;;
	*) die "checksums.txt has $cnt entries for $2. The release looks damaged; nothing was installed." ;;
	esac
	printf '%s\n' "$want" | grep -Eq '^[0-9A-Fa-f]{64}$' ||
		die "checksums.txt has a malformed checksum for $2; nothing was installed."
	got=$($sha_tool "$3" </dev/null | awk '{ print $1 }')
	want=$(printf '%s' "$want" | tr 'A-F' 'a-f')
	got=$(printf '%s' "$got" | tr 'A-F' 'a-f')
	[ "$got" = "$want" ] ||
		die "checksum mismatch for $2 (expected $want, got $got). The download is damaged or was altered; nothing was installed."
}

# extract_program ARCHIVE PROGRAM DESTDIR
extract_program() {
	listing=$(tar -tzf "$1" </dev/null 2>/dev/null) ||
		die "cannot read $1 as a tar.gz archive; nothing was installed."
	found=$(printf '%s\n' "$listing" | awk -v p="$2" '$0 == p || $0 == "./" p { c++; m = $0 } END { print c + 0; if (c == 1) print m }')
	cnt=$(printf '%s\n' "$found" | sed -n 1p)
	case $cnt in
	1) ;;
	0) die "the $2 archive does not contain '$2' at its top level; nothing was installed." ;;
	*) die "the $2 archive contains '$2' more than once; nothing was installed." ;;
	esac
	member=$(printf '%s\n' "$found" | sed -n 2p)
	mkdir -p "$3" || die "cannot create $3."
	tar -xzf "$1" -C "$3" "$member" </dev/null 2>/dev/null ||
		die "cannot extract $2 from its archive; nothing was installed."
	if [ -L "$3/$2" ] || [ ! -f "$3/$2" ]; then
		die "'$2' in its archive is not a regular file; nothing was installed."
	fi
}

# fetch_program PROGRAM : download, verify and extract into $workdir/x-PROGRAM
fetch_program() {
	name=$1_${os}_${arch}.tar.gz
	hint=""
	[ "$os" != darwin ] || hint="Releases have no macOS programs yet; build from source instead (see the README)."
	say "Downloading $name ($version)..."
	fetch "$base_url/download/$version/$name" "$workdir/$name" "$hint"
	verify_checksum "$workdir/checksums.txt" "$name" "$workdir/$name"
	extract_program "$workdir/$name" "$1" "$workdir/x-$1"
}

# stage_program PROGRAM : copy into the install folder under a temporary name
stage_program() {
	if [ -d "$dir/$1" ]; then
		die "$dir/$1 is a folder. Move it away and run again; nothing was changed."
	fi
	cp "$workdir/x-$1/$1" "$dir/.$1.new.$$" || die "cannot write to $dir. Check the folder's permissions; nothing was changed."
	chmod 755 "$dir/.$1.new.$$" || die "cannot set permissions in $dir; nothing was changed."
}

# replace_program PROGRAM : keep a backup of the old file, then rename the new one in
replace_program() {
	if [ -e "$dir/$1" ] || [ -L "$dir/$1" ]; then
		if ! cp -p "$dir/$1" "$dir/.$1.old.$$"; then
			rm -f "$dir/.$1.old.$$"
			return 1
		fi
	fi
	if ! mv -f "$dir/.$1.new.$$" "$dir/$1"; then
		rm -f "$dir/.$1.old.$$"
		return 1
	fi
	return 0
}

# restore_program PROGRAM : undo replace_program
restore_program() {
	if [ -e "$dir/.$1.old.$$" ]; then
		mv -f "$dir/.$1.old.$$" "$dir/$1"
	else
		rm -f "$dir/$1"
	fi
}

# undo_swap REASON PROGRAM... : restore the programs, then say so and exit 1.
# Nothing is printed before the restore is finished: the output may be gone.
undo_swap() {
	reason=$1
	shift
	by_hand=""
	for p in "$@"; do
		restore_program "$p" && continue
		if [ -e "$dir/.$p.old.$$" ]; then
			by_hand="$by_hand Move $dir/.$p.old.$$ back to $dir/$p by hand."
		else
			by_hand="$by_hand Delete $dir/$p by hand."
		fi
	done
	[ -z "$by_hand" ] || die "$reason, and restoring the previous programs failed too.$by_hand"
	die "$reason; the previous programs were restored."
}

# swap_programs : put the staged programs in place, both or neither, and set
# aside a window that a switch to headless removes. A switch to herdr keeps the
# window until the plugin works; see ui_step.
swap_programs() {
	replace_program mobius || die "cannot replace $dir/mobius; the previous version is untouched."
	if [ "$window" = yes ]; then
		replace_program mobius-desktop || undo_swap "cannot replace $dir/mobius-desktop" mobius
	elif [ "$chosen$plugin" = 1no ] && [ -e "$dir/mobius-desktop" ]; then
		if [ -d "$dir/mobius-desktop" ] || ! mv -f "$dir/mobius-desktop" "$dir/.mobius-desktop.old.$$"; then
			warn "could not remove $dir/mobius-desktop, which no longer matches mobius; delete it by hand."
		else
			say "Removed the desktop window."
		fi
	fi
}

# undo_interrupted : undo a swap that was complete when the signal was noticed
undo_interrupted() {
	if [ "$window" = yes ] || [ -e "$dir/.mobius-desktop.old.$$" ]; then
		undo_swap "interrupted" mobius mobius-desktop
	fi
	undo_swap "interrupted" mobius
}

install_all() {
	old_version=""
	if [ -x "$dir/mobius" ]; then
		old_version=$("$dir/mobius" version </dev/null 2>/dev/null) || old_version=""
	fi

	workdir=$(mktemp -d "${TMPDIR:-/tmp}/mobius-install.XXXXXX") ||
		die "cannot create a temporary folder. Check that ${TMPDIR:-/tmp} is writable."

	say "Installing $version for $os/$arch into $dir"
	fetch "$base_url/download/$version/checksums.txt" "$workdir/checksums.txt"
	fetch_program mobius
	if [ "$window" = yes ]; then
		fetch_program mobius-desktop
	fi

	mkdir -p "$dir" || die "cannot create $dir. Set MOBIUS_INSTALL_DIR to a folder you can write to."
	stage_program mobius
	if [ "$window" = yes ]; then
		stage_program mobius-desktop
	fi

	new_version=$("$dir/.mobius.new.$$" version </dev/null 2>/dev/null) ||
		die "the downloaded mobius does not run on this machine; nothing was installed."

	# A HUP, INT or TERM must not leave a new daemon with an old window, so it is
	# held during the swap and then undoes it. The subshells ignore these signals,
	# and so do the programs they run; this shell notes them. A signal that arrives
	# before the first subshell ignores it ends that subshell with nothing replaced.
	# After a hangup nothing may be reading the output, so the subshells ignore PIPE
	# too, and a message that cannot be written does not count as a failed swap:
	# swap_programs exits by itself when it fails.
	held=""
	trap 'held=129' HUP
	trap 'held=130' INT
	trap 'held=143' TERM
	(
		trap '' HUP INT TERM PIPE
		swap_programs
		exit 0
	)
	rc=$?
	[ "$rc" = 0 ] || exit "${held:-$rc}"
	if [ -n "$held" ]; then
		trap '' HUP INT TERM
		(
			trap '' PIPE
			undo_interrupted
		)
		exit "$held"
	fi
	swap_done=1
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM
	rm -f "$dir/.mobius.old.$$" "$dir/.mobius-desktop.old.$$"

	if [ -n "$old_version" ]; then
		say "Upgraded: $old_version -> $new_version"
	else
		say "Installed: $new_version"
	fi
}

service_steps() {
	if [ "$want_service" = 1 ]; then
		say "Installing the background service..."
		if ! "$dir/mobius" service install </dev/null; then
			svc_failed=1
		fi
		return
	fi
	"$dir/mobius" service status </dev/null >/dev/null 2>&1
	rc=$?
	case $rc in
	0 | 3)
		say "Refreshing the installed background service..."
		if ! "$dir/mobius" service install </dev/null; then
			svc_failed=1
		fi
		;;
	4) ;;
	*) warn "could not check the background service (status exit $rc); run 'mobius service status' to see why." ;;
	esac
}

# ui_interrupted CODE : either UI may be there now, or both, but never neither.
ui_interrupted() {
	trap '' HUP INT TERM PIPE
	printf 'install.sh: error: interrupted while changing the UI. Run this installer again to finish.\n' >&2
	exit "$1"
}

# ui_step : install or remove the herdr app plugin. The programs are final by
# now, so a failure is reported at the end and changes nothing else.
ui_step() {
	[ "$plugin" = yes ] || [ "$chosen$has_plugin" = 1yes ] || return 0
	trap 'ui_interrupted 129' HUP
	trap 'ui_interrupted 130' INT
	trap 'ui_interrupted 143' TERM
	if [ "$plugin" = yes ]; then
		say "Installing the herdr app plugin..."
		if ! "$dir/mobius" herdr install </dev/null; then
			ui_error="installing the herdr app plugin failed. Fix the error above, then run this installer again or \"mobius herdr install\"."
			[ "$has_window" = no ] || ui_error="$ui_error The desktop window was kept."
		elif [ "$chosen$has_window" = 1yes ]; then
			if rm -f "$dir/mobius-desktop"; then
				say "Removed the desktop window."
			else
				ui_error="could not remove $dir/mobius-desktop; delete it by hand."
			fi
		fi
	elif remove_plugin; then
		say "Removed the herdr app plugin."
	else
		ui_error="could not remove the herdr app plugin; check the permissions of $app_dir/mods, then run this installer again or \"mobius herdr uninstall\"."
	fi
}

# same_file A B : also true through links. The inode number alone could match
# across file systems, so the contents must match too.
same_file() {
	[ "$1" = "$2" ] && return 0
	inode_a=$(ls -diL "$1" 2>/dev/null) || return 1
	inode_b=$(ls -diL "$2" 2>/dev/null) || return 1
	[ "${inode_a%"$1"}" = "${inode_b%"$2"}" ] && cmp -s "$1" "$2"
}

post_checks() {
	command -v claude >/dev/null 2>&1 || warn "'claude' was not found on PATH. Install Claude Code and sign in before using the outer loop."
	command -v gh >/dev/null 2>&1 || warn "'gh' was not found on PATH. Install the GitHub CLI and run 'gh auth login' before using GitHub sources."

	if [ "$window" = yes ] && [ "$os" = linux ] && command -v ldd >/dev/null 2>&1; then
		missing=$(ldd "$dir/mobius-desktop" </dev/null 2>&1 | awk '/not found/ { printf "%s ", $1 }')
		if [ -n "$missing" ]; then
			warn "the desktop window is missing libraries: $missing"
			say "  Debian/Ubuntu: sudo apt install libgtk-3-0 libwebkit2gtk-4.1-0"
			say "  Fedora:        sudo dnf install gtk3 webkit2gtk4.1"
			say "  Arch:          sudo pacman -S gtk3 webkit2gtk-4.1"
		fi
	fi

	case ":$PATH:" in
	*":$dir:"*) ;;
	*)
		warn "$dir is not on your PATH."
		say "  Add it with: export PATH=\"$dir:\$PATH\"   (put that line in your shell profile)"
		;;
	esac

	other=$(command -v mobius 2>/dev/null) || other=""
	if [ -n "$other" ] && ! same_file "$other" "$dir/mobius"; then
		warn "another mobius at $other comes first on PATH and will run instead of $dir/mobius. Remove it or put $dir earlier on PATH."
	fi
}

# runs_mobius_mcp FILE : true when a JSON object in FILE has a "command" that is
# mobius and "args" that start with "mcp", in any order and layout.
#
# Splitting the input at double quotes gives text outside and inside strings in
# turn. Only text outside strings has structure, so quoted JSON is not mistaken
# for an entry, and a file of many megabytes takes about a second.
runs_mobius_mcp() {
	LC_ALL=C awk '
		BEGIN { RS = "\""; depth = 0 }
		# A string value ended at the current position.
		function value(s) {
			if (kind[depth] == "{" && key[depth] == "command" && s ~ /^(.*\/)?mobius$/)
				command[depth] = 1
			if (kind[depth] == "[" && first[depth] && s == "mcp" && kind[depth - 1] == "{" && key[depth - 1] == "args")
				args[depth - 1] = 1
		}
		in_string {
			n = length($0)
			slashes = 0
			while (slashes < n && substr($0, n - slashes, 1) == "\\") slashes++
			# Longer than any path: remember only that it is not a match.
			if (length(str) + n > 8192) { str = "x"; long = 1 }
			else if (!long) str = str $0
			if (slashes % 2) { if (!long) str = str "\""; next }
			in_string = 0
			have = 1
			next
		}
		{
			n = length($0)
			for (i = 1; i <= n; i++) {
				c = substr($0, i, 1)
				if (c == ":") { key[depth] = str; have = 0; continue }
				if (!index("{}[],", c)) continue
				if (have) { value(str); have = 0 }
				if (c == "{" || c == "[") {
					depth++
					kind[depth] = c; key[depth] = ""; first[depth] = 1
					command[depth] = 0; args[depth] = 0
				} else if (c == ",") {
					first[depth] = 0
				} else {
					if (command[depth] && args[depth]) found = 1
					command[depth] = 0; args[depth] = 0
					if (depth > 0) depth--
				}
			}
			in_string = 1
			str = ""
			long = 0
		}
		END { exit !found }
	' "$1" 2>/dev/null
}

# wiring_remaining : prints the files whose hooks or MCP servers still run mobius.
# These are the files that "mobius init" writes, itself or through claude.
wiring_remaining() {
	[ -n "${HOME:-}" ] || return 0
	for f in "$HOME/.claude/settings.json" "$HOME/.gemini/config/hooks.json"; do
		if [ -f "$f" ] && grep -Eq 'mobius(\\?")? hook --harness' "$f" 2>/dev/null; then
			printf '%s\n' "$f"
		fi
	done
	for f in "$HOME/.claude.json" "$HOME/.gemini/config/mcp_config.json" "$HOME/.gemini/antigravity/mcp_config.json"; do
		if [ -f "$f" ] && runs_mobius_mcp "$f"; then
			printf '%s\n' "$f"
		fi
	done
}

uninstall_all() {
	remaining=$(wiring_remaining)
	if [ -n "$remaining" ]; then
		printf 'install.sh: error: these files still run mobius as a hook or MCP server, which would break once it is removed:\n' >&2
		printf '%s\n' "$remaining" | sed 's/^/  /' >&2
		printf 'Run "mobius init --uninstall-hooks" first and remove any entry it leaves by hand, then run this again. Nothing was removed.\n' >&2
		exit 1
	fi

	detect_plugin
	if [ "$has_plugin" = yes ]; then
		remove_plugin ||
			die "could not remove the herdr app plugin; the programs were left in place. Check the permissions of $app_dir/mods and run again."
		say "Removed the herdr app plugin."
	fi
	if [ ! -e "$dir/mobius" ] && [ ! -e "$dir/mobius-desktop" ]; then
		[ "$has_plugin" = yes ] || say "Nothing to remove in $dir."
		return
	fi

	if [ -x "$dir/mobius" ]; then
		say "Removing the background service..."
		"$dir/mobius" service uninstall </dev/null ||
			die "could not remove the background service; the programs were left in place. Fix the error above and run again."
	fi
	rm -f "$dir/mobius" "$dir/mobius-desktop" || die "could not remove the programs from $dir. Check the folder's permissions."
	say "Removed mobius and mobius-desktop from $dir. Your data in ~/.mobius was kept."
}

main() {
	parse_args "$@"
	trap cleanup EXIT
	trap 'exit 129' HUP
	trap 'exit 130' INT
	trap 'exit 143' TERM
	# Some shells skip the EXIT trap when a write to a closed output kills them.
	trap 'exit 141' PIPE
	set_install_dir

	if [ "$do_uninstall" = 1 ]; then
		uninstall_all
		return 0
	fi

	detect_system
	need_tools
	decide_ui
	set_source
	resolve_version
	install_all
	service_steps
	post_checks
	ui_step

	if [ "$svc_failed" = 1 ]; then
		printf 'install.sh: error: the programs are installed in %s but the background service is not. Fix the error above, then run "mobius service install".\n' "$dir" >&2
	fi
	if [ -n "$ui_error" ]; then
		printf 'install.sh: error: %s\n' "$ui_error" >&2
	fi
	[ "$svc_failed" = 0 ] && [ -z "$ui_error" ] || exit 1

	say "Done. UI: $(ui_name)."
	[ "$window" = no ] || say "Open the window with 'mobius-desktop'."
	[ "$plugin" = no ] || say "Open the board in the herdr app from its command palette (ctrl-shift-p): type \"mobius\"."
	if [ "$window$plugin" = nono ]; then
		say "Start the daemon with 'mobius outer'; it prints the dashboard address (default http://127.0.0.1:7745)."
		say "To keep it running in the background, run 'mobius service install'."
	else
		say "Start the daemon with 'mobius outer', or run 'mobius service install' to keep it running in the background."
	fi
	say "To switch the UI, run this installer again."
}

main "$@"
