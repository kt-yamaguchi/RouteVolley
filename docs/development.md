# Development notes

日本語: [development.ja.md](development.ja.md)

Notes for developing RouteVolley. How to use it is in the [README](../README.md).
The design document is not part of this repository. Its numbers are used here as they are: F-xx are functions, V-xx are verification items, and the phases are the development phases
(1: AF_XDP performance, 2: BGP, 3: test engine, 4: Web UI and API, 5: verification on real hardware and extensions).

Implemented: phases 1–4, route injection (F-18), accounts and login (F-19) and port settings (F-20). Planned: the extensions F-13 to F-17 (phase 5).

- [Differences from the design document](#differences-from-the-design-document)
- [What has been checked in development](#what-has-been-checked-in-development)
- [Items to verify on real hardware](#items-to-verify-on-real-hardware)
- [Upgrading from a development version](#upgrading-from-a-development-version)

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
- One prefix was never reached in every test. The DUT itself used an address in it (see "Prepare the DUT" in the README), not a problem of the tool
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

Checked for the install script and the systemd unit (2026-12-21): the second test machine (Ubuntu 24.04.5, kernel 6.8), with trial archives made by `deploy/build-release.sh` and fakedut on veth

- `install.sh` refuses to run without root. On a machine without RouteVolley it installs the programs, the example configuration and the unit, and neither enables nor starts the service
- `systemctl enable --now routevolley` starts the Web UI over HTTPS, and the certificate fingerprint is in the journal. A test with 10,000 IPv4 and 10,000 IPv6 routes started through the API of the service reached every prefix
- Running `install.sh` of another version while the service runs keeps the configuration, the accounts and the port settings, and does not touch the running service. After `systemctl restart` the new version runs, the earlier result is still there and a test reaches every prefix
- `install.sh --uninstall` refuses while the service runs. After `systemctl disable --now` it removes the programs and the unit and keeps the configuration and the data
- Not checked: starting the service at boot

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

## Upgrading from a development version

Version 0.1.0 is the first release. These notes are for testers that ran a version built from the repository before it.

### Upgrading: port settings (F-20)

Earlier versions kept the tester's addresses in the test settings, the route injection settings and the profiles (`port_a.ipv4`, `port_b.ipv6`, …). They are ignored when loaded.
At the first start, `ports.json` is created from the addresses that the ports have at that moment: permanent addresses are preferred, and if a port still has several of one family, the first one is used
and a warning lists the others (they are removed the next time the settings are applied, which includes the start of a test or route injection).
Take the ports out of netplan as described in "Prepare the tester" in the README.

### Upgrading: accounts and login (F-19)

Earlier versions had no login and served plain HTTP. After upgrading:

1. `serve` now serves **HTTPS** on non-loopback addresses (`web.listen` stays the same). Change bookmarks from `http://` to `https://`, and check the certificate fingerprint logged at start, or set `web.tls_cert` / `web.tls_key`
2. Create the first admin on the tester (`sudo routevolley user add -admin NAME`), log in, and create accounts for the other users on "Accounts"
3. Scripts that call the API need an API token (`Authorization: Bearer`) and `https://`
4. A configuration that listens on `127.0.0.1` keeps plain HTTP and asks for a login; add `auth.disabled: true` there only if you want no login (loopback only)

Results saved by these versions have no record of who ran them and are shown as before. CSV column names and JSON keys are unchanged.
