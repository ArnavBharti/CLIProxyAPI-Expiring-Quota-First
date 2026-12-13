#!/bin/sh
set -eu
umask 077
cd "$(dirname "$0")"
: "${1:?provide an absolute output path for the native library}"
export GOTOOLCHAIN=local
go mod verify
go vet ./...
go test -race -mod=readonly ./...
go build -trimpath -mod=readonly -buildmode=c-shared -ldflags="-X main.version=0.2.0-local" -o "$1" .
shasum -a 256 "$1"
