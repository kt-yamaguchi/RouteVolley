#!/bin/sh
# Builds the Web UI into web/dist (embedded into the Go binary).
set -eu
cd "$(dirname "$0")"
TSC=${TSC:-tsc}
"$TSC" -p tsconfig.json
cp static/index.html static/style.css dist/
