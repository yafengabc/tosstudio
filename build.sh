#!/bin/sh
# Build tosstudio (pure Go, cgo-free: modernc.org/tk9.0).
set -e
cd "$(dirname "$0")"
CGO_ENABLED=0 go build -o tosstudio.exe .
echo "built $(pwd)/tosstudio.exe"
