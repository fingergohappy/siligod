#!/usr/bin/env bash
# One-click installer for siligod (Linux & macOS, amd64 & arm64, zero-CGO static binary).
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash
#   curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version v0.1.0
#   curl -fsSL https://raw.githubusercontent.com/fingergohappy/siligod/main/install.sh | bash -s -- --version nightly --dir /usr/local/bin

set -euo pipefail

REPO="${SILIGOD_REPO:-fingergohappy/siligod}"
VERSION="${SILIGOD_VERSION:-latest}"
INSTALL_DIR="${SILIGOD_INSTALL_DIR:-${HOME}/.local/bin}"
VERIFY_SHA256=1
SERVICE_ROLE=""

usage() {
  cat <<'EOF'
siligod installer — download and install prebuilt static binary from GitHub Releases

Usage:
  install.sh [options]

Options:
  --version <ver>     Release tag to install: latest (default), nightly, or vX.Y.Z
  --dir <path>        Install directory (default: ~/.local/bin)
  --repo <owner/repo> GitHub repository (default: fingergohappy/siligod)
  --service <role>    Optionally run `siligod service install` after install (hub | node)
  --no-verify         Skip SHA256 checksum verification
  -h, --help          Show this help message

Environment variables:
  SILIGOD_VERSION, SILIGOD_INSTALL_DIR, SILIGOD_REPO
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --version)
      VERSION="${2:?missing value for --version}"
      shift 2
      ;;
    --version=*)
      VERSION="${1#*=}"
      shift
      ;;
    --dir)
      INSTALL_DIR="${2:?missing value for --dir}"
      shift 2
      ;;
    --dir=*)
      INSTALL_DIR="${1#*=}"
      shift
      ;;
    --repo)
      REPO="${2:?missing value for --repo}"
      shift 2
      ;;
    --repo=*)
      REPO="${1#*=}"
      shift
      ;;
    --service)
      SERVICE_ROLE="${2:?missing value for --service (hub|node)}"
      shift 2
      ;;
    --service=*)
      SERVICE_ROLE="${1#*=}"
      shift
      ;;
    --no-verify)
      VERIFY_SHA256=0
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Error: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ -n "${SERVICE_ROLE}" ] && [ "${SERVICE_ROLE}" != "hub" ] && [ "${SERVICE_ROLE}" != "node" ]; then
  echo "Error: --service must be 'hub' or 'node' (got: ${SERVICE_ROLE})" >&2
  exit 2
fi

detect_os() {
  case "$(uname -s)" in
    Linux) echo "linux" ;;
    Darwin) echo "darwin" ;;
    *)
      echo "Error: unsupported OS: $(uname -s) (supported: Linux, macOS)" >&2
      exit 1
      ;;
  esac
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo "amd64" ;;
    arm64|aarch64) echo "arm64" ;;
    *)
      echo "Error: unsupported architecture: $(uname -m) (supported: amd64, arm64)" >&2
      exit 1
      ;;
  esac
}

download() {
  local url="$1"
  local dest="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL --retry 3 --retry-delay 1 -o "${dest}" "${url}"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "${dest}" "${url}"
  else
    echo "Error: curl or wget is required to download siligod" >&2
    exit 1
  fi
}

sha256_file() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${file}" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "${file}" | awk '{print $1}'
  else
    echo ""
  fi
}

OS="$(detect_os)"
ARCH="$(detect_arch)"
ASSET="siligod-${OS}-${ARCH}.tar.gz"

if [ "${VERSION}" = "latest" ]; then
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
else
  BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
fi

TMP_DIR="$(mktemp -d)"
cleanup() {
  rm -rf "${TMP_DIR}"
}
trap cleanup EXIT

echo "==> Installing siligod (${VERSION}) for ${OS}/${ARCH}"
echo "    Source: ${BASE_URL}/${ASSET}"
download "${BASE_URL}/${ASSET}" "${TMP_DIR}/${ASSET}"

if [ "${VERIFY_SHA256}" -eq 1 ]; then
  download "${BASE_URL}/SHA256SUMS.txt" "${TMP_DIR}/SHA256SUMS.txt"
  EXPECTED="$(awk -v asset="${ASSET}" '$2 == asset || $2 == "*"asset {print $1; exit}' "${TMP_DIR}/SHA256SUMS.txt")"
  ACTUAL="$(sha256_file "${TMP_DIR}/${ASSET}")"
  if [ -z "${EXPECTED}" ]; then
    echo "Error: ${ASSET} not found in SHA256SUMS.txt" >&2
    exit 1
  fi
  if [ -z "${ACTUAL}" ]; then
    echo "Warning: neither sha256sum nor shasum found; skipping checksum verification" >&2
  elif [ "${EXPECTED}" != "${ACTUAL}" ]; then
    echo "Error: SHA256 mismatch for ${ASSET}" >&2
    echo "  expected: ${EXPECTED}" >&2
    echo "  actual:   ${ACTUAL}" >&2
    exit 1
  else
    echo "    SHA256 verified: ${ACTUAL}"
  fi
fi

tar -C "${TMP_DIR}" -xzf "${TMP_DIR}/${ASSET}" siligod

mkdir -p "${INSTALL_DIR}"
BIN_PATH="${INSTALL_DIR}/siligod"
TMP_BIN="${INSTALL_DIR}/.siligod.tmp.$$"
cp "${TMP_DIR}/siligod" "${TMP_BIN}"
chmod 755 "${TMP_BIN}"
mv -f "${TMP_BIN}" "${BIN_PATH}"

if [ "${OS}" = "darwin" ] && command -v xattr >/dev/null 2>&1; then
  xattr -d com.apple.quarantine "${BIN_PATH}" 2>/dev/null || true
fi

echo "==> Installed: ${BIN_PATH}"
"${BIN_PATH}" version

if [ -n "${SERVICE_ROLE}" ]; then
  echo "==> Installing background service (--${SERVICE_ROLE})"
  "${BIN_PATH}" service install "--${SERVICE_ROLE}"
fi

case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *)
    echo ""
    echo "Note: ${INSTALL_DIR} is not in your PATH. Add it to your shell profile:"
    echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
    ;;
esac

cat <<EOF

Quick Start:
  # 1. Start Hub (listen on all interfaces, set your access password)
  siligod hub --listen 0.0.0.0:7392 --token <your-password>

  # 2. Or install as an auto-starting user service (configure ~/.config/siligod/env first)
  siligod service install --hub

  # 3. Connect a remote Linux/macOS worker node to your Hub
  siligod node --hub ws://<hub-ip>:7392/ws/node --id <node-name> --secret <cluster-secret>
EOF
