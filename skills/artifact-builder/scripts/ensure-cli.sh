#!/usr/bin/env sh
set -eu

# Self-contained CLI bootstrap for this Skill package.
# Downloads the matching artifact-cli binary ONLY into this Skill's local bin/ directory.

SCRIPT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
SKILL_DIR="$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)"
BIN_DIR="${SKILL_DIR}/.cache/bin"

RAW_OS="${ARTIFACT_CLI_OS:-$(uname -s)}"
RAW_ARCH="${ARTIFACT_CLI_ARCH:-$(uname -m)}"

case "${RAW_OS}" in
  Linux*|linux)
    OS="linux"
    EXT=""
    ;;
  Darwin*|darwin)
    OS="darwin"
    EXT=""
    ;;
  MINGW*|MSYS*|CYGWIN*|Windows_NT|windows)
    OS="windows"
    EXT=".exe"
    ;;
  *)
    printf 'ensure-cli: unsupported operating system: %s\n' "${RAW_OS}" >&2
    exit 1
    ;;
esac

case "${RAW_ARCH}" in
  x86_64|amd64|AMD64)
    ARCH="amd64"
    ;;
  arm64|aarch64|ARM64)
    ARCH="arm64"
    ;;
  *)
    printf 'ensure-cli: unsupported CPU architecture: %s\n' "${RAW_ARCH}" >&2
    exit 1
    ;;
esac

BIN_PATH="${BIN_DIR}/artifact-cli${EXT}"
ASSET_NAME="artifact-cli-${OS}-${ARCH}${EXT}"

if [ "${ARTIFACT_CLI_FORCE_DOWNLOAD:-0}" != "1" ] && [ -f "${BIN_PATH}" ] && [ -x "${BIN_PATH}" ]; then
  printf '%s\n' "${BIN_PATH}"
  exit 0
fi

if [ $# -ge 1 ] && [ -n "$1" ]; then
  SERVER_URL="$1"
elif [ -n "${ARTIFACT_SERVER_URL:-}" ]; then
  SERVER_URL="${ARTIFACT_SERVER_URL}"
elif [ -n "${ARTIFACT_SERVER:-}" ]; then
  SERVER_URL="${ARTIFACT_SERVER}"
else
  SERVER_URL="https://artifacts.catsco.cc:18443"
fi
SERVER_URL="${SERVER_URL%/}"
DOWNLOAD_URL="${SERVER_URL}/dl/${ASSET_NAME}"

mkdir -p "${BIN_DIR}"
TMP_PATH="${BIN_PATH}.tmp.$$"
trap 'rm -f "${TMP_PATH}"' EXIT INT TERM

if command -v curl >/dev/null 2>&1; then
  curl -fsSL -o "${TMP_PATH}" "${DOWNLOAD_URL}"
elif command -v wget >/dev/null 2>&1; then
  wget -qO "${TMP_PATH}" "${DOWNLOAD_URL}"
else
  printf 'ensure-cli: neither curl nor wget is available to download %s\n' "${DOWNLOAD_URL}" >&2
  exit 1
fi

if [ ! -s "${TMP_PATH}" ]; then
  printf 'ensure-cli: downloaded binary from %s is empty\n' "${DOWNLOAD_URL}" >&2
  exit 1
fi

chmod +x "${TMP_PATH}"
mv -f "${TMP_PATH}" "${BIN_PATH}"
trap - EXIT INT TERM

printf '%s\n' "${BIN_PATH}"
