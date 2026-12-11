#!/bin/bash
# RouteVolley test environment (design document ch.14)
#
# Runs FRRouting as a pseudo DUT in the network namespace "rv-dut" and
# connects it to the tester (root namespace) with veth pairs.
#
#   tester rvA (192.0.2.1/30, 2001:db8:a::1/64)  ── dutA (192.0.2.2, 2001:db8:a::2)  ┐
#                                                                                 FRR (AS65000)
#   tester rvB (198.51.100.1/30, 2001:db8:b::1/64) ── dutB (198.51.100.2, 2001:db8:b::2) ┘
#
# AF_XDP on veth runs in copy mode, so this environment is for functional checks (up to about 100,000 routes).
#
# Usage: sudo testenv/setup.sh up | down | status
# Requires: iproute2, frr (apt install frr)
set -euo pipefail

NS=rv-dut
FRRNS=rvdut
FRRDIR=/etc/frr/$FRRNS
RUNDIR=/var/run/frr/$FRRNS
FRRBIN=${FRRBIN:-/usr/lib/frr}
LOCAL_AS=${LOCAL_AS:-65001}
DUT_AS=${DUT_AS:-65000}
A4=${A4:-192.0.2}        # first 3 octets of the port A side /30 (.1 tester, .2 DUT)
B4=${B4:-198.51.100}     # port B side

need() { command -v "$1" >/dev/null || { echo "$1 not found ($2)" >&2; exit 1; }; }

up() {
  need ip "apt install iproute2"
  [ -x "$FRRBIN/zebra" ] || { echo "FRRouting not found (apt install frr)" >&2; exit 1; }
  if ip netns list | grep -qw "$NS"; then echo "Already set up (run down first)" >&2; exit 1; fi

  ip netns add "$NS"
  ip link add rvA type veth peer name dutA
  ip link add rvB type veth peer name dutB
  ip link set dutA netns "$NS"
  ip link set dutB netns "$NS"

  ip addr add "$A4.1/30" dev rvA
  ip -6 addr add 2001:db8:a::1/64 dev rvA nodad
  ip addr add "$B4.1/30" dev rvB
  ip -6 addr add 2001:db8:b::1/64 dev rvB nodad
  ip link set rvA up
  ip link set rvB up

  ip netns exec "$NS" ip link set lo up
  ip netns exec "$NS" ip addr add "$A4.2/30" dev dutA
  ip netns exec "$NS" ip -6 addr add 2001:db8:a::2/64 dev dutA nodad
  ip netns exec "$NS" ip addr add "$B4.2/30" dev dutB
  ip netns exec "$NS" ip -6 addr add 2001:db8:b::2/64 dev dutB nodad
  ip netns exec "$NS" ip link set dutA up
  ip netns exec "$NS" ip link set dutB up
  ip netns exec "$NS" sysctl -qw net.ipv4.ip_forward=1
  ip netns exec "$NS" sysctl -qw net.ipv6.conf.all.forwarding=1
  ip netns exec "$NS" sysctl -qw net.ipv4.conf.all.rp_filter=0

  mkdir -p "$FRRDIR" "$RUNDIR"
  cat > "$FRRDIR/zebra.conf" <<EOF
hostname rv-dut
log syslog informational
EOF
  cat > "$FRRDIR/bgpd.conf" <<EOF
hostname rv-dut
log syslog informational
router bgp $DUT_AS
 bgp router-id $A4.2
 no bgp ebgp-requires-policy
 no bgp default ipv4-unicast
 neighbor $A4.1 remote-as $LOCAL_AS
 neighbor 2001:db8:a::1 remote-as $LOCAL_AS
 address-family ipv4 unicast
  neighbor $A4.1 activate
 exit-address-family
 address-family ipv6 unicast
  neighbor 2001:db8:a::1 activate
 exit-address-family
EOF
  chown -R frr:frr "$FRRDIR" "$RUNDIR" 2>/dev/null || true
  ip netns exec "$NS" "$FRRBIN/zebra" -d -N "$FRRNS" -f "$FRRDIR/zebra.conf" -i "$RUNDIR/zebra.pid"
  ip netns exec "$NS" "$FRRBIN/bgpd" -d -N "$FRRNS" -f "$FRRDIR/bgpd.conf" -i "$RUNDIR/bgpd.pid"
  echo "Test environment created."
  echo "  System configuration: testenv/config.yaml (ports.a=rvA, ports.b=rvB)"
  echo "  Example test:         testenv/test-frr.json"
  echo "  BGP status:           sudo testenv/setup.sh status"
}

down() {
  for d in bgpd zebra; do
    if [ -f "$RUNDIR/$d.pid" ]; then kill "$(cat "$RUNDIR/$d.pid")" 2>/dev/null || true; fi
  done
  sleep 1
  ip link del rvA 2>/dev/null || true
  ip link del rvB 2>/dev/null || true
  ip netns del "$NS" 2>/dev/null || true
  rm -rf "$RUNDIR"
  echo "Test environment removed."
}

status() {
  ip -br addr show rvA 2>/dev/null || echo "rvA does not exist"
  ip -br addr show rvB 2>/dev/null || echo "rvB does not exist"
  ip netns exec "$NS" vtysh -N "$FRRNS" -c "show bgp summary" || true
  ip netns exec "$NS" sh -c 'echo "DUT FIB: IPv4 $(ip -4 route | wc -l) routes, IPv6 $(ip -6 route | wc -l) routes"'
}

case "${1:-}" in
  up) up ;;
  down) down ;;
  status) status ;;
  *) echo "Usage: sudo $0 up | down | status" >&2; exit 2 ;;
esac
