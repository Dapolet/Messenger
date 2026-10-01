#!/bin/bash
#
# Installs (or removes) the LaunchAgent that starts `pnpm dev:web` when Docker
# comes up. See dev-web-autostart.sh for why the web dev server is a launchd job
# and not a container.
#
#   scripts/install-dev-autostart.sh            install or reinstall
#   scripts/install-dev-autostart.sh --uninstall
#
# The plist is generated rather than committed with a hardcoded path, because
# launchd expands no variables and no globs: a checked-in plist can only ever be
# correct for whoever wrote it. Regenerating is the whole install step.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
LABEL="com.bloom.devweb"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
UID_NUM="$(id -u)"

if [[ "${1:-}" == "--uninstall" ]]; then
	launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
	rm -f "$PLIST"
	echo "removed $PLIST"
	exit 0
fi

mkdir -p "$HOME/Library/LaunchAgents"

# The PATH of whatever shell ran this script, captured into the plist. This is not
# optional polish: a launchd job starts with launchd's own default PATH, which on
# macOS is just /usr/bin:/bin:/usr/sbin:/sbin. Everything the script needs lives
# outside it — Homebrew's docker, and pnpm/node under an nvm version directory —
# so without this the agent silently never gets past its first wait loop and the
# failure looks like Docker being slow rather than `docker` not existing.
#
# The cost is that a PATH change (switching nvm versions, adding a tool) is not
# picked up: re-run this script afterwards.
JOB_PATH="$PATH"

# The heredoc is quoted so nothing is expanded except the substitutions made
# explicitly below; $PATH and friends inside the plist have to reach launchd
# intact, because a launchd job does not inherit the login shell's environment.
cat >"$PLIST" <<PLIST_TEMPLATE
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>$LABEL</string>

	<key>ProgramArguments</key>
	<array>
		<string>/bin/bash</string>
		<string>$REPO_ROOT/scripts/dev-web-autostart.sh</string>
	</array>

	<key>WorkingDirectory</key>
	<string>$REPO_ROOT</string>

	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>$JOB_PATH</string>
	</dict>

	<!-- At login, not at install time: the point is to start alongside Docker,
	     and Docker itself is still coming up at this point. The script waits for
	     the engine rather than assuming it. -->
	<key>RunAtLoad</key>
	<true/>

	<!-- Deliberately absent (defaults to false). With KeepAlive, launchd would
	     respawn the job after Vite exits, and since the agent is bound to 5173
	     the replacement would fail on the occupied port and respawn again — a
	     crash loop that hides the real error. A dev server you stopped by hand
	     should stay stopped; use `launchctl kickstart` to bring it back. -->
	<key>KeepAlive</key>
	<false/>

	<key>StandardOutPath</key>
	<string>/tmp/bloom-dev-web.log</string>
	<key>StandardErrorPath</key>
	<string>/tmp/bloom-dev-web.err.log</string>
</dict>
</plist>
PLIST_TEMPLATE

# bootout first: re-installing over a loaded agent leaves the old definition
# running, so the change appears not to take effect until the next login.
launchctl bootout "gui/$UID_NUM/$LABEL" 2>/dev/null || true
launchctl bootstrap "gui/$UID_NUM" "$PLIST"

echo "installed $PLIST"
echo "logs: /tmp/bloom-dev-web.log (stderr: /tmp/bloom-dev-web.err.log)"
echo
echo "  status    launchctl print gui/$UID_NUM/$LABEL | head -20"
echo "  restart   launchctl kickstart -k gui/$UID_NUM/$LABEL"
echo "  stop      launchctl bootout gui/$UID_NUM/$LABEL"
echo "  uninstall $0 --uninstall"