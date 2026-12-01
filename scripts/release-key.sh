#!/usr/bin/env bash
# Creates the release and edge signing keys (docs/DEVELOPMENT.md, "Подписанные релизы").
#
#   scripts/release-key.sh
#
# It prints the private keys for the GitHub secrets RELEASE_SIGNING_KEY (release.yml) and
# EDGE_SIGNING_KEY (edge.yml) and writes both public keys into scripts/install.sh.
set -euo pipefail
cd "$(dirname "$0")/.."
umask 077
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

openssl genpkey -algorithm ed25519 -out "$tmp/release.pem"
openssl genpkey -algorithm ed25519 -out "$tmp/edge.pem"
rel_pub="$(openssl pkey -in "$tmp/release.pem" -pubout | grep -v -- '-----' | tr -d '\r\n')"
edge_pub="$(openssl pkey -in "$tmp/edge.pem" -pubout | grep -v -- '-----' | tr -d '\r\n')"

sed -i \
  -e "s|^RELEASE_PUBKEY=\"\${VYNEL_RELEASE_PUBKEY:-[^}]*}\"|RELEASE_PUBKEY=\"\${VYNEL_RELEASE_PUBKEY:-$rel_pub}\"|" \
  -e "s|^EDGE_PUBKEY=\"\${VYNEL_EDGE_PUBKEY:-[^}]*}\"|EDGE_PUBKEY=\"\${VYNEL_EDGE_PUBKEY:-$edge_pub}\"|" \
  scripts/install.sh
grep -qF "$rel_pub" scripts/install.sh || { echo "could not write RELEASE_PUBKEY into scripts/install.sh" >&2; exit 1; }
grep -qF "$edge_pub" scripts/install.sh || { echo "could not write EDGE_PUBKEY into scripts/install.sh" >&2; exit 1; }

echo "1. GitHub -> Settings -> Secrets and variables -> Actions -> New repository secret"
echo "   name: RELEASE_SIGNING_KEY (used only by release.yml):"
echo
cat "$tmp/release.pem"
echo
echo "2. New repository secret — name: EDGE_SIGNING_KEY (used by edge.yml for dev builds):"
echo
cat "$tmp/edge.pem"
echo
echo "3. Commit scripts/install.sh (both public keys are in it now) and push."
