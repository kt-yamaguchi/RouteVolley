#!/bin/sh
# Builds the Web UI into web/dist (embedded into the Go binary).
# Needs Node.js and Go; run `npm ci` in web/ once to install TypeScript, esbuild and ECharts.
set -eu
cd "$(dirname "$0")"
if [ ! -x node_modules/.bin/esbuild ]; then
	echo "web/node_modules is missing: run npm ci in web/" >&2
	exit 1
fi
node_modules/.bin/tsc -p tsconfig.json
rm -rf dist
mkdir dist
meta=$(mktemp)
trap 'rm -f "$meta"' EXIT
node_modules/.bin/esbuild src/app.ts --bundle --format=esm --target=es2020 --minify \
	--legal-comments=none --metafile="$meta" --outfile=dist/app.js
cp static/index.html static/style.css dist/

# Licenses of everything linked into the binaries: npm packages actually
# bundled into app.js, and Go modules of routevolley / probe-bench (Linux).
out=dist/THIRD_PARTY_LICENSES.txt
section() { # name, dir
	printf '\n==============================================================================\n%s\n==============================================================================\n' "$1" >>"$out"
	found=0
	for f in "$2"/LICENSE* "$2"/LICENCE* "$2"/COPYING* "$2"/NOTICE*; do
		[ -f "$f" ] || continue
		printf '\n--- %s ---\n\n' "$(basename "$f")" >>"$out"
		cat "$f" >>"$out"
		found=1
	done
	if [ "$found" = 0 ]; then
		echo "No license file found for $1 ($2)" >&2
		exit 1
	fi
}
printf 'Third-party software included in RouteVolley and its licenses\n' >"$out"
for pkg in $(node -e '
	const m = JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"));
	const s = new Set();
	for (const f of Object.keys(m.inputs)) { const x = f.match(/node_modules\/((?:@[^/]+\/)?[^/]+)\//); if (x) s.add(x[1]); }
	console.log([...s].sort().join("\n"));' "$meta"); do
	ver=$(node -p "require('./node_modules/$pkg/package.json').version")
	section "$pkg $ver (npm)" "node_modules/$pkg"
done
GOOS=linux go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' \
	../cmd/routevolley ../cmd/probe-bench | sort -u | while read -r path ver dir; do
	section "$path $ver (Go)" "$dir"
done
