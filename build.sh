#!/bin/sh
# Builds Finestra for Windows and Linux into dist/. VERSION (e.g. 0.1.0) is shown in the
# app.
set -e
cd "$(dirname "$0")"
mkdir -p dist
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=${VERSION:-0.2.0}" -o dist/Finestra.exe .
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=${VERSION:-0.2.0}" -o dist/finestra-linux-x64 .
ls -lh dist
