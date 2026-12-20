# Changelog

Versions follow [Semantic Versioning](https://semver.org/). While the major version is 0, the API, the settings and the result files may change between minor versions.

## [0.1.0] - 2026-12-21

First release.

### Features

- Convergence tests: advertises up to 2 million IPv4/IPv6 routes over eBGP in one burst, sends a UDP probe to every prefix once per second, and records when each prefix is first reached. Pre-check for existing routes, withdrawal after the test, cumulative curve in 10 ms steps, time to 50/90/99/100%
- Probes over AF_XDP (zero-copy, copy or generic mode), with AF_PACKET as a fallback
- Route injection: advertises routes and holds them until stopped, by increment or with the prefix length distribution of the Internet, with COMMUNITY, LARGE_COMMUNITY and a longer AS_PATH
- Port settings: RouteVolley sets the VLAN and the IPv4/IPv6 addresses of ports A and B, and refuses interfaces that look like the management interface
- Web UI, REST API, WebSocket progress and command-line tools, in English and Japanese. Results can be compared and exported as CSV and JSON
- Login with local accounts (admin and user), expiry dates, API tokens, an operation log, and HTTPS with a given or self-signed certificate
- `probe-bench` to check the packet rate of the tester itself
- `install.sh` to install, update and uninstall, with a systemd unit

### Known limitations

- The probe period is fixed at 1 second
- NICs whose driver has no AF_XDP zero-copy support run in copy mode, which is slower
- eBGP only, with one DUT at a time
- Planned, not included: withdrawal convergence tests (F-13), full-table simulation (F-14), MRT input (F-15), advertisement rate control (F-16), automatic repetition (F-17)

[0.1.0]: https://github.com/kt-yamaguchi/RouteVolley/releases/tag/v0.1.0
