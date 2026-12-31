#!/bin/sh
# Builds Finestra for Windows into dist/. VERSION (e.g. 0.1.0) is shown in the
# app.
set -e
cd "$(dirname "$0")"
mkdir -p dist
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=${VERSION:-0.1.3}" -o dist/Finestra.exe .
ls -lh dist
