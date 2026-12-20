#!/bin/sh
# Installs, updates or removes RouteVolley on this machine.
#   sudo ./install.sh               install or update
#   sudo ./install.sh --uninstall   remove the programs and the systemd unit
# The configuration and the data (accounts, results) are never overwritten or
# deleted, and the service is never enabled, started or restarted here.
set -eu

bindir=/usr/local/bin
unitdir=/usr/local/lib/systemd/system # changes made with "systemctl edit" go to /etc and are kept
confdir=/etc/routevolley
datadir=/var/lib/routevolley

die() {
	echo "install.sh: $*" >&2
	exit 1
}
usage() { echo "usage: sudo ./install.sh [--uninstall]"; }
has_systemd() { [ -d /run/systemd/system ] && command -v systemctl >/dev/null; }
# $1 = is-active or is-enabled
service() { has_systemd && systemctl --quiet "$1" routevolley.service 2>/dev/null; }

mode=install
case "${1:-}" in
"") ;;
--uninstall) mode=uninstall ;;
-h | --help) usage && exit 0 ;;
*) usage >&2 && exit 2 ;;
esac
[ $# -le 1 ] || { usage >&2 && exit 2; }

[ "$(uname -s)" = Linux ] || die "RouteVolley runs on Linux only"
[ "$(id -u)" = 0 ] || die "run it as root (sudo ./install.sh)"

if [ $mode = uninstall ]; then
	# Stopping the service would abort a running test, so leave that to the user.
	if service is-active; then
		die "the service is running. Stop it first: sudo systemctl disable --now routevolley"
	fi
	if service is-enabled; then systemctl disable routevolley.service; fi
	rm -f "$bindir/routevolley" "$bindir/probe-bench" "$unitdir/routevolley.service"
	if has_systemd; then systemctl daemon-reload; fi
	echo "Removed RouteVolley. The configuration ($confdir) and the data ($datadir) are kept."
	echo "Addresses and VLANs set on the test ports also stay until the next reboot."
	exit 0
fi

# In the release archive this script is next to bin/; in the repository it is in deploy/.
dir=$(cd "$(dirname "$0")" && pwd)
[ -d "$dir/bin" ] || dir=$(dirname "$dir")
for f in bin/routevolley bin/probe-bench deploy/config.example.yaml deploy/routevolley.service; do
	[ -f "$dir/$f" ] || die "$dir/$f not found"
done
version=$("$dir/bin/routevolley" version) || die "bin/routevolley does not run on this machine ($(uname -m))"

install -d "$bindir" "$unitdir"
install -m 0755 "$dir/bin/routevolley" "$dir/bin/probe-bench" "$bindir/"
install -m 0644 "$dir/deploy/routevolley.service" "$unitdir/routevolley.service"
[ -d "$confdir" ] || install -d "$confdir"
[ -d "$datadir" ] || install -d "$datadir"
new=no
if [ ! -e "$confdir/config.yaml" ]; then
	install -m 0644 "$dir/deploy/config.example.yaml" "$confdir/config.yaml"
	new=yes
fi
if has_systemd; then systemctl daemon-reload; fi

echo "Installed $version in $bindir."
if [ $new = no ]; then
	echo "Kept the existing $confdir/config.yaml."
	if service is-active; then
		echo "The service still runs the previous version. Restart it when no test is running:"
		echo "  sudo systemctl restart routevolley"
	fi
	exit 0
fi
cat <<EOF

Next steps:
  1. Set the interfaces of ports A and B in $confdir/config.yaml (never the management interface)
  2. Create the first admin:      sudo routevolley user add -admin NAME
  3. Set the port addresses:      sudo routevolley port set a -ipv4 ADDRESS/LENGTH -ipv6 ADDRESS/LENGTH   (and b)
  4. Start the Web UI:            sudo systemctl enable --now routevolley
     Certificate fingerprint:     sudo journalctl -u routevolley
EOF
