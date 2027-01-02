#!/usr/bin/env bash
set -euo pipefail

REPO_URL="https://github.com/Rutytoi220/norestart"
BIN_NAME="norestart"
BIN_DIR="${HOME}/.local/bin"

echo "Installing ${BIN_NAME} from ${REPO_URL}..."
mkdir -p "${BIN_DIR}"

if ! command -v go >/dev/null 2>&1; then
    echo "Error: Go is required to build ${BIN_NAME}." >&2
    exit 1
fi

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "${TMP_DIR}"' EXIT

git clone --depth 1 "${REPO_URL}.git" "${TMP_DIR}/src"
(
    cd "${TMP_DIR}/src"
    go build -o "${BIN_DIR}/${BIN_NAME}" ./cmd/norestart
)

echo ""
echo "Done! Installed ${BIN_DIR}/${BIN_NAME}."
echo "(Make sure ~/.local/bin is in your PATH)"
