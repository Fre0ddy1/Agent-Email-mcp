#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

echo "==> [1/7] Checking web dependencies..."
if [ ! -d "web/node_modules" ]; then
  npm --prefix web ci
fi

echo "==> [2/7] Running web lint..."
npm --prefix web run lint

echo "==> [3/7] Running web typecheck..."
npm --prefix web run typecheck

echo "==> [4/7] Running web unit tests..."
npm --prefix web run test

echo "==> [5/7] Building web bundle..."
npm --prefix web run build

echo "==> [6/7] Running go vet & staticcheck..."
go vet ./cmd/... ./internal/... ./web
go run honnef.co/go/tools/cmd/staticcheck@latest ./cmd/... ./internal/... ./web

echo "==> [7/7] Running go test & go build..."
if [ "$(uname -s)" = "Linux" ]; then
  go test -race ./cmd/... ./internal/... ./web -count=1
else
  go test ./cmd/... ./internal/... ./web -count=1
fi
go build ./cmd/mailmcp

echo "==> All checks PASSED."
