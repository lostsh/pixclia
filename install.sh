#!/bin/sh
# Install pixclia on Linux, macOS or FreeBSD:
#
#   curl -fsSL https://raw.githubusercontent.com/lostsh/pixclia/main/install.sh | sh
#
# Downloads the release archive for this OS and CPU, checks it against the
# release's checksums.txt, and installs the binary.
#
# Environment:
#   PIXCLIA_VERSION      release to install, e.g. v0.1.0 (default: latest)
#   PIXCLIA_INSTALL_DIR  where to put the binary (default: /usr/local/bin if
#                        writable, else ~/.local/bin)
#   PIXCLIA_DOWNLOAD_URL base URL of the release files (default: GitHub
#                        releases; set it to use a mirror)
set -eu

repo="lostsh/pixclia"
version="${PIXCLIA_VERSION:-latest}"

fail() {
	echo "pixclia install: $*" >&2
	exit 1
}

case "$(uname -s)" in
Linux) os=linux ;;
Darwin) os=darwin ;;
FreeBSD) os=freebsd ;;
*) fail "unsupported OS $(uname -s); on Windows use install.ps1" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) fail "unsupported CPU $(uname -m) (amd64 and arm64 are built)" ;;
esac

if [ -n "${PIXCLIA_DOWNLOAD_URL:-}" ]; then
	base="$PIXCLIA_DOWNLOAD_URL"
elif [ "$version" = latest ]; then
	base="https://github.com/$repo/releases/latest/download"
else
	base="https://github.com/$repo/releases/download/$version"
fi

if command -v curl >/dev/null 2>&1; then
	fetch() { curl -fsSL "$1" -o "$2"; }
elif command -v wget >/dev/null 2>&1; then
	fetch() { wget -q "$1" -O "$2"; }
else
	fail "curl or wget is required"
fi

if command -v sha256sum >/dev/null 2>&1; then
	sum256() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
	sum256() { shasum -a 256 "$1" | cut -d' ' -f1; }
elif command -v sha256 >/dev/null 2>&1; then
	sum256() { sha256 -q "$1"; }
else
	fail "sha256sum, shasum or sha256 is required to verify the download"
fi

archive="pixclia_${os}_${arch}.tar.gz"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

echo "Downloading $archive ($version)..." >&2
if ! fetch "$base/$archive" "$tmp/$archive" 2>/dev/null; then
	# Releases before v0.1.1 put the version in the archive name
	# (pixclia_0.1.0_linux_amd64.tar.gz). Find the release's version (for
	# "latest", from the redirect to its tag) and try that name.
	tag="$version"
	if [ "$tag" = latest ] && [ -z "${PIXCLIA_DOWNLOAD_URL:-}" ] && command -v curl >/dev/null 2>&1; then
		tag=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/$repo/releases/latest" | sed 's#.*/tag/##')
	fi
	case "$tag" in
	v[0-9]*) archive="pixclia_${tag#v}_${os}_${arch}.tar.gz" ;;
	*) fail "download failed: $base/$archive" ;;
	esac
	fetch "$base/$archive" "$tmp/$archive" || fail "download failed: $base/$archive"
fi
fetch "$base/checksums.txt" "$tmp/checksums.txt" || fail "download failed: $base/checksums.txt"

want=$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || fail "$archive is not listed in checksums.txt"
[ "$(sum256 "$tmp/$archive")" = "$want" ] || fail "checksum mismatch for $archive"

tar -xzf "$tmp/$archive" -C "$tmp" pixclia

dir="${PIXCLIA_INSTALL_DIR:-}"
if [ -z "$dir" ]; then
	if [ -w /usr/local/bin ]; then
		dir=/usr/local/bin
	else
		dir="$HOME/.local/bin"
	fi
fi
mkdir -p "$dir"
mv "$tmp/pixclia" "$dir/pixclia"
chmod 755 "$dir/pixclia"

echo "Installed $("$dir/pixclia" version) to $dir/pixclia" >&2
case ":$PATH:" in
*":$dir:"*) ;;
*) echo "Add $dir to your PATH, e.g.: export PATH=\"$dir:\$PATH\"" >&2 ;;
esac
