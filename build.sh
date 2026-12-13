#!/bin/bash
# Test and build ask-db in throwaway containers (Go, and Postgres for the SQL checks), check it with govulncheck, and
# install it to /usr/local/bin/ask-db. Then: systemctl restart ask-db
#   ./build.sh          everything
#   ./build.sh test     tests only, nothing installed
set -euo pipefail
cd "$(dirname "$0")"
GO_IMAGE=golang:1.27-alpine
mkdir -p /var/cache/ask-db-go
docker run --rm --network host -v "$PWD":/src -v /var/cache/ask-db-go:/go/pkg/mod -w /src "$GO_IMAGE" sh -c '
  go mod tidy && test -z "$(gofmt -l .)" && go vet ./... && go test ./... &&
  CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/ask-db ./cmd/ask-db &&
  go run golang.org/x/vuln/cmd/govulncheck@latest ./...'
tests/sql/test.sh
if [[ ${1:-} == test ]]; then
  rm -rf bin
  echo "Tests passed"
  exit 0
fi
install -o root -g root -m 755 bin/ask-db /usr/local/bin/ask-db
rm -rf bin
echo "Installed /usr/local/bin/ask-db"
