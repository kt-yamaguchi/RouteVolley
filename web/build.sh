#!/bin/sh
# Builds the Web UI into web/dist (embedded into the Go binary).
# Needs Node.js; run `npm ci` in web/ once to install TypeScript, esbuild and ECharts.
set -eu
cd "$(dirname "$0")"
if [ ! -x node_modules/.bin/esbuild ]; then
	echo "web/node_modules がありません。web で npm ci を実行してください" >&2
	exit 1
fi
node_modules/.bin/tsc -p tsconfig.json
rm -rf dist
mkdir dist
node_modules/.bin/esbuild src/app.ts --bundle --format=esm --target=es2020 --minify --legal-comments=linked --outfile=dist/app.js
cp static/index.html static/style.css dist/
