#!/bin/sh
# Offline build of tosedit from the local Go module cache.
set -e
cd "$(dirname "$0")"
export GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod CGO_ENABLED=1
go build -o tosedit.exe .
echo "built $(pwd)/tosedit.exe"
