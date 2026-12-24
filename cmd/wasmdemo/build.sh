#!/bin/sh
# build.sh [OUTDIR] - build Ombrine for the web (see README.md):
# OUTDIR/browser.wasm (+ .gz), and the native wasmdemo and wsproxy tools.
set -e
out=${1:-wasmdemo-out}
mkdir -p "$out"
out=$(cd "$out" && pwd)
cd "$(dirname "$0")/../.."
# wasm_exec.js must come from the toolchain that builds the module
if ! cmp -s "$(go env GOROOT)/lib/wasm/wasm_exec.js" cmd/wasmdemo/wasm_exec.js; then
	echo "build.sh: cmd/wasmdemo/wasm_exec.js differs from $(go env GOROOT)/lib/wasm/wasm_exec.js; copy it over" >&2
	exit 1
fi
GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o "$out/browser.wasm" ./cmd/browser
gzip -9 -k -f "$out/browser.wasm"
go build -o "$out/" ./cmd/wasmdemo ./cmd/wsproxy
ls -l "$out"
