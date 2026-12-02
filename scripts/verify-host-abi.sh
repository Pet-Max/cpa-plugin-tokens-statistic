#!/usr/bin/env bash
set -euo pipefail

# Verify the unmodified baseline tokens-statistic plugin artifact against a real
# upstream CLIProxyAPI v7 or v8 plugin host (sdk/pluginhost) in a disposable
# temporary Go module, without mutating the repository's source files or go.mod.
#
# Usage:
#   bash scripts/verify-host-abi.sh <v7|v8> [plugin-artifact] [local-cpa-dir]
#
# Examples:
#   bash scripts/verify-host-abi.sh v7
#   bash scripts/verify-host-abi.sh v8 ./tokens-statistic.so
#   bash scripts/verify-host-abi.sh v8 ./tokens-statistic.so /path/to/CLIProxyAPI

ROOT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
SDK_MAJOR=${1:-}
ARTIFACT=${2:-}
LOCAL_CPA_DIR=${3:-}

if [[ "$SDK_MAJOR" != "v7" && "$SDK_MAJOR" != "v8" ]]; then
  printf 'usage: %s <v7|v8> [plugin-artifact] [local-cpa-dir]\n' "${BASH_SOURCE[0]}" >&2
  exit 2
fi

UPSTREAM_MODULE="github.com/router-for-me/CLIProxyAPI/${SDK_MAJOR}"
HOST_OS=$(go env GOHOSTOS)
case "$HOST_OS" in
  windows) PLUGIN_EXT=".dll"; EXE_EXT=".exe" ;;
  darwin)  PLUGIN_EXT=".dylib"; EXE_EXT="" ;;
  *)       PLUGIN_EXT=".so"; EXE_EXT="" ;;
esac

# Resolve directory paths into native Go-compatible form (Windows drive paths
# under Git Bash/MSYS2) so go.mod replace directives and CLI flags work reliably.
resolve_dir() {
  if [[ "$HOST_OS" == "windows" ]]; then
    (cd "$1" && (pwd -W 2>/dev/null || pwd))
  else
    (cd "$1" && pwd)
  fi
}

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/tokens-statistic-host-abi-runner.XXXXXX")
WORK_DIR=$(resolve_dir "$WORK_DIR")
trap 'rm -rf -- "$WORK_DIR"' EXIT

if [[ -z "$ARTIFACT" ]]; then
  ARTIFACT="$WORK_DIR/tokens-statistic${PLUGIN_EXT}"
  printf 'Building unmodified baseline plugin artifact: %s\n' "$ARTIFACT"
  (
    cd "$ROOT_DIR"
    if [[ -z "${CC:-}" && "$HOST_OS" == "windows" ]] && ! command -v gcc >/dev/null 2>&1 && command -v zig >/dev/null 2>&1; then
      if [[ "$(go env GOHOSTARCH)" == "arm64" ]]; then
        export CC="zig cc -target aarch64-windows-gnu"
      else
        export CC="zig cc -target x86_64-windows-gnu"
      fi
    fi
    CGO_ENABLED=1 go build -buildmode=c-shared -trimpath -buildvcs=false -o "$ARTIFACT" .
  )
else
  [[ -f "$ARTIFACT" ]] || {
    printf 'Plugin artifact not found: %s\n' "$ARTIFACT" >&2
    exit 1
  }
  ARTIFACT="$(resolve_dir "$(dirname "$ARTIFACT")")/$(basename "$ARTIFACT")"
fi

if [[ -n "$LOCAL_CPA_DIR" ]]; then
  [[ -d "$LOCAL_CPA_DIR" ]] || {
    printf 'Local CLIProxyAPI directory not found: %s\n' "$LOCAL_CPA_DIR" >&2
    exit 1
  }
  LOCAL_MODULE_DIR=$(resolve_dir "$LOCAL_CPA_DIR")
  UPSTREAM_VERSION="local:$(basename "$LOCAL_MODULE_DIR")"
else
  UPSTREAM_VERSION=$(go list -m -f '{{.Version}}' "${UPSTREAM_MODULE}@latest")
fi

HARNESS_DIR="$WORK_DIR/harness"
mkdir -p "$HARNESS_DIR"

sed -e '1s|^//go:build ignore[[:space:]]*$||' \
    -e "s|github.com/router-for-me/CLIProxyAPI/v7/|${UPSTREAM_MODULE}/|g" \
    "$ROOT_DIR/scripts/host_abi_smoke.go" > "$HARNESS_DIR/main.go"

HARNESS_BIN="$WORK_DIR/host-abi-smoke${EXE_EXT}"

(
  cd "$HARNESS_DIR"
  go mod init tokens-statistic-host-abi-smoke >/dev/null 2>&1
  if [[ -n "$LOCAL_CPA_DIR" ]]; then
    go mod edit -require="${UPSTREAM_MODULE}@${SDK_MAJOR}.0.0-local" -replace="${UPSTREAM_MODULE}=${LOCAL_MODULE_DIR}"
  else
    go mod edit -require="${UPSTREAM_MODULE}@${UPSTREAM_VERSION}"
  fi
  go mod tidy

  MODULE_DIR=$(go list -m -f '{{.Dir}}' "${UPSTREAM_MODULE}")
  [[ -n "$MODULE_DIR" && -f "$MODULE_DIR/sdk/pluginabi/types.go" ]] || {
    printf 'Unable to locate sdk/pluginabi/types.go for %s (%s)\n' "$UPSTREAM_MODULE" "$UPSTREAM_VERSION" >&2
    exit 1
  }
  grep -Eq 'ABIVersion[[:space:]]+uint32[[:space:]]*=[[:space:]]*1' \
    "$MODULE_DIR/sdk/pluginabi/types.go" || {
    printf 'Upstream %s (%s) does not declare ABIVersion = 1\n' "$UPSTREAM_MODULE" "$UPSTREAM_VERSION" >&2
    exit 1
  }

  if [[ "$HOST_OS" == "windows" ]]; then
    go build -o "$HARNESS_BIN" .
  else
    CGO_ENABLED=1 go build -o "$HARNESS_BIN" .
  fi
  "$HARNESS_BIN" -plugin "$ARTIFACT" -sdk-major "$SDK_MAJOR" -host-version "$UPSTREAM_VERSION"
)
