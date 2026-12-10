#!/usr/bin/env sh
# Runs WasmGate validation checks used by CI and local development.
# Usage: ./scripts/check.sh [--list] [--all|--go|--dotnet] [specific flags]
set -eu

usage() {
  cat <<'EOF'
Usage: scripts/check.sh [options]
  --list           Print selected commands
  --all            Run Go and .NET checks
  --go             Run Go checks (default when no scope selected)
  --dotnet         Run .NET checks
  --gofmt          gofmt -l . must be empty
  --go-vet         go vet ./...
  --go-test        go test -count=1 ./...
  --golangci-lint  golangci-lint run
  --dotnet-build   dotnet build control-plane/WasmGate.Control.sln -c Release
  --dotnet-format  dotnet format control-plane/WasmGate.Control.sln --verify-no-changes --no-restore
  --dotnet-test    dotnet test control-plane/WasmGate.Control.sln -c Release --no-build --no-restore
EOF
}

LIST=0 ALL=0 GO=0 DOTNET=0
GOFMT=0 GOVET=0 GOTEST=0 GOLINT=0 DNB=0 DNF=0 DNT=0
for arg in "$@"; do
  case "$arg" in
    --list) LIST=1 ;;
    --all) ALL=1 ;;
    --go) GO=1 ;;
    --dotnet) DOTNET=1 ;;
    --gofmt) GOFMT=1 ;;
    --go-vet) GOVET=1 ;;
    --go-test) GOTEST=1 ;;
    --golangci-lint) GOLINT=1 ;;
    --dotnet-build) DNB=1 ;;
    --dotnet-format) DNF=1 ;;
    --dotnet-test) DNT=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "Unknown arg: $arg" >&2; usage; exit 2 ;;
  esac
done

if [ "$ALL" -eq 1 ]; then GO=1; DOTNET=1; fi
SPECIFIC=$((GOFMT+GOVET+GOTEST+GOLINT+DNB+DNF+DNT))
if [ "$SPECIFIC" -eq 0 ] && [ "$GO" -eq 0 ] && [ "$DOTNET" -eq 0 ]; then GO=1; fi

run() { echo "==> $1"; shift; "$@"; }

want() {
  name=$1 scope=$2 flag=$3
  if [ "$SPECIFIC" -gt 0 ]; then [ "$flag" -eq 1 ]; return $?; fi
  if [ "$scope" = Go ] && [ "$GO" -eq 1 ]; then return 0; fi
  if [ "$scope" = DotNet ] && [ "$DOTNET" -eq 1 ]; then return 0; fi
  return 1
}

if [ "$LIST" -eq 1 ]; then
  want gofmt Go "$GOFMT" && echo "[Go] gofmt -l . (must be empty)"
  want go-vet Go "$GOVET" && echo "[Go] go vet ./..."
  want go-test Go "$GOTEST" && echo "[Go] go test -count=1 ./..."
  want golangci-lint Go "$GOLINT" && echo "[Go] golangci-lint run"
  want dotnet-build DotNet "$DNB" && echo "[DotNet] dotnet build control-plane/WasmGate.Control.sln -c Release"
  want dotnet-format DotNet "$DNF" && echo "[DotNet] dotnet format control-plane/WasmGate.Control.sln --verify-no-changes --no-restore"
  want dotnet-test DotNet "$DNT" && echo "[DotNet] dotnet test control-plane/WasmGate.Control.sln -c Release --no-build --no-restore"
  exit 0
fi

ran=0
if want gofmt Go "$GOFMT"; then
  run "gofmt -l . (must be empty)" sh -c 'files=$(gofmt -l .); if [ -n "$files" ]; then echo "$files"; exit 1; fi'; ran=1
fi
if want go-vet Go "$GOVET"; then run "go vet ./..." go vet ./...; ran=1; fi
if want go-test Go "$GOTEST"; then run "go test -count=1 ./..." go test -count=1 ./...; ran=1; fi
if want golangci-lint Go "$GOLINT"; then run "golangci-lint run" golangci-lint run; ran=1; fi
if want dotnet-build DotNet "$DNB"; then run "dotnet build control-plane/WasmGate.Control.sln -c Release" dotnet build control-plane/WasmGate.Control.sln -c Release; ran=1; fi
if want dotnet-format DotNet "$DNF"; then run "dotnet format control-plane/WasmGate.Control.sln --verify-no-changes --no-restore" dotnet format control-plane/WasmGate.Control.sln --verify-no-changes --no-restore; ran=1; fi
if want dotnet-test DotNet "$DNT"; then run "dotnet test control-plane/WasmGate.Control.sln -c Release --no-build --no-restore" dotnet test control-plane/WasmGate.Control.sln -c Release --no-build --no-restore; ran=1; fi

if [ "$ran" -eq 0 ]; then echo "No checks selected." >&2; exit 2; fi
echo "All selected checks passed."
