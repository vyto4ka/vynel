#!/usr/bin/env bash
# Kept for old links: the installer is scripts/install.sh now (menu: all-in-one, panel, node,
# update, uninstall). Flags are passed through; --domain alone still means all-in-one.
set -euo pipefail
here=""
if here=$(cd "$(dirname "${BASH_SOURCE[0]}")" 2>/dev/null && pwd -P); then
  :
fi
if [[ -n "$here" && -f "$here/install.sh" ]]; then
  exec bash "$here/install.sh" "$@"
fi
# The installer comes from a release (the latest one; VYNEL_RELEASE=edge-BRANCH for a dev build).
RELEASE="${VYNEL_RELEASE:-latest}"
if [[ ! "$RELEASE" =~ ^(latest|v?[0-9A-Za-z._-]+)$ || "$RELEASE" == *..* ]]; then
  printf 'error: invalid VYNEL_RELEASE %q\n' "$RELEASE" >&2
  exit 2
fi
if [[ "$RELEASE" == latest ]]; then
  url="https://github.com/vyto4ka/vynel/releases/latest/download/install.sh"
else
  url="https://github.com/vyto4ka/vynel/releases/download/$RELEASE/install.sh"
fi
installer="$(mktemp)"
trap 'rm -f -- "$installer"' EXIT
curl -fsSL --proto '=https' --proto-redir '=https' "$url" >"$installer"
bash "$installer" "$@"
