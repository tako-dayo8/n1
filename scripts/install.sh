#!/bin/sh
# One-liner installer for n1 (macOS / Linux / WSL2)
# Usage:
#   curl -LsSf https://github.com/tako-dayo8/n1/releases/latest/download/install.sh | sh
#
# Environment variables:
#   N1_VERSION          - Version to install (default: latest; accepts latest, v0.1.0, or 0.1.0)
#   N1_HOME             - Installation root directory (default: $HOME/.n1)
#   N1_NO_MODIFY_PATH   - Set to 1 or true to pass --no-modify-path to `n1 setup`
#   N1_RELEASE_BASE_URL - Release base URL (default: https://github.com/tako-dayo8/n1/releases)

set -eu

TMP_DIR=""
TMP_BIN=""
DOWNLOADER=""
TARGET_OS=""
TARGET_ARCH=""
RESOLVED_VERSION=""

say() {
    printf 'n1-install: %s\n' "$1"
}

err() {
    printf 'n1-install: error: %s\n' "$1" >&2
    exit 1
}

need_cmd() {
    command -v "$1" >/dev/null 2>&1
}

cleanup() {
    if [ -n "${TMP_BIN:-}" ] && [ -e "$TMP_BIN" ]; then
        rm -f "$TMP_BIN"
    fi
    if [ -n "${TMP_DIR:-}" ] && [ -d "$TMP_DIR" ]; then
        rm -rf "$TMP_DIR"
    fi
}

detect_os() {
    uname_s="$(uname -s 2>/dev/null || true)"
    case "$uname_s" in
        Linux)
            TARGET_OS="linux"
            ;;
        Darwin)
            TARGET_OS="darwin"
            ;;
        *)
            err "unsupported operating system: ${uname_s:-unknown}"
            ;;
    esac
}

detect_arch() {
    uname_m="$(uname -m 2>/dev/null || true)"
    case "$uname_m" in
        x86_64|amd64)
            TARGET_ARCH="amd64"
            ;;
        aarch64|arm64)
            TARGET_ARCH="arm64"
            ;;
        *)
            err "unsupported CPU architecture: ${uname_m:-unknown}"
            ;;
    esac

    if [ "$TARGET_OS" = "darwin" ] && [ "$TARGET_ARCH" = "amd64" ]; then
        if need_cmd sysctl; then
            proc_translated="$(sysctl -n sysctl.proc_translated 2>/dev/null || true)"
            if [ "$proc_translated" = "1" ]; then
                TARGET_ARCH="arm64"
            fi
        fi
    fi
}

detect_downloader() {
    if need_cmd curl; then
        DOWNLOADER="curl"
    elif need_cmd wget; then
        DOWNLOADER="wget"
    else
        err "either curl or wget is required to download n1"
    fi
}

resolve_latest_version() {
    latest_url="${1}/latest"
    final_url=""

    if [ "$DOWNLOADER" = "curl" ]; then
        final_url="$(curl -fsSL -o /dev/null -w '%{url_effective}' "$latest_url")" || \
            err "failed to resolve latest version from ${latest_url}"
    else
        wget_output="$(wget -S -O /dev/null "$latest_url" 2>&1)" || \
            err "failed to resolve latest version from ${latest_url}"
        final_url="$(printf '%s\n' "$wget_output" | tr -d '\r' | awk '
            /^[[:space:]]*[Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]:/ {
                sub(/^[[:space:]]*[Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]:[[:space:]]*/, "")
                sub(/[[:space:]].*$/, "")
                url = $0
            }
            END { print url }
        ')"
    fi

    case "$final_url" in
        */tag/*)
            resolved_tag="${final_url##*/tag/}"
            resolved_tag="${resolved_tag%%\?*}"
            resolved_tag="${resolved_tag%%#*}"
            resolved_tag="${resolved_tag%/}"
            ;;
        *)
            err "failed to resolve latest release tag from ${latest_url} (final URL: ${final_url:-unknown})"
            ;;
    esac

    if [ -z "$resolved_tag" ]; then
        err "resolved empty release tag from ${latest_url}"
    fi

    RESOLVED_VERSION="$resolved_tag"
}

download_file() {
    dl_url="$1"
    dl_dest="$2"
    if [ "$DOWNLOADER" = "curl" ]; then
        curl -fsSL -o "$dl_dest" "$dl_url" || err "failed to download ${dl_url}"
    else
        wget -qO "$dl_dest" "$dl_url" || err "failed to download ${dl_url}"
    fi
}

verify_sha256() {
    v_archive_file="$1"
    v_checksums_file="$2"
    v_archive_name="$3"

    expected_sha="$(tr -d '\r' < "$v_checksums_file" | awk -v target="$v_archive_name" '
        NF >= 2 {
            hash = $1
            line = $0
            sub(/^[^[:space:]]+[[:space:]]+/, "", line)
            sub(/^\*/, "", line)
            if (line == target) {
                print tolower(hash)
                found = 1
                exit
            }
        }
        END { if (!found) exit 1 }
    ')" || err "checksum entry for ${v_archive_name} not found in SHA256SUMS.txt"

    case "$expected_sha" in
        *[!0-9a-f]*)
            err "invalid SHA-256 checksum format in SHA256SUMS.txt for ${v_archive_name}"
            ;;
    esac
    if [ "${#expected_sha}" -ne 64 ]; then
        err "invalid SHA-256 checksum length in SHA256SUMS.txt for ${v_archive_name}"
    fi

    if need_cmd sha256sum; then
        actual_sha="$(sha256sum "$v_archive_file" | awk '{ print tolower($1) }')"
    elif need_cmd shasum; then
        actual_sha="$(shasum -a 256 "$v_archive_file" | awk '{ print tolower($1) }')"
    else
        err "either sha256sum or shasum is required to verify checksums"
    fi

    if [ -z "$actual_sha" ]; then
        err "failed to compute SHA-256 checksum for ${v_archive_name}"
    fi

    if [ "$actual_sha" != "$expected_sha" ]; then
        err "SHA-256 checksum mismatch for ${v_archive_name} (expected ${expected_sha}, got ${actual_sha})"
    fi
}

main() {
    need_cmd tar || err "tar is required to extract n1 archive"
    need_cmd awk || err "awk is required by the n1 installer"
    need_cmd mktemp || err "mktemp is required by the n1 installer"

    detect_os
    detect_arch
    detect_downloader

    base_url="${N1_RELEASE_BASE_URL:-https://github.com/tako-dayo8/n1/releases}"
    while [ "$base_url" != "/" ] && [ "$base_url" != "${base_url%/}" ]; do
        base_url="${base_url%/}"
    done

    if [ -n "${N1_HOME:-}" ]; then
        n1_home="$N1_HOME"
    else
        if [ -z "${HOME:-}" ]; then
            err "HOME is not set; specify N1_HOME explicitly"
        fi
        n1_home="${HOME}/.n1"
    fi
    while [ "$n1_home" != "/" ] && [ "$n1_home" != "${n1_home%/}" ]; do
        n1_home="${n1_home%/}"
    done

    raw_version="${N1_VERSION:-latest}"
    case "$raw_version" in
        [Ll][Aa][Tt][Ee][Ss][Tt])
            say "Resolving latest n1 release..."
            resolve_latest_version "$base_url"
            raw_version="$RESOLVED_VERSION"
            ;;
    esac

    version="${raw_version#v}"
    if ! printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
        err "invalid n1 version: ${raw_version}"
    fi
    tag="v${version}"

    archive_name="n1_${version}_${TARGET_OS}_${TARGET_ARCH}.tar.gz"
    archive_url="${base_url}/download/${tag}/${archive_name}"
    checksums_url="${base_url}/download/${tag}/SHA256SUMS.txt"

    trap cleanup EXIT
    trap 'cleanup; exit 129' HUP
    trap 'cleanup; exit 130' INT
    trap 'cleanup; exit 143' TERM

    tmpdir_root="${TMPDIR:-/tmp}"
    while [ "$tmpdir_root" != "/" ] && [ "$tmpdir_root" != "${tmpdir_root%/}" ]; do
        tmpdir_root="${tmpdir_root%/}"
    done
    TMP_DIR="$(mktemp -d "${tmpdir_root}/n1-install.XXXXXX")"

    archive_file="${TMP_DIR}/${archive_name}"
    checksums_file="${TMP_DIR}/SHA256SUMS.txt"

    say "Downloading n1 ${tag} (${TARGET_OS}/${TARGET_ARCH})..."
    download_file "$archive_url" "$archive_file"
    download_file "$checksums_url" "$checksums_file"

    say "Verifying SHA-256 checksum..."
    verify_sha256 "$archive_file" "$checksums_file" "$archive_name"

    extract_dir="${TMP_DIR}/extract"
    mkdir -p "$extract_dir"
    tar -xzf "$archive_file" -C "$extract_dir"

    extracted_bin="${extract_dir}/n1"
    if [ ! -f "$extracted_bin" ]; then
        err "archive ${archive_name} did not contain expected n1 binary"
    fi

    bin_dir="${n1_home}/bin"
    mkdir -p "$bin_dir"

    TMP_BIN="$(mktemp "${bin_dir}/.n1.tmp.XXXXXX")"
    cp "$extracted_bin" "$TMP_BIN"
    chmod 755 "$TMP_BIN"
    mv -f "$TMP_BIN" "${bin_dir}/n1"
    TMP_BIN=""

    say "Installed n1 ${tag} to ${bin_dir}/n1"

    export N1_HOME="$n1_home"
    no_modify_path="${N1_NO_MODIFY_PATH:-}"
    case "$no_modify_path" in
        1|[Tt][Rr][Uu][Ee])
            "${bin_dir}/n1" setup --no-modify-path
            ;;
        *)
            "${bin_dir}/n1" setup
            ;;
    esac
}

main "$@"
