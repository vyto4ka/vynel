#!/usr/bin/env bash
# Checks of the installer that need no root and no network (run by ci.yml):
#   - the scripts parse;
#   - which release the installer follows for every combination of --channel / --ref / a copy
#     published by CI (BUILT_RELEASE) / VYNEL_RELEASE;
#   - scripts/release-assets.sh bakes the release into install.sh and writes consistent checksums.
set -euo pipefail
cd "$(dirname "$0")/.."

fail=0
bad() { echo "FAIL: $*" >&2; fail=1; }

for f in scripts/install.sh scripts/install-aio.sh scripts/release-assets.sh scripts/code-version.sh scripts/release-key.sh; do
  bash -n "$f" || bad "$f does not parse"
done
if command -v shellcheck >/dev/null; then
  shellcheck -S error scripts/release-assets.sh scripts/test-install.sh || bad "shellcheck"
fi

# ---- which release is followed ----
# shellcheck disable=SC2016 # the sed pattern names $CHANNEL literally
block="$(sed -n '/^case "\$CHANNEL" in/,/^RELEASE_URL=/p' scripts/install.sh)"
[[ -n "$block" ]] || { echo "FAIL: the channel block is not in install.sh" >&2; exit 1; }

# The block runs through eval, so shellcheck sees neither its die nor its inputs used.
# shellcheck disable=SC2034,SC2329
resolve() { # CHANNEL REF_SET REF BUILT_RELEASE VYNEL_RELEASE VYNEL_RELEASE_URL -> "RELEASE URL"
  (
    # shellcheck disable=SC2317 # called from eval of install.sh
    die() { echo "die: $*"; exit 3; }
    CHANNEL="$1" REF_SET="$2" REF="$3" BUILT_RELEASE="$4"
    VYNEL_RELEASE="$5" VYNEL_RELEASE_URL="$6"
    eval "$block"
    echo "$RELEASE $RELEASE_URL"
  )
}
expect() { # description, expected, got
  [[ "$2" == "$3" ]] || bad "$1: got '$3', want '$2'"
}
base=https://github.com/vyto4ka/vynel/releases
#      channel  ref_set ref         built        env-release env-url
expect "plain tree copy installs the latest release" "latest $base/latest/download" "$(resolve "" 0 main "" "" "")"
expect "a stable release's installer" "latest $base/latest/download" "$(resolve "" 0 main latest "" "")"
expect "a dev build's installer follows its branch" "edge-claude-x $base/download/edge-claude-x" "$(resolve dev 1 claude/x edge-claude-x "" "")"
expect "dev build's installer without flags" "edge-claude-x $base/download/edge-claude-x" "$(resolve "" 0 claude/x edge-claude-x "" "")"
expect "--channel dev on the stable installer" "edge-main $base/download/edge-main" "$(resolve dev 0 main latest "" "")"
expect "--channel dev --ref" "edge-feat-y $base/download/edge-feat-y" "$(resolve dev 1 feat/y latest "" "")"
expect "--ref alone means dev (as before channels)" "edge-feat-y $base/download/edge-feat-y" "$(resolve "" 1 feat/y "" "" "")"
expect "--channel stable overrides a dev build" "latest $base/latest/download" "$(resolve stable 0 main edge-claude-x "" "")"
expect "update passes VYNEL_RELEASE" "edge-main $base/download/edge-main" "$(resolve "" 1 main latest edge-main "")"
expect "a pinned tag" "v1.2.3 $base/download/v1.2.3" "$(resolve "" 0 main "" v1.2.3 "")"
expect "a mirror URL" "latest https://mirror.example/r" "$(resolve "" 0 main "" "" https://mirror.example/r)"
expect "an unknown channel" "die: unknown channel 'nightly' (stable or dev)" "$(resolve nightly 0 main "" "" "" || true)"

# ---- --gh-proxy and VYNEL_RELEASE_URL reject plain HTTP ----
rc=0; bash scripts/install.sh --gh-proxy http://insecure.example/ >/dev/null 2>&1 || rc=$?
[[ "$rc" == 2 ]] || bad "--gh-proxy http:// exited with $rc, want 2"
rc=0; VYNEL_GH_PROXY=http://insecure.example/ bash scripts/install.sh >/dev/null 2>&1 || rc=$?
[[ "$rc" == 2 ]] || bad "VYNEL_GH_PROXY=http:// exited with $rc, want 2"
rc=0; VYNEL_RELEASE_URL=http://insecure.example/r bash scripts/install.sh >/dev/null 2>&1 || rc=$?
[[ "$rc" == 2 ]] || bad "VYNEL_RELEASE_URL=http:// exited with $rc, want 2"

# ---- release-assets.sh ----
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
printf amd >"$tmp/vynel-linux-amd64"; printf arm >"$tmp/vynel-linux-arm64"
scripts/release-assets.sh "$tmp" v9.9.9 latest main >/dev/null || bad "release-assets.sh failed"
grep -q '^BUILT_RELEASE="latest"$' "$tmp/install.sh" || bad "BUILT_RELEASE not baked"
[[ "$(cat "$tmp/VERSION")" == v9.9.9 ]] || bad "VERSION"
(cd "$tmp" && sha256sum -c --quiet SHA256SUMS) || bad "SHA256SUMS does not match the files"
grep -q ' install.sh$' "$tmp/SHA256SUMS" || bad "install.sh is not in SHA256SUMS"
# The baked copy differs from the tree only in the two lines.
n="$(diff scripts/install.sh "$tmp/install.sh" | grep -c '^[<>]' || true)"
[[ "$n" == 4 ]] || bad "baked installer differs in $n lines, want 4"
scripts/release-assets.sh "$tmp" 'x;y' latest >/dev/null 2>&1 && bad "a bad version was accepted"
# Signing with an empty public key placeholder must fail loudly instead of publishing an unverifiable signature.
# shellcheck disable=SC2016 # literal ${VYNEL_*_PUBKEY:-} placeholders
sed -e 's|^RELEASE_PUBKEY=.*|RELEASE_PUBKEY="${VYNEL_RELEASE_PUBKEY:-}"|' \
    -e 's|^EDGE_PUBKEY=.*|EDGE_PUBKEY="${VYNEL_EDGE_PUBKEY:-}"|' scripts/install.sh >"$tmp/empty-key-install.sh"
err_out="$(VYNEL_INSTALL_SRC="$tmp/empty-key-install.sh" RELEASE_SIGNING_KEY="dummy" scripts/release-assets.sh "$tmp" v9.9.9 latest main 2>&1 || true)"
[[ "$err_out" == *"::error::"* ]] || bad "release-assets.sh did not fail with ::error:: when public key is empty: $err_out"
err_edge="$(VYNEL_INSTALL_SRC="$tmp/empty-key-install.sh" EDGE_SIGNING_KEY="dummy" scripts/release-assets.sh "$tmp" v9.9.9-dev edge-main main 2>&1 || true)"
[[ "$err_edge" == *"::error::"* ]] || bad "release-assets.sh did not fail with ::error:: when edge public key is empty: $err_edge"

# ---- the baked installer says where it follows ----
# shellcheck disable=SC2016 # the pattern names ${VYNEL_REF literally
sed -n '/^BUILT_RELEASE=/,/^\[\[ -n "\${VYNEL_REF/p' "$tmp/install.sh" | grep -q 'BUILT_REF' || bad "built values not read"

# ---- TUI shell output validator ----
valid_fn="$(sed -n '/^valid_shell_out()/,/^}/p' scripts/install.sh)"
[[ -n "$valid_fn" ]] || bad "valid_shell_out not found in install.sh"
eval "$valid_fn"
cat >"$tmp/good.env" <<'EOF'
MODE='aio'
DOMAIN='nl.example.com'
SUB_DOMAIN='sub.example.com'
SUB_PATH='/'
FUTURE_NEW_FIELD='O'\''Brien $(not-run)'
EMPTY=''
EOF
valid_shell_out "$tmp/good.env" || bad "valid_shell_out rejected valid TUI output"
: >"$tmp/empty.env"
valid_shell_out "$tmp/empty.env" && bad "valid_shell_out accepted empty output"
for line in "MODE=aio" "MODE='aio'; id" "MODE='x'\\'; id #'" "bad='1'"; do
  printf '%s\n' "$line" >"$tmp/bad.env"
  valid_shell_out "$tmp/bad.env" && bad "valid_shell_out accepted '$line'"
done

# ---- --manual normalizes node mode ----
manual_block="$(sed -n '/^# Back-compatible guesses/,/^# clear_screen:/p' scripts/install.sh | sed '$d')"
[[ -n "$manual_block" ]] || bad "manual mode normalization block not found in install.sh"
got_mode="$(MODE=node TOKEN="" DOMAIN="" MANUAL=1 bash -c "$manual_block; echo \$MODE")"
[[ "$got_mode" == node-manual ]] || bad "--mode node --manual: got '$got_mode', want 'node-manual'"
got_mode="$(MODE="" TOKEN="vyn1.abc" DOMAIN="" MANUAL=1 bash -c "$manual_block; echo \$MODE")"
[[ "$got_mode" == node-manual ]] || bad "--token --manual: got '$got_mode', want 'node-manual'"
got_mode="$(MODE="" TOKEN="" DOMAIN="" RESTORE="/tmp/b.tar.gz" WIZARD=0 MANUAL=0 bash -c "$manual_block; echo \$MODE")"
[[ "$got_mode" == restore ]] || bad "--restore alone: got '$got_mode', want 'restore'"

# ---- inspect_backup fills 1-in-1 settings and respects explicit CLI flags ----
inspect_fn="$(sed -n '/^inspect_backup()/,/^}/p' scripts/install.sh)"
[[ -n "$inspect_fn" ]] || bad "inspect_backup not found in install.sh"
touch "$tmp/fake-backup.tar.gz"
cat >"$tmp/fake-vynel" <<'EOF'
#!/usr/bin/env bash
cat <<'ENV'
BACKUP_ADMIN_LOGIN='chief'
BACKUP_COUNTRY='NL'
BACKUP_DOMAIN='vpn.example.com'
BACKUP_EMAIL='ops@example.com'
BACKUP_HAS_BOT='1'
BACKUP_LOGIN_MODE='link'
BACKUP_MIGRATION='1'
BACKUP_MODE='aio'
BACKUP_NAME='Нидерланды'
BACKUP_PASSWORD=''
BACKUP_REMOTE_NODES='0'
BACKUP_SESSION_PATHS='yes'
BACKUP_SUB_DOMAIN='sub.example.com'
BACKUP_USERS='5'
BACKUP_WEB_DOMAIN='vpn.example.com'
ENV
EOF
chmod +x "$tmp/fake-vynel"

got_restore="$(
  RESTORE="$tmp/fake-backup.tar.gz" SETUP_BIN="$tmp/fake-vynel" BACKUP_INSPECTED=0 \
  MODE="restore" DOMAIN="" SUB_DOMAIN="" EMAIL="" NAME="" COUNTRY="" ADMIN_LOGIN="admin" \
  LOGIN_MODE="" SESSION_PATHS="" DOMAIN_SET=0 SUB_DOMAIN_SET=0 ADMIN_LOGIN_SET=0 \
  bash -c "$valid_fn; $inspect_fn; inspect_backup; printf '%s|%s|%s|%s|%s|%s|%s|%s' \"\$MODE\" \"\$DOMAIN\" \"\$SUB_DOMAIN\" \"\$EMAIL\" \"\$COUNTRY\" \"\$ADMIN_LOGIN\" \"\$LOGIN_MODE\" \"\$SESSION_PATHS\""
)"
expect "inspect_backup 1-in-1 defaults" "aio|vpn.example.com|sub.example.com|ops@example.com|NL|chief|link|yes" "$got_restore"

got_override="$(
  RESTORE="$tmp/fake-backup.tar.gz" SETUP_BIN="$tmp/fake-vynel" BACKUP_INSPECTED=0 \
  MODE="restore" DOMAIN="new.example.com" SUB_DOMAIN="newsub.example.com" EMAIL="" NAME="" COUNTRY="" ADMIN_LOGIN="boss" \
  LOGIN_MODE="" SESSION_PATHS="" DOMAIN_SET=1 SUB_DOMAIN_SET=1 ADMIN_LOGIN_SET=1 \
  bash -c "$valid_fn; $inspect_fn; inspect_backup; printf '%s|%s|%s|%s' \"\$MODE\" \"\$DOMAIN\" \"\$SUB_DOMAIN\" \"\$ADMIN_LOGIN\""
)"
expect "inspect_backup CLI overrides win" "aio|new.example.com|newsub.example.com|boss" "$got_override"

exit $fail
