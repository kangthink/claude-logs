#!/usr/bin/env bash
# claude-logs installer
#
#   curl -fsSL https://raw.githubusercontent.com/kangthink/claude-logs/main/install.sh | bash
#
# Downloads the latest release binary matching your OS + arch and installs it
# to /usr/local/bin (prompting for sudo if needed), falling back to
# ~/.local/bin with a PATH hint.

set -euo pipefail

REPO="kangthink/claude-logs"
BIN="claude-logs"

# ── detect target ────────────────────────────────────────────────────────
case "$(uname -s)" in
  Darwin) os="darwin" ;;
  Linux)  os="linux" ;;
  *) echo "unsupported OS: $(uname -s)" >&2; exit 1 ;;
esac

case "$(uname -m)" in
  arm64|aarch64)  arch="arm64" ;;
  x86_64|amd64)   arch="amd64" ;;
  *) echo "unsupported architecture: $(uname -m)" >&2; exit 1 ;;
esac

target="${BIN}-${os}-${arch}"

# ── find latest release tag ──────────────────────────────────────────────
echo "→ fetching latest release from ${REPO}"
tag="$(curl -fsSL "https://api.github.com/repos/${REPO}/releases/latest" \
  | grep -m1 '"tag_name"' \
  | sed -E 's/.*"tag_name":[[:space:]]*"([^"]+)".*/\1/')"
if [[ -z "${tag}" ]]; then
  echo "could not determine latest release tag" >&2
  exit 1
fi
echo "  ${tag}"

url="https://github.com/${REPO}/releases/download/${tag}/${target}"

# ── pick install location ────────────────────────────────────────────────
sudo_prefix=""
dest_dir="/usr/local/bin"
if [[ ! -w "${dest_dir}" ]]; then
  if command -v sudo >/dev/null 2>&1; then
    sudo_prefix="sudo"
  else
    dest_dir="${HOME}/.local/bin"
    mkdir -p "${dest_dir}"
  fi
fi
dest="${dest_dir}/${BIN}"

# ── download and install ─────────────────────────────────────────────────
tmp="$(mktemp)"
trap 'rm -f "${tmp}"' EXIT

echo "→ downloading ${url}"
if ! curl -fL --progress-bar "${url}" -o "${tmp}"; then
  echo "download failed — does a ${os}-${arch} binary exist for ${tag}?" >&2
  exit 1
fi
chmod +x "${tmp}"

echo "→ installing to ${dest}"
if [[ -n "${sudo_prefix}" ]]; then
  ${sudo_prefix} mv "${tmp}" "${dest}"
else
  mv "${tmp}" "${dest}"
fi
trap - EXIT

# ── PATH hint ────────────────────────────────────────────────────────────
case ":${PATH}:" in
  *":${dest_dir}:"*) ;;
  *)
    echo ""
    echo "! ${dest_dir} is not on your PATH"
    echo "  Add this line to your shell rc (~/.zshrc, ~/.bashrc, …):"
    echo "      export PATH=\"${dest_dir}:\$PATH\""
    ;;
esac

echo ""
"${dest}" -version
echo "✓ done — run: claude-logs"
