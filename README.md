# RouteVolley

日本語: [README.ja.md](README.ja.md)

RouteVolley is a test tool that measures a router's (DUT's) **BGP route learning performance (data-plane convergence time)**.
It advertises up to 2 million routes to the DUT over eBGP in one burst, keeps sending UDP probes to every prefix once per second,
and uses the time each prefix first receives a probe to find out how long it takes until the DUT can actually forward traffic to it.
The method follows the ideas of [RFC 7747](https://www.rfc-editor.org/rfc/rfc7747).

```
              Port B (send)                       Port A (BGP + receive)
 Tester ──── probes ────▶  DUT  ──── probes ────▶ Tester
                            ▲
                            └──── BGP UPDATE (up to 2M routes) ──── Tester
```

- A single Go binary for Linux (Ubuntu 24.04) with the Web UI embedded
- IPv4 / IPv6 unicast, eBGP, 4-octet AS numbers, MP-BGP, Extended Message (RFC 8654)
- Probes are sent and received with AF_XDP (zero-copy / copy mode); falls back to AF_PACKET where AF_XDP is not available
- Web UI to configure, start and stop tests, follow progress (every second), view results and compare past results (charts by Apache ECharts)
- Results can be exported as CSV / JSON
- Route injection (F-18): advertises up to 2 million routes to the DUT and holds them until you stop, with no traffic and no measurement
- Login with local accounts (admin / user), temporary accounts with expiry dates, API tokens, an operation log, and HTTPS (F-19)
- Port settings (F-20): the VLAN and the IPv4/IPv6 addresses of ports A and B are set by RouteVolley from the Web UI, the API or the command line
- The Web UI and the command-line tools are available in English (default) and Japanese

> **Status:** Phases 1–4 of the design document, route injection (F-18), login with accounts (F-19) and port settings (F-20) are implemented. After the first version, some parts that had been written from scratch
> (loading the XDP program, YAML, WebSocket, charts) were replaced with the libraries named in the design document.
> Functions have been checked on Ubuntu 24.04 (kernel 6.8), and tests with up to 1 million routes against a real router at 1 Gbit/s (Intel X550, zero-copy).
> The extensions F-13 to F-17 are planned. See [CHANGELOG.md](CHANGELOG.md) for the known limitations.

## Requirements

| Item | Details |
| --- | --- |
| OS | Ubuntu 24.04 LTS (Linux kernel 6.8) |
| Privileges | root (or CAP_NET_ADMIN, CAP_NET_RAW, CAP_BPF, CAP_SYS_ADMIN, CAP_NET_BIND_SERVICE) |
| NIC | NICs with AF_XDP zero-copy support are recommended (Intel E810/X710, NVIDIA ConnectX-5 or later, etc.). Ports A and B on separate physical ports, 10G or faster |
| Hardware (guideline) | 8 or more CPU cores, 16 GB or more memory |
| Build | Go 1.25 or later (the Go in Ubuntu 24.04's apt is too old; install it from https://go.dev/dl/. Go modules are fetched automatically). Node.js (npm) only if you change the Web UI |

## Build and install

To use a release (Linux on x86-64), download the archive and `SHA256SUMS` from [Releases](https://github.com/kt-yamaguchi/RouteVolley/releases). Nothing needs to be built:

```sh
sha256sum -c SHA256SUMS
tar xzf routevolley-0.1.0-linux-amd64.tar.gz && cd routevolley-0.1.0-linux-amd64
sudo install -m 0755 bin/routevolley bin/probe-bench /usr/local/bin/
sudo install -d /etc/routevolley /var/lib/routevolley
sudo install -m 0644 deploy/config.example.yaml /etc/routevolley/config.yaml   # first installation only: overwrites the file
```

To build from source:

```sh
make build          # bin/routevolley, bin/probe-bench, bin/fakedut
sudo make install   # installs to /usr/local/bin and /etc/routevolley/config.yaml (example)
```

The built Web UI (`web/dist`) is committed to the repository, so Go alone is enough to build.
When you change `web/src` (TypeScript) or `web/static`, or change dependencies (Go or npm), run `npm ci` once in `web` and then rebuild `web/dist` with `make web`.
TypeScript does the type checking and esbuild bundles everything into one file. The same step collects the licenses of the third-party software in the binary into `web/dist/THIRD_PARTY_LICENSES.txt`.

You can also develop on macOS. Packet I/O (AF_XDP / AF_PACKET) and fakedut are Linux-only, so on macOS use `go vet ./...` and `go test ./...` to check the other parts (BGP, test settings, results, API, Web UI). `make build` is for Linux.
`routevolley serve` runs on macOS for the Web UI and for viewing results, but it cannot run tests.

To run it under systemd, use `deploy/routevolley.service`.

## Usage

### 1. Prepare the tester

The system configuration (`/etc/routevolley/config.yaml`) names the interfaces of ports A and B and the CPUs to use. See `deploy/config.example.yaml` for an example.

```yaml
web:
  listen: "0.0.0.0:8080"   # HTTPS (see "Accounts and login")
data_dir: "/var/lib/routevolley"
ports:
  a: { ifname: "ens1f0", xdp_mode: "auto", queues: 0 }   # 0 = all queues
  b: { ifname: "ens1f1", xdp_mode: "auto", queues: 0 }
cpu:
  tx_cores: [2, 3]
  rx_cores: [4, 5]
```

RouteVolley sets the VLAN and the addresses of ports A and B itself (see "Port settings (F-20)"). Before the first start:

- Take the two ports out of netplan / systemd-networkd (delete their entries from `/etc/netplan/*.yaml` and run `sudo netplan apply`), so that they do not overwrite the port settings. RouteVolley never edits netplan, and warns if systemd-networkd still manages a port
- Do not use the management interface as port A or B. RouteVolley refuses to start if a port has a default route or the Web UI listen address
- Addresses already on the ports (for example set with `ip addr add` for an earlier version) are taken over at the first start. Otherwise, set them on "Port settings" or with `routevolley port set`

### 2. Prepare the DUT (prerequisites in chapter 2 of the design document)

- There must be **no default route or aggregate route** that covers the test prefixes. If there is one, the pre-check detects it and the test does not start
- Routes learned from the eBGP peer on the port A side must go into the FIB as they are (not dropped by filters or maximum-prefix)
- The DUT must accept probes on the port B side interface and route them
- **No address of the DUT itself** (interface or loopback addresses) may fall inside the test prefixes. Probes to such an address end at the DUT and never come back to port A, so that prefix stays unreached. The pre-check cannot detect this, because those probes do not come back before the routes are advertised either

### 3. Test from the Web UI

```sh
sudo routevolley serve -c /etc/routevolley/config.yaml
```

Open `https://<tester>:8080/` in a browser, log in (see "Accounts and login" for the first admin), save the settings on "Test settings", and start the test on "Run test".
A test goes through Idle → Preparing → Waiting for BGP → Pre-check → Measuring → Finishing.
While measuring, a chart of the reached prefixes is updated every second. When the test ends, "Results" shows the details, exports CSV/JSON, and overlays several results with "Compare".
On the result detail and comparison charts you can zoom the time axis with the mouse wheel or the slider below the chart. The buttons at the top right zoom into a selected range, reset the view and save the chart as PNG.

The Web UI starts in English. Switch to Japanese with "English / 日本語" at the bottom of the side menu. The page switches at once without reloading, and the browser remembers the choice (localStorage). The browser's language setting is not used.
Dates are shown as `YYYY-MM-DD HH:mm:ss` (local time), numbers with thousands separators, and durations in ms / s.

### 4. Test from the command line (phase 3)

```sh
sudo routevolley run -c /etc/routevolley/config.yaml -t test.json     # test settings file
sudo routevolley run -c /etc/routevolley/config.yaml -profile MX204   # saved profile
sudo routevolley run -c /etc/routevolley/config.yaml                  # current settings saved from the Web UI
```

An example of test settings is `testenv/test-frr.json`. The exit code is 0 if every prefix was reached, otherwise 1.

The output is in English. Add `-lang ja` for Japanese (`routevolley run -lang ja ...`, `routevolley -lang ja` for the usage). The same option works with `serve`, `version` and `probe-bench`.

### 5. Performance check tool (phase 1)

Without BGP, sends probes from port B at the given rate and receives and counts them on port A.

```sh
# Ports connected back to back, IPv4 at 2 million packets/s for 60 seconds
sudo probe-bench -tx ens1f1 -rx ens1f0 -family 4 -rate 2000000 -duration 60 -tx-cores 2,3 -rx-cores 4,5
# IPv6
sudo probe-bench -tx ens1f1 -rx ens1f0 -family 6 -rate 2000000 -duration 60 -tx-cores 2,3 -rx-cores 4,5
# Through a DUT: give the DUT's port B side MAC with -dst-mac (the DUT needs routes to the destination prefixes)
```

It shows the send and receive rates every second and ends with a verdict: "PASS (no drops, no late transmission)" or "FAIL". Add `-lang ja` for Japanese output.

### 6. Route injection (F-18)

Route injection advertises routes to the DUT over port A's BGP sessions and keeps them there until you press Stop,
for example to fill the DUT with a table of Internet size or to look at how the DUT handles the routes and their attributes.
It sends no traffic and measures nothing; no results or logs are saved. Port B, probes and XDP are not used.
Route injection and convergence tests cannot run at the same time: each refuses to start while the other is running, and says why.

> **Caution:** the injected routes use real Internet addresses (1.0.0.0, 2400:: and so on).
> Use a setup where they cannot leak from the DUT to the Internet or to other routers.

In the Web UI, open "Route injection" in the side menu. Settings, Start / Stop and the status (updated every second) are on one page:
the state, each BGP session, routes advertised / configured, time to send all UPDATEs, elapsed time, UPDATEs received from the DUT and the last error.
"Routes to inject" shows the address range, the share of the address space and the prefix lengths of each family, and the AS_PATH that will be sent, before you start.
"Save settings" stores the settings as the current injection settings (`<data_dir>/inject.json`; there are no profiles), and "Check" only validates them.

States: Stopped → Waiting for BGP → Advertising → Advertised (holding) → Stopping → Stopped.
All UPDATEs are built in advance and sent as fast as the DUT accepts them. While holding, the sessions are kept up with KEEPALIVE.
If the sessions do not come up within 3 minutes, the settings are wrong, or a session goes down, injection stops, the reason is shown and the state returns to Stopped
(it does not reconnect). When one of two sessions (IPv4 and IPv6) goes down, the stop action is applied to the other one.
Stopping while advertising cuts the UPDATE stream at a message boundary and then applies the stop action to all configured routes.

| Setting | Default | Notes |
| --- | --- | --- |
| Address family | IPv4 and IPv6 | `ipv4` / `ipv6` / `both` |
| BGP | local AS 65001, DUT AS 65000, active, hold 90 s, keepalive 30 s, Extended Message auto, separate sessions | Same items as the test settings. The router ID is required |
| Port A addresses | — | Not part of the injection settings: taken from the port settings (see "Port settings (F-20)"). Used as NEXT_HOP (IPv6: the global address) |
| Routes (per family) | 100,000 each, increment, start 1.0.0.0 / 2400:: | Up to 2,000,000 in total |
| Generation | Increment | **Increment:** /24 (IPv4) or /48 (IPv6) prefixes back to back from the start address, which must be on that boundary. **Internet distribution:** prefix lengths in the ratio of the Internet routing table |
| Min / max prefix length | /16–/24 (IPv4), /29–/48 (IPv6) | Internet distribution only. Allowed: /8–/32, /16–/64 |
| Community | — | `AS:value` or `no-export` / `no-advertise` / `no-export-subconfed`, up to 32 |
| Large community | — | `global:local1:local2` (RFC 8092), up to 32 |
| Additional AS path | — | Up to 254 AS numbers sent after the local AS (which always comes first). 4-octet AS numbers are allowed (AS4_PATH is added when the DUT does not support them). Repeat a number to prepend |
| When stopping | Withdraw, then close | `withdraw`: withdraw all routes, then Cease. `close`: Cease right away |

ORIGIN is always IGP. All routes carry the same attributes.

Internet distribution: the number of routes per prefix length is apportioned from a table of the Internet routing table
(`internal/routegen/dist.go`, with its source and date) by the largest remainder method; lengths outside the min/max range are added to the min or max.
The order of the routes is shuffled with a fixed seed (the same settings always give the same routes), and each prefix is placed in the lowest free aligned block from the start address
(gaps left by alignment are filled by later, longer prefixes). IPv4 skips 0.0.0.0/8, 127.0.0.0/8 and 224.0.0.0/3; IPv6 routes must stay inside 2000::/3.
If the routes do not fit, the error says how many fit and how much of the space they need, before anything is sent.

Example settings (`inject.json`, the same format as `GET /api/inject/config`):

```json
{
  "family": "both",
  "bgp": {"local_as": 65001, "peer_as": 65000, "peer4": "192.0.2.2", "peer6": "2001:db8:a::2", "router_id": "192.0.2.1"},
  "ipv4": {"count": 900000, "method": "internet", "start": "1.0.0.0", "min_len": 16, "max_len": 24},
  "ipv6": {"count": 200000, "method": "internet", "start": "2400::", "min_len": 29, "max_len": 48},
  "attrs": {"communities": "65001:100 no-export", "large_communities": "65001:1:2", "as_path": "65010 4200000000"},
  "stop": "withdraw"
}
```

From the command line:

```sh
sudo routevolley inject -c /etc/routevolley/config.yaml                 # current injection settings saved from the Web UI
sudo routevolley inject -c /etc/routevolley/config.yaml -f inject.json  # settings file
```

It prints the address ranges and the AS_PATH, then the events (session up, advertisement done, …). Press Ctrl-C to run the stop action
(press it again to quit without finishing it). The exit code is 1 if injection stopped because of an error. Add `-lang ja` for Japanese.
The port A interface comes from the system configuration (`-c`) and its addresses from the port settings; the BGP settings come from the injection settings.

## Port settings (F-20)

RouteVolley manages the VLAN and the addresses of ports A and B. Tests and route injection take the tester's addresses from these port settings;
the test settings keep only the DUT side (gateways and BGP peers). Admins and users can both change the port settings, and every change is written to the operation log.

| Item | Values |
| --- | --- |
| VLAN | None (untagged) or 1–4094. With a VLAN, the addresses go on the VLAN subinterface `<interface>.<VLAN ID>` (for example `ens1f0.100`), which RouteVolley creates |
| IPv4 | One address with prefix length, or none |
| IPv6 | One global address with prefix length, or none. The IPv6 link-local address is left as it is |

The interface names come from the system configuration and are only shown.

### Changing the port settings

"Port settings" in the side menu shows the settings of each port next to the actual state of the interfaces (addresses, link, speed, MAC, rx-vlan-offload) and lists any differences.
"Apply" asks for confirmation (communication on the port may be interrupted briefly), applies the settings at once and shows what was changed.
From the command line, for example when the Web UI cannot be reached:

```sh
sudo routevolley port show -c /etc/routevolley/config.yaml
sudo routevolley port set -c /etc/routevolley/config.yaml a -ipv4 192.0.2.1/30 -ipv6 2001:db8:a::1/64
sudo routevolley port set -c /etc/routevolley/config.yaml b -vlan 200 -ipv6 none
```

Options that are not given keep their values; `none` removes the VLAN or the address.
While a test or route injection is running, the port settings cannot be changed (the Apply buttons are disabled, the API returns 409 and the CLI reports an error).

Applying the settings of a port:

- removes every other IPv4 and IPv6 address (except the IPv6 link-local address) and adds the configured ones (IPv6 without duplicate address detection)
- creates or deletes the VLAN subinterface. RouteVolley records the subinterfaces it created in `ports.json` and deletes only those
- sets the interfaces up, and turns IPv6 router advertisements and autoconfiguration off (`accept_ra=0`, `autoconf=0`)
- never changes the routing table

The settings are kept in `<data_dir>/ports.json` (mode 0600). `serve`, `run` and `inject` apply them at start, and every test and route injection applies them again when it starts,
so the ports come back after a reboot, or after fakedut or `testenv/setup.sh` recreated their veths. If applying fails when `serve` starts, it starts anyway and shows a warning on "Port settings".

### Checks

RouteVolley does not start, and does not touch the port, if a port:

- has a default route (an IPv6 default route learned from a router advertisement is only a warning)
- has the Web UI listen address
- is a loopback interface
- is a member of a bond or a bridge
- has a VLAN subinterface that RouteVolley did not create

An address is refused if its subnet overlaps another subnet on the host or the subnet of the other port, or if it is a loopback, multicast, link-local or unspecified address, or the network or broadcast address of its subnet.

Tests and route injection check their settings against the port settings: each address family in use needs an address on the port (port B for probes, port A for BGP and NEXT_HOP),
and the gateway must be in port B's subnet. A BGP peer outside port A's subnet is only a warning. The result (`meta.json`) records the port settings that were used (`ports`).

### VLAN and probes

With AF_XDP, probes are sent and received on the physical interface with the 802.1Q tag in the frame (78 / 98 bytes with FCS for IPv4 / IPv6, instead of 74 / 94).
The XDP program hands only probes with the port's VLAN ID to AF_XDP; every other frame goes to the kernel, which delivers it to the VLAN subinterface (BGP, ARP, ND).
XDP cannot see tags that the NIC has already removed, so when a test with a VLAN starts, RouteVolley turns **rx-vlan-offload** off on port A (ethtool), writes that to the event log and the result,
and **leaves it off** after the test. If the NIC cannot turn it off, the test stops with an error; use the `afpacket` driver for port A in that case.
With AF_PACKET, probes go through the VLAN subinterface and the kernel adds and removes the tag. QinQ is not supported.

### Upgrading from an earlier version

Earlier versions kept the tester's addresses in the test settings, the route injection settings and the profiles (`port_a.ipv4`, `port_b.ipv6`, …). They are ignored when loaded.
At the first start, `ports.json` is created from the addresses that the ports have at that moment: permanent addresses are preferred, and if a port still has several of one family, the first one is used
and a warning lists the others (they are removed the next time the settings are applied, which includes the start of a test or route injection).
Take the ports out of netplan as described in "Prepare the tester".

## Accounts and login (F-19)

The Web UI and the API need a login. Accounts are local to RouteVolley (kept in `<data_dir>/users.json`, mode 0600; passwords and API tokens are stored as argon2id hashes).
Checking a password is behind an interface (`auth.Authenticator`) so that a directory such as LDAP or RADIUS can be added later.

| Role | Can do |
| --- | --- |
| User | Start and stop tests and route injection, change test settings and profiles, view and delete results, change their own password, manage their own API tokens |
| Admin | Everything a user can do, plus managing accounts (add, change, disable, delete, reset passwords, expiry dates) and reading the operation log |

The system configuration (YAML) is still changed only on the tester. There is no read-only role.

### Initial setup: HTTPS and the first admin

The Web UI is served over **HTTPS**. Without `web.tls_cert` / `web.tls_key`, RouteVolley creates a self-signed certificate in `<data_dir>/tls/` at the first start and uses it from then on.
Its SHA-256 fingerprint is logged at every start; compare it with what the browser shows the first time you open the page.

```
Created a self-signed HTTPS certificate /var/lib/routevolley/tls/cert.pem (valid until 2029-03-16). SHA-256 fingerprint: 7E:27:BD:...
RouteVolley 0.1.0: https://0.0.0.0:8080/ (port A=ens1f0, port B=ens1f1, data=/var/lib/routevolley)
There are no accounts yet. Create the first admin with: routevolley user add -admin NAME
```

The self-signed certificate covers the host name, `localhost`, the loopback addresses and the listen address (every address of the host when listening on `0.0.0.0`). It is valid for 825 days and is made again at start when less than 30 days are left, or when the listen address changes.
To use a certificate from your own CA, set both paths:

```yaml
web:
  listen: "0.0.0.0:8443"
  tls_cert: "/etc/routevolley/tls/cert.pem"
  tls_key: "/etc/routevolley/tls/key.pem"
auth:
  session_idle_minutes: 480    # log out after 8 hours without activity
  audit_retention_days: 90     # keep the operation log for 90 days
```

Plain HTTP is allowed only when listening on a loopback address (`127.0.0.1`, `::1`); there it is the default unless a certificate or `tls: true` is given.
Setting `tls: false` on any other address is an error at start. `auth.disabled: true` (no login, for development and quick tests) is likewise allowed only on a loopback address.

Create the first admin **on the tester**. The password (at least 12 characters) is typed on the terminal and not shown:

```sh
sudo routevolley user add -admin -name "Taro Yamada" taro
```

When there are no accounts, the Web UI shows only these instructions. Then open `https://<tester>:8080/` and log in.

### Managing accounts

Admins manage accounts on "Accounts" in the Web UI (or with `/api/users`):

- **Add**: user name (a-z, 0-9, `.`, `_`, `-`; cannot be changed later), display name, role, initial password and an optional expiry date. Tell the user the initial password; they must change it at the first login
- **Temporary accounts** (for example a vendor connecting over VPN): give an expiry date. The account works through the end of that day; after it, it cannot log in, and its sessions and API tokens stop working at once. The list shows the expiry dates and marks expired accounts
- **Disable / enable**: a disabled account cannot log in; its sessions and API tokens stop working at once
- **Reset password**: the user must change it at the next login. This also unlocks the account
- The last admin (enabled, without an expiry date) cannot be disabled, deleted, demoted or given an expiry date

Login rules: 5 failed logins in a row lock the account for 15 minutes. The login error does not say whether the user exists, is disabled or has expired (the operation log does).
A session is kept with a cookie (HttpOnly, SameSite=Strict, Secure over HTTPS) and ends after `auth.session_idle_minutes` without activity, on logout, and at once when the password is changed (other sessions of that user), the account is disabled or expires.
Requests the Web UI makes by itself (reloading the status) do not count as activity. Restarting `serve` logs everyone out (sessions are kept in memory).

On the tester, without logging in (for the first admin and when an admin has forgotten the password):

```sh
sudo routevolley user add [-admin] [-name DISPLAY_NAME] [-expires YYYY-MM-DD] NAME
sudo routevolley user passwd NAME          # new password; also unlocks the account
sudo routevolley user list
sudo routevolley user disable NAME
sudo routevolley user enable NAME
```

By default the CLI does not ask an admin account to change its password at the next login (the admin typed it on the tester), but asks a user account to (an admin chose it). Override with `-must-change` / `-no-must-change`.
Changes made with the CLI apply to a running `serve` at once (for example, disabling an account ends its sessions).

### Who started and stopped a test

The user name, display name, client address and how (`web`, `api` or `cli`) of who started a test, and of who aborted it, are saved in meta.json (`started_by`, `stopped_by`) and shown on the result list, result details and comparison.
The dashboard and "Run test" show who started the running test and when; "Route injection" shows who started the running injection (not saved).

Anyone can stop a test or route injection started by someone else. The Web UI first asks, for example, "Alice started this test at 2026-12-12 09:30:05. Abort it?".
Through the API, stopping what another user started returns 409 with `started_by` unless `?force=1` is given.
`routevolley run` on the tester needs no login and records the OS user (`SUDO_USER`, or the current user) with `cli`.
Results saved before this version have no record of who ran them and are shown as before.

### API tokens

Each user issues their own tokens on "API tokens" (a name and an optional expiry date). The token is shown **once**; only its hash is kept.
A token has the permissions of its owner and stops working when it expires, is deleted, or its owner is disabled or expires. Changing the password does not affect tokens.

```sh
TOKEN=rv_0123456789abcdef_...
curl --cacert cert.pem -H "Authorization: Bearer $TOKEN" https://tester:8080/api/status
curl --cacert cert.pem -H "Authorization: Bearer $TOKEN" -X PUT --data @test.json https://tester:8080/api/config
curl --cacert cert.pem -H "Authorization: Bearer $TOKEN" -X POST https://tester:8080/api/tests
curl --cacert cert.pem -H "Authorization: Bearer $TOKEN" -X POST 'https://tester:8080/api/tests/current/stop?force=1'
```

`cert.pem` is `<data_dir>/tls/cert.pem` copied from the tester (or use `-k` after checking the fingerprint).
Requests that use the session cookie must come from the Web UI's own origin (the `Origin` header is checked for POST/PUT/DELETE and for the login), so scripts should use tokens.

### Operation log

Logins (successful and failed), logouts, account changes, password changes and resets, API tokens issued and deleted, tests started and aborted, test settings and profiles saved and deleted, results deleted, and port settings changed
are written to `<data_dir>/audit/YYYY-MM.jsonl` (one JSON object per line: time, user name, client address, how, operation as a message ID, target such as the test ID, success or failure).
**Route injection (start, stop, saving its settings) is not recorded.** Records older than `auth.audit_retention_days` are deleted once a day.
Admins read the log on "Operation log", choosing the period and the user (`GET /api/audit?from=YYYY-MM-DD&to=YYYY-MM-DD&user=NAME`).

### Upgrading from an earlier version

Earlier versions had no login and served plain HTTP. After upgrading:

1. `serve` now serves **HTTPS** on non-loopback addresses (`web.listen` stays the same). Change bookmarks from `http://` to `https://`, and check the certificate fingerprint logged at start, or set `web.tls_cert` / `web.tls_key`
2. Create the first admin on the tester (`sudo routevolley user add -admin NAME`), log in, and create accounts for the other users on "Accounts"
3. Scripts that call the API need an API token (`Authorization: Bearer`) and `https://`
4. A configuration that listens on `127.0.0.1` keeps plain HTTP and asks for a login; add `auth.disabled: true` there only if you want no login (loopback only)

## Test environments without hardware

There are two environments for checking functions without real hardware. In both, AF_XDP on veth runs in copy mode, so they are **for functional checks only** (up to about 100,000 routes).

### FRRouting as the DUT (the setup in the design document)

```sh
sudo apt install frr iproute2
sudo testenv/setup.sh up        # FRR (AS65000) in netns rv-dut, rvA / rvB on the tester side
sudo routevolley port set -c testenv/config.yaml a -ipv4 192.0.2.1/30 -ipv6 2001:db8:a::1/64     # tester addresses (once)
sudo routevolley port set -c testenv/config.yaml b -ipv4 198.51.100.1/30 -ipv6 2001:db8:b::1/64
sudo routevolley run -c testenv/config.yaml -t testenv/test-frr.json
sudo testenv/setup.sh status    # BGP state and the number of routes in the DUT's FIB
sudo testenv/setup.sh down
```

`setup.sh up -vlan 100` puts the DUT side on VLAN 100 (`dutA.100`, `dutB.100`); add `-vlan 100` to both `port set` commands.
The script does not set the tester's addresses. The veths are new after every `up`, and RouteVolley sets the addresses again when a test starts.

### fakedut (a software DUT that does not need FRR)

fakedut creates its own veth pairs and network namespace, receives routes over passive eBGP, and forwards only probes to routes it has "installed in the FIB".
You can set the installation rate, so you can create conditions where the shape of the convergence curve is known in advance (design document V-04). The veth pairs are removed when it exits.

```sh
sudo bin/fakedut -rate 20000                      # install 20,000 routes/s into the FIB
sudo bin/routevolley serve -c testenv/fakedut/config.yaml
sudo bin/fakedut -default                         # with a default route (pre-check failure, V-05)
sudo bin/fakedut -reject 1000                     # do not install 1 route in every 1000 (unreached prefixes, V-06)
sudo bin/fakedut -net-a 203.0.113.0/30            # on hosts where 192.0.2.0/30 is already in use
sudo bin/fakedut -show-attrs                      # log received path attributes and the number of routes per prefix length (route injection)
sudo bin/fakedut -vlan 100                        # DUT side on VLAN 100 (set VLAN 100 on both tester ports)
sudo bin/fakedut -net-a6 2001:db8:1a::/64 -net-b6 2001:db8:1b::/64   # other IPv6 subnets
```

fakedut does not set the tester's addresses: set them in the port settings (it logs the `routevolley port set` commands for its subnets).
fakedut recreates its veths at every start; RouteVolley sets the addresses again when a test or route injection starts.

## Test results

Results are saved in `<data_dir>/results/<test ID>/` (test IDs look like `20261204-153000-001`).

| File | Contents |
| --- | --- |
| meta.json | Test conditions, port settings used (`ports`: VLAN, addresses, rx-vlan-offload), tool version, NIC and AF_XDP mode, start and end times, end reason, key metrics, BGP and probe statistics, who started and who aborted the test (`started_by`, `stopped_by`) |
| arrivals.bin | Per prefix ID: first and last arrival (ns from T0, -1 if never reached) and receive count. `RVA1` + count (uint32) + fixed 20-byte records (little-endian) |
| curve.csv | Cumulative curve in 10 ms steps: `elapsed_ms, reached, reached_ratio, reached_v4, reached_ratio_v4, reached_v6, reached_ratio_v6` |
| events.log | BGP events, state changes and warnings, in English (prefixed with `[T0+seconds]` after T0) |
| events.jsonl | The same events as message IDs and parameters, one JSON object per line (`at`, `t0_ns`, `msg`, `line`), so that the Web UI can show them in either language |

Export formats (`GET /api/tests/{id}/export?format=...`):
`csv` (cumulative curve), `prefix_csv` (`prefix_id, prefix, probe_addr, first_arrival_us, last_arrival_us, rx_count`; empty for unreached prefixes), `json` (key metrics and test conditions).
All elapsed times count from T0, the moment RouteVolley starts writing the first UPDATE and starts sending probes.

Key metrics: first arrival; time to reach 50%, 90%, 99% and 100% (100% = convergence time); UPDATE send completion time; reach ratio and number of unreached prefixes; numbers of probes sent, received and discarded; receive drops; late TX periods. When IPv4 and IPv6 are tested together, the metrics are also given per address family.

## API

Everything you can do in the Web UI can also be done through the API. Every API except the login and `/api/i18n/{lang}` needs a session cookie or an API token (`Authorization: Bearer`); without one it returns 401.
Admin-only APIs return 403 to users, and so does every API (except changing the password) while a user must change a password set by an admin.

| Method | Path | Description |
| --- | --- | --- |
| GET | /api/status | Current state, progress, BGP sessions, ports, latest result |
| GET / PUT | /api/config | Get or update the current test settings (PUT also returns the validation result) |
| GET | /api/config/default | Default test settings |
| POST | /api/config/validate | Validate test settings only |
| GET / POST / DELETE | /api/profiles, /api/profiles/{name} | List, get, save (`{"name","config"}`) and delete settings profiles |
| POST | /api/tests | Start a test (current settings if the body is empty). Returns the test ID |
| POST | /api/tests/{id}/stop | Stop a test (`current` for the running test). A test started by another user needs `?force=1` (otherwise 409 with `started_by`) |
| GET | /api/tests | List of test results |
| GET / DELETE | /api/tests/{id} | Get (meta.json) or delete a test result |
| GET | /api/tests/{id}/curve | Cumulative curve (10 ms steps) |
| GET | /api/tests/{id}/unreached?limit=N | Unreached prefixes |
| GET | /api/tests/{id}/events | Event log (text). `?format=json` returns the events as message IDs and parameters |
| GET | /api/tests/{id}/export?format=csv\|prefix_csv\|json | CSV / JSON export |
| WS | /api/ws | Push of progress (every second), state changes and events |
| GET | /api/i18n/{lang} | Message catalog for the Web UI (`en` / `ja`) |
| GET / PUT | /api/inject/config | Get or save the current route injection settings (PUT also returns the validation result) |
| POST | /api/inject/validate | Validate route injection settings only. Returns the address range, prefix lengths and AS_PATH of each family |
| POST | /api/inject/start | Start route injection (current settings if the body is empty). 409 while a test is running |
| POST | /api/inject/stop | Stop route injection with the stop action of its settings (`?force=1` when another user started it) |
| GET | /api/inject/status | Route injection state, counters and BGP sessions (also pushed on the WebSocket every second as `inject`) |
| GET | /api/ports | Port settings and the actual state of the interfaces (`supported`, `ports`: settings, physical and VLAN interface, differences; `warnings`) |
| PUT | /api/ports/{port} | Change and apply the settings of port `a` or `b` (`{"vlan": 0, "ipv4": "192.0.2.1/30", "ipv6": ""}`; 0 and "" mean none). Returns the changes and the new state. 409 while a test or route injection is running |
| POST | /api/auth/login | Log in (`{"user","password"}`; sets the session cookie). Needs this site's `Origin` header |
| POST | /api/auth/logout | Log out |
| GET | /api/auth/me | The logged-in user (`auth_disabled` when login is disabled) |
| PUT | /api/auth/password | Change one's own password (`{"current","new"}`) |
| GET / POST | /api/auth/tokens | List or issue one's own API tokens (`{"name","expires_at"}`; the token is returned once) |
| DELETE | /api/auth/tokens/{id} | Delete one's own API token |
| GET / POST | /api/users | List or add accounts (`{"name","display_name","role","password","expires_at"}`) (admins) |
| PUT / DELETE | /api/users/{name} | Change (`display_name`, `role`, `disabled`, `expires_at` (null for none), `password` (reset)) or delete an account (admins) |
| GET | /api/audit?from=&to=&user= | Operation log (dates as YYYY-MM-DD, both days included; the last 7 days by default) (admins) |

```sh
AUTH="Authorization: Bearer $TOKEN"     # an API token (see "API tokens")
curl --cacert cert.pem -H "$AUTH" -X PUT --data @test.json https://tester:8080/api/config
curl --cacert cert.pem -H "$AUTH" -X POST https://tester:8080/api/tests
curl --cacert cert.pem -H "$AUTH" -X POST https://tester:8080/api/inject/start      # route injection with the current settings
curl --cacert cert.pem -H "$AUTH" https://tester:8080/api/tests/20261204-153000-001
curl --cacert cert.pem -H "$AUTH" -H 'Accept-Language: ja' -X POST https://tester:8080/api/config/validate --data @test.json   # messages in Japanese
```

Error and validation messages follow the `Accept-Language` header (English if it is missing). Errors are returned as `{"error": "<message>", "error_id": "<message ID>"}`.
Status, events, warnings and end reasons carry message IDs and parameters (`{"id": "...", "args": {...}}`) next to the English text:
`detail_msg` (BGP sessions), `message_msg` and `error_msg` (progress), `end_detail_msg` and `warnings_msg` (meta.json), and `down_msg` (session results).
The `event` messages on the WebSocket carry an object (`at`, `t0_ns`, `msg`, `line`) instead of a string. CSV column names and JSON keys of earlier versions are unchanged.

## Repository layout

```
cmd/routevolley/    main program (Web server + test engine, CLI runs)
cmd/probe-bench/    performance check tool for phase 1
internal/bgp/       BGP speaker (written from scratch), UPDATE messages built in advance
internal/routegen/  route generation, probe addresses, overlap checks, route injection prefixes (increment, Internet distribution)
internal/probe/     probe format, AF_XDP / AF_PACKET I/O, XDP program (cilium/ebpf), send pacing, arrival records
internal/engine/    test sequence (6 states), route injection (its own state machine)
internal/store/     result storage, metrics and cumulative curves, CSV export
internal/api/       REST API, WebSocket (coder/websocket), authentication middleware
internal/auth/      local accounts, password and token hashes (argon2id), login lockout, sessions, API tokens
internal/audit/     operation log (monthly JSON Lines files, retention)
internal/webtls/    HTTPS certificate (the configured one, or a self-signed one kept in the data directory)
internal/config/    system configuration (YAML, go.yaml.in/yaml/v3), test settings
internal/i18n/      message catalog (locales/en.json, locales/ja.json) and formatting of messages
internal/netcfg/    port settings (ports.json, checks, applying them with netlink, VLAN subinterfaces, ethtool)
web/                Web UI (src: TypeScript, static: HTML/CSS, dist: built files). Charts by Apache ECharts
testenv/            test environments (netns + FRR, fakedut)
deploy/             example configuration, systemd unit
```

Packet I/O is behind interfaces (`probe.TxQueue` / `probe.RxQueue`), so other methods such as DPDK can be added.

## Differences from the design document

As the design document requires (chapter 14: record the reason when the implementation differs from the document), the differences are listed here.
The first version was written with the Go standard library only, because Go modules and npm packages could not be fetched in the development environment at that time.
It was later reviewed in an environment where libraries are available, and loading the XDP program, YAML, WebSocket and the charts were replaced with libraries as the design document specifies.
The table lists the parts that were kept and the other differences.

| Item | Design document | Implementation | Reason / notes |
| --- | --- | --- | --- |
| AF_XDP | go-afxdp | Uses the kernel ABI (if_xdp.h) directly in `internal/probe/afxdp.go` | Kept after the review. The candidate, slavc/xdp (successor of asavie/xdp), does not support need_wakeup, and it switches bind flags with package-wide variables, so it cannot fall back step by step from zero-copy to copy mode or use settings per queue. It also depends on an old cilium/ebpf (v0.4.0) |
| XDP program | Loaded with cilium/ebpf | cilium/ebpf (instructions built with the `asm` package, no clang needed), attached as a BPF link | As in the design document. The instructions were checked to be identical to the hand-assembled first version. Unit test with `BPF_PROG_TEST_RUN` (needs root) |
| Result list | SQLite (results.db) | Built by scanning each test's meta.json | Kept after the review. Fast enough for hundreds of results, and avoids keeping the same data in both a database and files. To be reconsidered when automatic repetition (F-17) makes the number of results much larger |
| Web UI | TypeScript + React + Apache ECharts | TypeScript (no framework) + Apache ECharts | ECharts as in the design document (zoom, tooltips, overlaid comparison, PNG export). React was not adopted because it adds little at the current size of the UI. To be reconsidered when extensions add more screens |
| Packet I/O | AF_XDP | AF_XDP, plus AF_PACKET as a fallback | So that functions can be checked where AF_XDP is not available. Does not meet the performance target (a warning is recorded) |
| Time source | CLOCK_MONOTONIC | Go's monotonic clock (CLOCK_MONOTONIC), ns since the process started | Every event is recorded with the same time source, as in the design. tx_time_ns uses this value too |
| Reverse lookup from destination | For matching when the payload is corrupted | Checks that the destination equals the probe address of the prefix that prefix_id points to; mismatches are counted as "invalid" | Achieves the same goal without a reverse lookup table of 2 million entries |
| BGP sessions | — | Established for each test and closed with Cease after Finishing (withdrawal and waiting time) | Matches the state diagram (Waiting for BGP → … → Finishing → Idle) |
| Late sending | Late if a period's probes cannot all be sent within the period | Late if sending ends more than 1% of the period (at least 1 ms) after the end of the period | So that tiny scheduling jitter (around 0.1 ms) is not counted as late |
| API | Table in chapter 11 | Added: `DELETE /api/tests/{id}`, `POST /api/config/validate`, `GET /api/tests/{id}/unreached`, `/events`, `/api/system` | Needed by the Web UI |
| XDP on port B | XDP filter on port A (port B only sends) | Port B also gets an XDP program that hands every frame to the kernel (XDP_PASS); not attached when `xdp_mode` is copy or generic. The TX sockets also get frames for receiving | ixgbe does not start AF_XDP zero-copy transmit without an XDP program (the TX wakeup fails with EINVAL). In zero-copy mode the RX buffers of the queue also come from the AF_XDP UMEM, so without frames for receiving, ARP/ND replies are dropped. Some NICs reset the link when a program is attached, so the tool waits up to 15 seconds for the link to come back |
| Test tools | Test environment with netns + FRR | Also fakedut (a software DUT that does not need FRR) | The FIB installation rate can be controlled, which makes V-04 to V-06 easy to check |
| Login: messages | — | Wrong password, unknown user, disabled and expired accounts all get "Incorrect user name or password"; only a lock is shown as such | Does not reveal which user names exist or their state. The operation log records the real reason. Agreed with the user |
| Login: session cookie | HttpOnly, Secure, SameSite=Strict | Secure only over HTTPS | Safari does not keep Secure cookies from `http://127.0.0.1`, so the HTTP-on-loopback setup could not log in. Over HTTPS (every non-loopback address) the cookie is always Secure |
| Login: HTTP on loopback | HTTP allowed only on loopback | Added `web.tls`: on loopback HTTP is the default, `tls: true` gives HTTPS with the self-signed certificate; elsewhere `tls: false` is an error | Lets the testenv setups keep plain HTTP behind an SSH tunnel. Agreed with the user |
| Login: CSRF check | POST/PUT/DELETE check that Origin is this site | Checked for requests that use the session cookie (and for the login); a missing Origin is refused. Requests with an API token are not checked | A token is not sent by browsers automatically, so CSRF does not apply; requiring Origin would break curl |
| Login: idle timeout | Logout after `session_idle_minutes` without activity | WebSocket messages and the status reload the Web UI does by itself (`X-RV-Background`) do not count as activity | Otherwise a page left open would never log out |
| Login: sessions and lock | Managed by the server | Kept in memory; restarting `serve` logs everyone out and clears locks | Simple, and the server is rarely restarted. A CLI password reset (new password) also clears a lock |
| Last admin | Cannot be disabled, deleted or demoted | Also cannot be given an expiry date (the protected admin is one that is enabled and has no expiry date) | An expiring last admin would lock everyone out later |
| Stopping what another user started | Warning on the screen | The API returns 409 with `started_by` unless `?force=1` is given | So that scripts do not abort someone else's test without noticing. Agreed with the user |
| Changing one's own password | End that user's sessions | The session making the change stays; other sessions end. API tokens stay valid | Agreed with the user |
| Expiry dates | Optional expiry | A date: the account or token works through the end of that day (local time). Tokens may have no expiry | Agreed with the user (token expiry optional) |
| `routevolley user` must-change | Accounts created or reset by an admin change the password at the first login | CLI: not for admin accounts (the admin typed the password on the tester), yes for user accounts; `-must-change` / `-no-must-change` override | Agreed with the user |
| User names | — | 1–32 characters of a-z, 0-9, `.`, `_`, `-`, starting with a letter or digit; cannot be changed | Names appear in URLs and in the operation log; a fixed name keeps the log unambiguous |
| Self-signed certificate | Made and kept in the data directory | Valid 825 days, made again within 30 days of expiry or when the listen address is not covered | 825 days is the longest macOS/iOS accept for a certificate a user trusts |
| Port settings: default route on a port | A port with a default route is refused | An IPv6 default route learned from a router advertisement (`proto ra`) is only a warning; applying the settings turns router advertisements off | Such a route appears on any port whose link carries router advertisements, and it expires by itself. A configured default route still stops the start |
| Port settings: applying at start | Applied again at start | If applying fails, `serve` starts with a warning (the checks above still stop it). `run` and `inject` also apply them at start | Agreed with the user |
| Port settings: first start | Take over the current addresses | Permanent addresses are preferred; if several remain, the first one is used and a warning lists the others | Agreed with the user |
| rx-vlan-offload | Turned off for VLAN probes and recorded | Left off after the test | Agreed with the user |
| Port settings while busy | 409 while a test or route injection runs | Also between processes: a lock file `<data_dir>/ports.lock` is shared by running tests and injections (also from the CLI) and taken exclusively for a change | `routevolley port set` must not change a port under a test started by `serve`, and the other way round |
| Port settings on other OSes | — | On systems other than Linux (macOS for development) the settings are saved but not applied | So that the Web UI can be checked on macOS |
| Route injection: placing prefixes (internet distribution) | After shuffling, each prefix goes to the next aligned address after the previous one | Each prefix goes to the lowest free aligned block; gaps left by alignment are filled by later prefixes | Placing after the previous prefix wastes the gaps: 1 million IPv4 routes of /16–/24 would use 83% of the usable space instead of 55%, and a minimum of /8 would not fit at all. Agreed with the user |

## What has been checked in development

Development environment of the first version (2026-12-04): Linux 6.18 (virtual machine, 2 vCPUs, **no IPv6**, no FRR or iproute2)

- Unit tests (`go test ./...`): BGP messages compared with known byte sequences, round trip of UPDATEs for 200,000 routes, session establishment and advertisement, route generation and overlap checks, probe checksums, arrival records, YAML, result storage, metrics and cumulative curves
- Benchmarks: generating 2 million routes about 55 ms, building UPDATEs for 2 million routes about 53 ms (about 11 MB), building one probe about 20 ns, handling one received probe about 45 ns (no memory allocation in any of them)
- The XDP program (hand-assembled in the first version) passes the kernel verifier, and AF_XDP receive and send work (loopback, veth with native XDP + copy mode)
- A test against fakedut with 40,000 IPv4 routes runs to the end (all reached, pre-check failure, detection of unreached prefixes, route withdrawal, Cease)
- Web UI (dashboard, test settings, live view while running, result details, comparison), REST API and WebSocket

Checked after replacing libraries (2026-12-05, on macOS, no Linux machine):

- `go vet ./...` passes for Linux (amd64 and arm64) and macOS, and `go test ./...` passes on macOS
- XDP program: the instructions built with cilium/ebpf are byte-for-byte identical to the hand-assembled first version, which had passed the kernel verifier (UDP ports 7747, 1 and 65535)
- YAML: both shipped example configurations load; unknown keys, duplicate keys, wrong types (with line numbers) and tab indentation are reported as errors
- WebSocket: the current state arrives first, connections from pages on other origins are rejected (403), and browsers can connect
- ECharts: the charts on result details, comparison and the run screen; tooltips; zooming with the wheel; the zoomed range is kept when switching between counts and percentages (Chrome)

Checked on the test machine (2026-12-11): Ubuntu 24.04.5, kernel 6.8, 2 × Xeon Silver 4110 (32 cores), 256 GB memory, Intel X550 (ixgbe).
The physical ports were not cabled yet, so **only functions** were checked, in the veth + netns test environments (AF_XDP in copy/native mode):

- `go vet ./...` and `go test ./...`
- The cilium/ebpf version of the XDP program passes the kernel verifier and redirects only probes to AF_XDP (`XDPFilter`); AF_XDP send and receive on lo (`Loopback`)
- A test against fakedut with 50,000 IPv4 + **50,000 IPv6** routes runs to the end (all reached, no drops). With an installation rate of 20,000 routes/s, 100% was reached at 5.5 s, as expected (the idea of V-04)
- With fakedut: the pre-check stops the test (`-default`, V-05), and unreached prefixes are detected (`-reject 1000` gives exactly 100 unreached, V-06)
- With `testenv/setup.sh` (FRR 8.4.4), 50,000 IPv4 + 50,000 IPv6 routes are advertised, FRR learns the same numbers, and they go back to 0 after withdrawal. All prefixes were reached
- Ten runs in a row against FRR under the same conditions all end normally (V-07; 100% reached in 3.0–4.0 s)
- `serve` starts and `/api/status` responds

Checked for English and Japanese (2026-12-11):

- `go vet ./...` and `go test ./...` (including a test that the English and Japanese catalogs have the same message IDs and placeholders, and that every message ID used in the code and the Web UI exists) and `make web`
- On the test machine against fakedut, operated in Chrome through an SSH tunnel: test settings (including a validation error) → run → result details → comparison, in English and in Japanese. `routevolley run -lang ja` and `probe-bench -lang ja`
- On macOS with sample results: every screen in both languages at widths of 1280 and 820 px, with no horizontal overflow and no untranslated text; switching language keeps the settings being edited and redraws the event log; results saved by earlier versions (Japanese text only) are shown as saved

Checked for route injection (2026-12-11):

- `go vet ./...`, `go test ./...` and `make web`. Unit tests compare AS_PATH (segments of 255, AS4_PATH for 2-octet sessions, extended length), COMMUNITY with well-known values and LARGE_COMMUNITY with known bytes, and check the length distribution, placement, reserved ranges and errors when the routes do not fit
- Engine tests on loopback (with `-race`): start and stop with both stop actions, one session for both families, a session going down, refusal during a test, the 3-minute timeout, stopping while waiting for BGP
- On the test machine against fakedut (`-show-attrs`): 100,000 IPv4 routes by increment are announced and all 100,000 withdrawn before Cease; 300,000 IPv4 + 100,000 IPv6 routes by Internet distribution with 4 communities (including no-export / no-advertise / no-export-subconfed), 3 large communities and the AS_PATH `65001 65001 65010 4200000000` arrive with those attributes and the same counts are withdrawn
- Through `serve`: route injection is refused while a test runs (409), a test is refused while injection runs (409), and the Web UI page in English and Japanese (Chrome through an SSH tunnel)

Checked with a real DUT (2026-12-11): the test machine above, connected to a router (eBGP, DUT AS65000, tester AS65002) through both ports at **1 Gbit/s** (only 1 Gbit/s is available in this setup, so the largest test is 1 million routes).
The addresses are the examples of the design document.

- AF_XDP runs in `zerocopy/native` mode on both ports, with sockets on all 32 receive queues of port A
- Zero-copy transmit with ixgbe needed a fix (XDP program on port B, frames for receiving on the TX sockets, waiting for the link after attaching; see "XDP on port B" in the differences table). Before the fix, the pre-check never finished
- Tests run to the end with IPv4 + IPv6 at each scale; no receive drops in any of them (probe period 1 s, `tx_cores` 2 cores, `rx_cores` 4 cores):

| Routes (IPv4 + IPv6) | First | 50% | 90% | 99% | UPDATEs written (IPv4 / IPv6) |
| --- | --- | --- | --- | --- | --- |
| 10,000 + 10,000 | 0.52 s | 1.28 s | 2.01 s | 2.11 s | 0.3 ms / 0.2 ms |
| 100,000 + 100,000 (copy mode) | 2.01 s | 6.45 s | 9.84 s | 10.98 s | 0.5 ms / 313 ms |
| 500,000 + 500,000 (1 million) | 3.04 s | 25.5 s | 42.9 s | 48.0 s | 5.9 s / 6.1 s |

- With 1 million routes, zero-copy sends exactly 1 million probes/s with no late periods. In copy mode it reached only about 750,000/s (89 late periods, at most 476 ms late)
- Writing the UPDATEs for 1 million routes took about 6 seconds, limited by the DUT's TCP receive window (the exception allowed in V-02)
- One prefix was never reached in every test. The DUT itself used an address in it (see "Prepare the DUT"), not a problem of the tool
- The same tests run from the Web UI (checked by the user)

Checked for login and accounts (2026-12-12, on macOS):

- `go vet ./...`, `go test ./...` and `make web`. Unit tests: argon2id hashes, the account file (mode, changes by another process), the lock (5 failures, 15 minutes, unknown names, unlock by reset), expiry, disabling, the last admin, session idle timeout and invalidation (password change keeps the current session), tokens, the middleware (public paths, 401/403, Origin), the cookie attributes over HTTP and HTTPS, closing the WebSocket when the session ends, background requests not keeping a session, the conditions for HTTP and `auth.disabled`, the self-signed certificate, the operation log and its retention, and that route injection is not written to the operation log
- `routevolley user add/list/disable` and `serve` over HTTPS with a self-signed certificate; login, token and the operation log with curl
- In Chrome with sample results, in English and Japanese: the login page and its error, the instructions when there are no accounts, adding an account, the forced password change at the first login, API tokens, the operation log, and who started and aborted tests on the result list, details and comparison

Checked for port settings (2026-12-12, on macOS; not yet on Linux):

- `go vet ./...` for Linux and macOS, `go test ./...` and `make web`. Unit tests: parsing and checking the settings (address kinds, network and broadcast addresses, overlaps), the safety checks, the plan of changes (deletions before additions, only VLAN subinterfaces RouteVolley created), taking over the current addresses, `ports.json` and its lock, the manager with a simulated kernel, probe frames with a VLAN tag, the API (including 409 while busy and the operation log), and test and injection settings without tester addresses (old fields ignored)
- Benchmarks: building a probe and handling a received probe with a VLAN tag allocate no memory and are as fast as without
- `routevolley port show` / `port set` (saved only, as on macOS), and in Chrome in English and Japanese: "Port settings" (confirmation, saving, an overlap error), the port summaries on "Test settings" and "Route injection", and result details with and without recorded port settings

Checked for port settings on Linux (2026-12-17): a second test machine, which at that time ran Ubuntu 22.04.5 and kernel 5.15 (not the Ubuntu 24.04 of the design document), with fakedut on veth only.
Its physical ports were not used (not connected to a DUT); reading their state (`port show`: netlink, rx-vlan-offload through ethtool, systemd-networkd) works.

- `go vet ./...` and `go test ./...`; as root, `XDPFilter` and `XDPFilterVLAN` (only probes with the port's VLAN ID go to AF_XDP) and AF_XDP on lo (`Loopback`)
- First start: with no addresses, `ports.json` (0600) is created empty and the test stops with "Port A has no IPv4 address". With addresses set by `ip addr add` (plus an extra IPv4 address), `ports.json` takes them over, a warning names the extra address, and it is removed when the test starts
- Untagged, 20,000 IPv4 + 20,000 IPv6 routes: all reached with AF_XDP (copy/native), no receive drops; the result records the port settings
- `port set`: changing an address, and refusing an overlap with port B, an overlap with the management network, and VLAN 5000 (also in Japanese); every attempt is in the operation log
- `fakedut -vlan 100` with VLAN 100 on both ports: `rvA.100` / `rvB.100` are created and recorded; all reached with AF_XDP (rx-vlan-offload of rvA turned off and recorded, "already off" in the next test) and with the `afpacket` driver (through the VLAN subinterfaces); removing the VLAN deletes the subinterfaces
- While a test (started from the CLI and from the Web UI) or route injection runs, `routevolley port set` is refused and the Apply buttons are disabled
- `run` and `serve` refuse to start while a port has a VLAN subinterface that RouteVolley did not create, and leave it alone
- After fakedut recreated its veths (no addresses), `run` applies the settings again at start and the test reaches everything
- Route injection from the CLI uses port A's addresses (1,000 IPv4 + 1,000 IPv6 routes advertised and withdrawn)
- The Web UI through an SSH tunnel, in English and Japanese: the actual state with VLAN subinterfaces and rx-vlan-offload, removing a VLAN from the page, and the result details with VLAN and rx-vlan-offload

Checked for port settings on Ubuntu 24.04 (2026-12-20): the same second test machine with Ubuntu 24.04.5 and kernel 6.8, with fakedut on veth and, for the start refusals, a separate network namespace. The physical ports and the Web UI were not used.

- `go vet ./...` and `go test ./...`; as root, `XDPFilter`, `XDPFilterVLAN` and AF_XDP on lo (`Loopback`)
- First start with addresses on the ports (plus an extra IPv4 address): `ports.json` (0600) takes them over, a warning names the extra address, and it is removed when the test starts
- `port set`: changing an address; refusing an overlap with port B, VLAN 5000 and any change while a test runs. Every attempt is in the operation log
- 20,000 IPv4 + 20,000 IPv6 routes, all reached with no receive drops: untagged with AF_XDP (copy/native); with VLAN 100 on both ports, twice with AF_XDP (rx-vlan-offload of rvA turned off, then "already off") and once with the `afpacket` driver. Removing the VLAN deletes the subinterfaces
- After fakedut recreated its veths (no addresses), `run` applies the settings again at start and the test reaches everything
- With an IPv4 default route on port A or B, a static IPv6 default route on port A, or a VLAN subinterface RouteVolley did not create, `serve`, `run` and `port set` all stop with an error, and the links, addresses and routes stay as they were
- This check found that a refused `port set`, when there was no `ports.json` yet, still created it with the current addresses of the refused interface. After correcting the interface name, `serve` then warned about an overlap and did not apply the settings. Fixed: `port set` makes the safety checks before creating `ports.json`, as `serve` and `run` do

Checked for login and accounts on Linux (2026-12-18): the same second test machine, by then upgraded to Ubuntu 24.04.5 and kernel 6.8, with fakedut and `serve` over HTTPS with the self-signed certificate, operated in Chrome through an SSH tunnel.

- In English and Japanese: create the admin with `routevolley user add -admin`, log in, add a user and a temporary account in "Accounts" (the forced password change at the first login), start a test as one user, see who started it as the other user and abort it after the confirmation naming the starter. The result list and details show who started and who aborted the test
- Expiry: after the temporary account's expiry was moved about a minute ahead through the API, its open page went back to the login page when the expiry passed; logging in again fails with "Incorrect user name or password", the operation log records the reason "Account expired", and "Accounts" shows the account as expired
- The operation log has the records of these steps (accounts added from the CLI, port settings, logins, password changes, test start and abort, account changes, the failed login)
- HTTPS: the SHA-256 fingerprint in the `serve` log is the same as the one from `openssl s_client` and the one of the certificate Chrome received. After a restart, the same certificate is used (same fingerprint, file unchanged) and everyone is logged out
- `routevolley user disable` while `serve` runs: the user's open page went back to the login page within about 2 seconds, and the operation log records it as done from the CLI
- A result without `started_by`, `stopped_by` and `ports` (as saved by earlier versions) is shown in the result list and details
- This check found that an aborted test showed the Go error text "context canceled" as its end detail (result details, events) instead of "The test was aborted". Fixed: the detail recorded when the measurement is aborted is kept. Results saved before the fix keep the old text

## Items to verify on real hardware

### Phase 1 (AF_XDP performance)

- [x] `sudo go test ./internal/probe -run XDPFilter -v` passes (runs the XDP program in the kernel to check that only probes are redirected to AF_XDP; checked on the test machine on 2026-12-11)
- [ ] `probe-bench` sends and receives 2 million packets/s for 60 seconds without loss, for both IPv4 and IPv6 (V-01)
- [x] The receive and send modes shown are `zerocopy/native` (if not, check the NIC driver and `xdp_mode`) (Intel X550 / ixgbe)
- [x] With a suitable combination of `-tx-cores` / `-rx-cores` and the number of workers, there are no late TX periods (checked with `routevolley run` at 1 million probes/s and 2 TX cores; not yet at 2 million/s)
- [x] AF_XDP sockets are bound to all receive queues of the NIC (shown as "queues n/m" in the result) (32/32)

### Phase 2 (BGP)

- [ ] With FRRouting (`testenv/setup.sh`), advertise 1 million IPv4 + 1 million IPv6 routes and check that FRR learns the same number (V-03), and that it goes back to 0 after withdrawal (checked with 50,000 IPv4 + 50,000 IPv6)
- [x] **IPv6 route advertisement and tests** (MP_REACH/MP_UNREACH checked with FRR and fakedut in the test environments, and with a real router up to 500,000 IPv6 routes)
- [ ] Writing UPDATEs for 2 million routes completes within 1 second (V-02; unless limited by the DUT's receive window)
- [ ] Passive connection (DUT connects to the tester), a DUT without Extended Message support, IPv4 and IPv6 in a single session

### Phase 3 (test engine)

- [x] In a test environment, a test runs to the end and all prefixes are reached and the cumulative curve is written
- [x] With a default route on the DUT, the test stops at the pre-check (V-05); with some routes filtered, unreached prefixes are reported correctly (V-06) (checked with fakedut `-default` / `-reject`; not yet with a real router)
- [x] Ten runs in a row under the same conditions all end normally (V-07; checked with FRR in the test environment)

### Phase 4 (Web UI)

- [x] Everything from settings to comparing results can be done in the browser alone (checked with fakedut on the test machine, and by the user with a real DUT)
- [ ] No broken layout or untranslated text in either English or Japanese
- [ ] With results of 2 million routes and a long timeout, the ECharts charts (zoom, tooltips, PNG export) stay smooth
- [ ] For a test with 2 million routes, the result details and the per-prefix CSV export finish in a practical time

### Route injection (F-18)

- [ ] With FRRouting or a real router, the DUT receives the configured number of routes for each family, also with 1 million IPv4 + 1 million IPv6 routes
- [ ] With Internet distribution, the DUT's table has the expected number of routes per prefix length (compare with "Routes to inject")
- [ ] The DUT shows the AS_PATH (including 4-octet AS numbers), COMMUNITY (including well-known values) and LARGE_COMMUNITY as configured
- [ ] After Stop, the routes are gone from the DUT with both stop actions (withdraw, then close; close right away)
- [ ] Holding for a long time (hours) keeps the sessions up

### Login and accounts (F-19)

- [x] On the test machine with fakedut, in English and Japanese: create the admin with the CLI → log in → create a temporary account and let it expire → start a test as another user, see the warning as the other user and abort it → the result shows who started and who aborted it → the operation log has these records (Ubuntu 24.04.5, kernel 6.8)
- [x] HTTPS with the self-signed certificate: the fingerprint logged at start matches the browser's; the same certificate is used after a restart
- [x] Disabling an account with `routevolley user disable` while `serve` runs logs the user out of the Web UI at once
- [x] Old results (without `started_by`) are shown as before

### Port settings (F-20)

- [x] `sudo go test ./internal/probe -run XDPFilter -v` passes, including `XDPFilterVLAN` (only probes with the port's VLAN ID go to AF_XDP) (kernels 5.15 and 6.8)
- [x] On the test machine with fakedut: the first start creates `ports.json` from the current addresses; `port set` and "Port settings" change the addresses (check with `ip addr`); a test runs to the end
- [x] `fakedut -vlan 100` with VLAN 100 on both ports: a test runs to the end with AF_XDP (the event log says rx-vlan-offload was turned off) and with the `afpacket` driver; removing the VLAN deletes the subinterfaces
- [x] The Apply button is disabled and `PUT /api/ports/a` and `routevolley port set` are refused while a test or route injection runs (the API by unit tests)
- [x] Starting with a port that has a default route stops with an error and leaves the port unchanged (use a veth, never the management interface) (checked in a separate network namespace)
- [ ] After a reboot, the settings are applied again when `serve` starts; a port still managed by netplan shows the warning
- [ ] With a real NIC and DUT: VLAN probes with AF_XDP zero-copy (ixgbe), rx-vlan-offload turned off on port A, and the DUT on VLAN subinterfaces

## License

MIT License ([LICENSE](LICENSE))

The binary includes the following third-party software. The full license texts and NOTICE files are in `web/dist/THIRD_PARTY_LICENSES.txt` (served at `/THIRD_PARTY_LICENSES.txt` by the Web UI).

| Software | License | Used for |
| --- | --- | --- |
| [cilium/ebpf](https://github.com/cilium/ebpf) | MIT | Loading and attaching the XDP program |
| [coder/websocket](https://github.com/coder/websocket) | ISC | Progress push (WebSocket) |
| [go.yaml.in/yaml/v3](https://github.com/yaml/go-yaml) | MIT / Apache-2.0 | Reading the system configuration |
| [golang.org/x/crypto](https://pkg.go.dev/golang.org/x/crypto) | BSD-3-Clause | argon2id hashes of passwords and API tokens |
| [golang.org/x/term](https://pkg.go.dev/golang.org/x/term) | BSD-3-Clause | Reading passwords on the terminal (`routevolley user`) |
| [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys) | BSD-3-Clause | Used by cilium/ebpf and golang.org/x/term |
| [Apache ECharts](https://echarts.apache.org/) | Apache-2.0 | Charts in the Web UI |
| [ZRender](https://github.com/ecomfe/zrender) | BSD-3-Clause | Used by ECharts |
| [tslib](https://github.com/microsoft/tslib) | 0BSD | Used by ECharts |
