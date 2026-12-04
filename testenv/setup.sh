#!/bin/bash
# RouteVolley 簡易テスト環境（設計書14章）
#
# network namespace「rv-dut」の中で FRRouting を疑似DUTとして動かし、
# テスタ（ルート名前空間）と veth ペアで接続する。
#
#   テスタ rvA (192.0.2.1/30, 2001:db8:a::1/64)  ── dutA (192.0.2.2, 2001:db8:a::2)  ┐
#                                                                                 FRR (AS65000)
#   テスタ rvB (198.51.100.1/30, 2001:db8:b::1/64) ── dutB (198.51.100.2, 2001:db8:b::2) ┘
#
# veth上のAF_XDPはコピーモードになるため、この環境は機能の確認用（10万経路程度まで）。
#
# 使い方: sudo testenv/setup.sh up | down | status
# 必要なもの: iproute2、frr（apt install frr）
set -euo pipefail

NS=rv-dut
FRRNS=rvdut
FRRDIR=/etc/frr/$FRRNS
RUNDIR=/var/run/frr/$FRRNS
FRRBIN=${FRRBIN:-/usr/lib/frr}
LOCAL_AS=${LOCAL_AS:-65001}
DUT_AS=${DUT_AS:-65000}
A4=${A4:-192.0.2}        # ポートA側 /30 の先頭3オクテット（.1 テスタ、.2 DUT）
B4=${B4:-198.51.100}     # ポートB側

need() { command -v "$1" >/dev/null || { echo "$1 が見つかりません（$2）" >&2; exit 1; }; }

up() {
  need ip "apt install iproute2"
  [ -x "$FRRBIN/zebra" ] || { echo "FRRouting が見つかりません（apt install frr）" >&2; exit 1; }
  if ip netns list | grep -qw "$NS"; then echo "既に作成済みです（先に down してください）" >&2; exit 1; fi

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
  echo "テスト環境を作成しました。"
  echo "  システム設定: testenv/config.yaml（ports.a=rvA、ports.b=rvB）"
  echo "  試験設定例:   testenv/test-frr.json"
  echo "  BGPの確認:    sudo testenv/setup.sh status"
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
  echo "テスト環境を削除しました。"
}

status() {
  ip -br addr show rvA 2>/dev/null || echo "rvA がありません"
  ip -br addr show rvB 2>/dev/null || echo "rvB がありません"
  ip netns exec "$NS" vtysh -N "$FRRNS" -c "show bgp summary" || true
  ip netns exec "$NS" sh -c 'echo "DUTのFIB: IPv4 $(ip -4 route | wc -l) 経路、IPv6 $(ip -6 route | wc -l) 経路"'
}

case "${1:-}" in
  up) up ;;
  down) down ;;
  status) status ;;
  *) echo "使い方: sudo $0 up | down | status" >&2; exit 2 ;;
esac
