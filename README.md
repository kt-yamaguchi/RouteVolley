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
- The Web UI and the command-line tools are available in English (default) and Japanese

> **Status:** Phases 1–4 of the design document are implemented. After the first version, some parts that had been written from scratch
> (loading the XDP program, YAML, WebSocket, charts) were replaced with the libraries named in the design document.
> Functions have been checked in the development environment. Still to do: running the new XDP program on a real kernel,
> performance on real NICs (2 million packets/s), and verification against real routers (phase 5).
> See "Items to verify on real hardware" below.

## Requirements

| Item | Details |
| --- | --- |
| OS | Ubuntu 24.04 LTS (Linux kernel 6.8) |
| Privileges | root (or CAP_NET_ADMIN, CAP_NET_RAW, CAP_BPF, CAP_SYS_ADMIN, CAP_NET_BIND_SERVICE) |
| NIC | NICs with AF_XDP zero-copy support are recommended (Intel E810/X710, NVIDIA ConnectX-5 or later, etc.). Ports A and B on separate physical ports, 10G or faster |
| Hardware (guideline) | 8 or more CPU cores, 16 GB or more memory |
| Build | Go 1.25 or later (the Go in Ubuntu 24.04's apt is too old; install it from https://go.dev/dl/. Go modules are fetched automatically). Node.js (npm) only if you change the Web UI |

## Build and install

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

Configure the addresses used in the test settings on the port A and port B interfaces. RouteVolley checks that they are configured and reports an error if they are not.

```sh
sudo ip addr add 192.0.2.1/30 dev ens1f0          # port A
sudo ip -6 addr add 2001:db8:a::1/64 dev ens1f0
sudo ip addr add 198.51.100.1/30 dev ens1f1       # port B
sudo ip -6 addr add 2001:db8:b::1/64 dev ens1f1
```

The system configuration (`/etc/routevolley/config.yaml`) names the interfaces and the CPUs to use. See `deploy/config.example.yaml` for an example.

```yaml
web:
  listen: "0.0.0.0:8080"
data_dir: "/var/lib/routevolley"
ports:
  a: { ifname: "ens1f0", xdp_mode: "auto", queues: 0 }   # 0 = all queues
  b: { ifname: "ens1f1", xdp_mode: "auto", queues: 0 }
cpu:
  tx_cores: [2, 3]
  rx_cores: [4, 5]
```

### 2. Prepare the DUT (prerequisites in chapter 2 of the design document)

- There must be **no default route or aggregate route** that covers the test prefixes. If there is one, the pre-check detects it and the test does not start
- Routes learned from the eBGP peer on the port A side must go into the FIB as they are (not dropped by filters or maximum-prefix)
- The DUT must accept probes on the port B side interface and route them

### 3. Test from the Web UI

```sh
sudo routevolley serve -c /etc/routevolley/config.yaml
```

Open `http://<tester>:8080/` in a browser, save the settings on "Test settings", and start the test on "Run test".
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

## Test environments without hardware

There are two environments for checking functions without real hardware. In both, AF_XDP on veth runs in copy mode, so they are **for functional checks only** (up to about 100,000 routes).

### FRRouting as the DUT (the setup in the design document)

```sh
sudo apt install frr iproute2
sudo testenv/setup.sh up        # FRR (AS65000) in netns rv-dut, rvA / rvB on the tester side
sudo routevolley run -c testenv/config.yaml -t testenv/test-frr.json
sudo testenv/setup.sh status    # BGP state and the number of routes in the DUT's FIB
sudo testenv/setup.sh down
```

### fakedut (a software DUT that does not need FRR)

fakedut creates its own veth pairs and network namespace, receives routes over passive eBGP, and forwards only probes to routes it has "installed in the FIB".
You can set the installation rate, so you can create conditions where the shape of the convergence curve is known in advance (design document V-04). The veth pairs are removed when it exits.

```sh
sudo bin/fakedut -rate 20000                      # install 20,000 routes/s into the FIB
sudo bin/routevolley serve -c testenv/fakedut/config.yaml
sudo bin/fakedut -default                         # with a default route (pre-check failure, V-05)
sudo bin/fakedut -reject 1000                     # do not install 1 route in every 1000 (unreached prefixes, V-06)
sudo bin/fakedut -net-a 203.0.113.0/30            # on hosts where 192.0.2.0/30 is already in use
```

## Test results

Results are saved in `<data_dir>/results/<test ID>/` (test IDs look like `20261204-153000-001`).

| File | Contents |
| --- | --- |
| meta.json | Test conditions, tool version, NIC and AF_XDP mode, start and end times, end reason, key metrics, BGP and probe statistics |
| arrivals.bin | Per prefix ID: first and last arrival (ns from T0, -1 if never reached) and receive count. `RVA1` + count (uint32) + fixed 20-byte records (little-endian) |
| curve.csv | Cumulative curve in 10 ms steps: `elapsed_ms, reached, reached_ratio, reached_v4, reached_ratio_v4, reached_v6, reached_ratio_v6` |
| events.log | BGP events, state changes and warnings, in English (prefixed with `[T0+seconds]` after T0) |
| events.jsonl | The same events as message IDs and parameters, one JSON object per line (`at`, `t0_ns`, `msg`, `line`), so that the Web UI can show them in either language |

Export formats (`GET /api/tests/{id}/export?format=...`):
`csv` (cumulative curve), `prefix_csv` (`prefix_id, prefix, probe_addr, first_arrival_us, last_arrival_us, rx_count`; empty for unreached prefixes), `json` (key metrics and test conditions).
All elapsed times count from T0, the moment RouteVolley starts writing the first UPDATE and starts sending probes.

Key metrics: first arrival; time to reach 50%, 90%, 99% and 100% (100% = convergence time); UPDATE send completion time; reach ratio and number of unreached prefixes; numbers of probes sent, received and discarded; receive drops; late TX periods. When IPv4 and IPv6 are tested together, the metrics are also given per address family.

## API

Everything you can do in the Web UI can also be done through the API. There is no authentication yet, so use it only on internal networks.

| Method | Path | Description |
| --- | --- | --- |
| GET | /api/status | Current state, progress, BGP sessions, ports, latest result |
| GET / PUT | /api/config | Get or update the current test settings (PUT also returns the validation result) |
| GET | /api/config/default | Default test settings |
| POST | /api/config/validate | Validate test settings only |
| GET / POST / DELETE | /api/profiles, /api/profiles/{name} | List, get, save (`{"name","config"}`) and delete settings profiles |
| POST | /api/tests | Start a test (current settings if the body is empty). Returns the test ID |
| POST | /api/tests/{id}/stop | Stop a test (`current` for the running test) |
| GET | /api/tests | List of test results |
| GET / DELETE | /api/tests/{id} | Get (meta.json) or delete a test result |
| GET | /api/tests/{id}/curve | Cumulative curve (10 ms steps) |
| GET | /api/tests/{id}/unreached?limit=N | Unreached prefixes |
| GET | /api/tests/{id}/events | Event log (text). `?format=json` returns the events as message IDs and parameters |
| GET | /api/tests/{id}/export?format=csv\|prefix_csv\|json | CSV / JSON export |
| WS | /api/ws | Push of progress (every second), state changes and events |
| GET | /api/i18n/{lang} | Message catalog for the Web UI (`en` / `ja`) |

```sh
curl -X PUT  --data @test.json http://tester:8080/api/config
curl -X POST http://tester:8080/api/tests
curl http://tester:8080/api/tests/20261204-153000-001
curl -H 'Accept-Language: ja' -X POST http://tester:8080/api/config/validate --data @test.json   # messages in Japanese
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
internal/routegen/  route generation, probe addresses, overlap checks
internal/probe/     probe format, AF_XDP / AF_PACKET I/O, XDP program (cilium/ebpf), send pacing, arrival records
internal/engine/    test sequence (6 states)
internal/store/     result storage, metrics and cumulative curves, CSV export
internal/api/       REST API, WebSocket (coder/websocket)
internal/config/    system configuration (YAML, go.yaml.in/yaml/v3), test settings
internal/i18n/      message catalog (locales/en.json, locales/ja.json) and formatting of messages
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
| Interface addresses | — | Not configured by the tool. It checks that they are configured, and if not, reports an error with an `ip addr add` example | To avoid changing the tester's network settings without asking |
| BGP sessions | — | Established for each test and closed with Cease after Finishing (withdrawal and waiting time) | Matches the state diagram (Waiting for BGP → … → Finishing → Idle) |
| Late sending | Late if a period's probes cannot all be sent within the period | Late if sending ends more than 1% of the period (at least 1 ms) after the end of the period | So that tiny scheduling jitter (around 0.1 ms) is not counted as late |
| API | Table in chapter 11 | Added: `DELETE /api/tests/{id}`, `POST /api/config/validate`, `GET /api/tests/{id}/unreached`, `/events`, `/api/system` | Needed by the Web UI |
| Test tools | Test environment with netns + FRR | Also fakedut (a software DUT that does not need FRR) | The FIB installation rate can be controlled, which makes V-04 to V-06 easy to check |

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

## Items to verify on real hardware

### Phase 1 (AF_XDP performance)

- [x] `sudo go test ./internal/probe -run XDPFilter -v` passes (runs the XDP program in the kernel to check that only probes are redirected to AF_XDP; checked on the test machine on 2026-12-11)
- [ ] `probe-bench` sends and receives 2 million packets/s for 60 seconds without loss, for both IPv4 and IPv6 (V-01)
- [ ] The receive and send modes shown are `zerocopy/native` (if not, check the NIC driver and `xdp_mode`)
- [ ] With a suitable combination of `-tx-cores` / `-rx-cores` and the number of workers, there are no late TX periods
- [ ] AF_XDP sockets are bound to all receive queues of the NIC (shown as "queues n/m" in the result)

### Phase 2 (BGP)

- [ ] With FRRouting (`testenv/setup.sh`), advertise 1 million IPv4 + 1 million IPv6 routes and check that FRR learns the same number (V-03), and that it goes back to 0 after withdrawal (checked with 50,000 IPv4 + 50,000 IPv6)
- [x] **IPv6 route advertisement and tests** (MP_REACH/MP_UNREACH checked with FRR and fakedut in the test environments; not yet with a real router)
- [ ] Writing UPDATEs for 2 million routes completes within 1 second (V-02; unless limited by the DUT's receive window)
- [ ] Passive connection (DUT connects to the tester), a DUT without Extended Message support, IPv4 and IPv6 in a single session

### Phase 3 (test engine)

- [x] In a test environment, a test runs to the end and all prefixes are reached and the cumulative curve is written
- [x] With a default route on the DUT, the test stops at the pre-check (V-05); with some routes filtered, unreached prefixes are reported correctly (V-06) (checked with fakedut `-default` / `-reject`; not yet with a real router)
- [x] Ten runs in a row under the same conditions all end normally (V-07; checked with FRR in the test environment)

### Phase 4 (Web UI)

- [x] Everything from settings to comparing results can be done in the browser alone (checked with fakedut on the test machine)
- [ ] No broken layout or untranslated text in either English or Japanese
- [ ] With results of 2 million routes and a long timeout, the ECharts charts (zoom, tooltips, PNG export) stay smooth
- [ ] For a test with 2 million routes, the result details and the per-prefix CSV export finish in a practical time

## License

MIT License ([LICENSE](LICENSE))

The binary includes the following third-party software. The full license texts and NOTICE files are in `web/dist/THIRD_PARTY_LICENSES.txt` (served at `/THIRD_PARTY_LICENSES.txt` by the Web UI).

| Software | License | Used for |
| --- | --- | --- |
| [cilium/ebpf](https://github.com/cilium/ebpf) | MIT | Loading and attaching the XDP program |
| [coder/websocket](https://github.com/coder/websocket) | ISC | Progress push (WebSocket) |
| [go.yaml.in/yaml/v3](https://github.com/yaml/go-yaml) | MIT / Apache-2.0 | Reading the system configuration |
| [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys) | BSD-3-Clause | Used by cilium/ebpf |
| [Apache ECharts](https://echarts.apache.org/) | Apache-2.0 | Charts in the Web UI |
| [ZRender](https://github.com/ecomfe/zrender) | BSD-3-Clause | Used by ECharts |
| [tslib](https://github.com/microsoft/tslib) | 0BSD | Used by ECharts |
