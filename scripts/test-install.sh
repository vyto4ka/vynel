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
block="$(sed -n '/^edge_tag()/,/^load_update_source()/p' scripts/install.sh | sed '$d')"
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
    configure_release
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
expect "a dev build's installer follows its branch" "edge--claude-x-6476fb346f997b3b $base/download/edge--claude-x-6476fb346f997b3b" "$(resolve dev 1 claude/x edge-claude-x "" "")"
expect "dev build's installer without flags" "edge--claude-x-6476fb346f997b3b $base/download/edge--claude-x-6476fb346f997b3b" "$(resolve "" 0 claude/x edge--claude-x-6476fb346f997b3b "" "")"
expect "--channel dev on the stable installer" "edge-main $base/download/edge-main" "$(resolve dev 0 main latest "" "")"
expect "--channel dev --ref" "edge--feat-y-311ac6625a185207 $base/download/edge--feat-y-311ac6625a185207" "$(resolve dev 1 feat/y latest "" "")"
expect "--ref alone means dev (as before channels)" "edge--feat-y-311ac6625a185207 $base/download/edge--feat-y-311ac6625a185207" "$(resolve "" 1 feat/y "" "" "")"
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

edge_uploads="$(awk '/gh release upload/ {print $5}' .github/workflows/edge.yml)"
expect "edge binaries precede installer and signed manifest" $'bin/vynel-linux-*\nbin/install.sh\nbin/SHA256SUMS\nbin/SHA256SUMS.signed\nbin/VERSION' "$edge_uploads"

# The same branch must resolve to the tag used by the edge workflow.
edge_names="$(sed -n '/      - name: Names/,/      - uses: actions\/setup-go/p' .github/workflows/edge.yml | sed -n '/^          branch=/,/^          echo "TAG=/s/^          //p')"
for branch in feature-ui feature/ui; do
  GITHUB_REF_NAME="$branch" GITHUB_ENV="$tmp/edge.env" RUNNER_TEMP="$tmp" bash -c "
    scripts/code-version.sh() { echo v9.9.9-dev; }
    $edge_names
  "
  expect "CI and installer agree for $branch" "$(resolve dev 1 "$branch" "" "" "" | cut -d' ' -f1)" "$(sed -n 's/^TAG=//p' "$tmp/edge.env")"
  rm -f "$tmp/edge.env"
done

source_fn="$(sed -n '/^load_update_source()/,/^}/p' scripts/install.sh)"
cat >"$tmp/install.env" <<'ENV'
VYNEL_REF=feature/ui
VYNEL_RELEASE=edge-feature-ui
VYNEL_RELEASE_URL=https://mirror.example/vynel
ENV
printf 'VYNEL_GH_PROXY=https://proxy.example/' >>"$tmp/install.env"
(
  eval "$block"
  eval "$source_fn"
  INSTALL_ENV="$tmp/install.env" REF=main REF_SET=0 PROXY_SET=0 CHANNEL="" GH_PROXY="" BUILT_RELEASE=""
  PROXY_URL_RE='^https://[A-Za-z0-9.-]+(/[A-Za-z0-9._~/-]*)?$'
  unset VYNEL_RELEASE VYNEL_RELEASE_URL
  load_update_source
  configure_release
  [[ "$REF|$RELEASE|$RELEASE_URL|$GH_PROXY" == "feature/ui|edge--feature-ui-c21b0db9e3c1f152|https://mirror.example/vynel|https://proxy.example/" ]]
) || bad "update did not keep saved source and mirror"

printf amd >"$tmp/vynel-linux-amd64"; printf arm >"$tmp/vynel-linux-arm64"
# Use a temporary signing pair so the test never needs CI secrets.
openssl genpkey -algorithm Ed25519 -out "$tmp/test-release.pem"
test_pub="$(openssl pkey -in "$tmp/test-release.pem" -pubout -outform DER | base64 -w0)"
sed -e 's|^RELEASE_PUBKEY=.*|RELEASE_PUBKEY="${VYNEL_RELEASE_PUBKEY:-'"$test_pub"'}"|' \
  scripts/install.sh >"$tmp/test-release-install.sh"
if env -u RELEASE_SIGNING_KEY VYNEL_INSTALL_SRC="$tmp/test-release-install.sh" \
  scripts/release-assets.sh "$tmp" v9.9.9 latest main >"$tmp/unsigned.log" 2>&1; then
  bad "asset preparation accepted a missing release key"
fi
grep -q "::error::.*RELEASE_SIGNING_KEY" "$tmp/unsigned.log" && [[ ! -e "$tmp/VERSION" ]] || bad "missing release key did not stop asset preparation"
VYNEL_INSTALL_SRC="$tmp/test-release-install.sh" RELEASE_SIGNING_KEY="$(cat "$tmp/test-release.pem")" \
  scripts/release-assets.sh "$tmp" v9.9.9 latest main >/dev/null || bad "release-assets.sh failed"
[[ -s "$tmp/SHA256SUMS.signed" ]] || bad "SHA256SUMS.signed missing"
grep -q '^BUILT_RELEASE="latest"$' "$tmp/install.sh" || bad "BUILT_RELEASE not baked"
[[ "$(cat "$tmp/VERSION")" == v9.9.9 ]] || bad "VERSION"
(cd "$tmp" && sha256sum -c --quiet SHA256SUMS) || bad "SHA256SUMS does not match the files"
grep -Eq ' [*]?install\.sh[[:space:]]*$' "$tmp/SHA256SUMS" || bad "install.sh is not in SHA256SUMS"
# The baked copy differs from the tree only in the two lines.
n="$(diff "$tmp/test-release-install.sh" "$tmp/install.sh" | grep -c '^[<>]' || true)"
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
got_mode="$(MODE="" TOKEN="" DOMAIN="new.example.com" MIGRATE_FROM="vynm1.abc" WIZARD=0 MANUAL=0 bash -c "$manual_block; echo \$MODE")"
[[ "$got_mode" == restore ]] || bad "--migrate-from with --domain: got '$got_mode', want 'restore'"
got_mode="$(MODE="" TOKEN="" DOMAIN="new.example.com" RESTORE="/tmp/b.tar.gz" WIZARD=0 MANUAL=0 bash -c "$manual_block; echo \$MODE")"
[[ "$got_mode" == restore ]] || bad "--restore with --domain: got '$got_mode', want 'restore'"

# ---- inspect_backup fills 1-in-1 settings and respects explicit CLI flags ----
inspect_fn="$(sed -n '/^inspect_backup()/,/^}/p' scripts/install.sh)"
gateway_fns="$(sed -n '/^gateway_port_spec()/,/^}/p; /^gateway_port()/,/^}/p; /^restore_gateway()/,/^}/p; /^ask_gateway()/,/^}/p' scripts/install.sh)"
[[ -n "$inspect_fn" ]] || bad "inspect_backup not found in install.sh"
touch "$tmp/fake-backup.tar.gz"
cat >"$tmp/fake-vynel" <<'EOF'
#!/usr/bin/env bash
cat <<'ENV'
BACKUP_ADMIN_LOGIN='chief'
BACKUP_COUNTRY='NL'
BACKUP_DOMAIN='vpn.example.com'
BACKUP_EMAIL='ops@example.com'
BACKUP_GATEWAY_LISTEN='127.0.0.1:10443'
BACKUP_HAS_BOT='1'
BACKUP_HAS_CERTS='1'
BACKUP_KEEP_REMOTE_NODES='0'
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
  MODE="restore" DOMAIN="" SUB_DOMAIN="" WEB_DOMAIN="" EMAIL="" NAME="" COUNTRY="" ADMIN_LOGIN="admin" \
  LOGIN_MODE="" SESSION_PATHS="" DOMAIN_SET=0 SUB_DOMAIN_SET=0 WEB_DOMAIN_SET=0 ADMIN_LOGIN_SET=0 \
  bash -c "$valid_fn; $gateway_fns; $inspect_fn; inspect_backup; printf '%s|%s|%s|%s|%s|%s|%s|%s|%s|%s' \"\$MODE\" \"\$DOMAIN\" \"\$SUB_DOMAIN\" \"\$WEB_DOMAIN\" \"\$EMAIL\" \"\$COUNTRY\" \"\$ADMIN_LOGIN\" \"\$LOGIN_MODE\" \"\$SESSION_PATHS\" \"\$GATEWAY_LISTEN\""
)"
expect "inspect_backup 1-in-1 defaults" "aio|vpn.example.com|sub.example.com|vpn.example.com|ops@example.com|NL|chief|link|yes|127.0.0.1:10443" "$got_restore"

got_override="$(
  RESTORE="$tmp/fake-backup.tar.gz" SETUP_BIN="$tmp/fake-vynel" BACKUP_INSPECTED=0 \
  MODE="restore" DOMAIN="new.example.com" SUB_DOMAIN="newsub.example.com" WEB_DOMAIN="" EMAIL="" NAME="" COUNTRY="" ADMIN_LOGIN="boss" \
  LOGIN_MODE="" SESSION_PATHS="" DOMAIN_SET=1 SUB_DOMAIN_SET=1 WEB_DOMAIN_SET=0 ADMIN_LOGIN_SET=1 GATEWAY_SET=1 GATEWAY_LISTEN=":11443" \
  bash -c "$valid_fn; $gateway_fns; $inspect_fn; inspect_backup; printf '%s|%s|%s|%s|%s|%s' \"\$MODE\" \"\$DOMAIN\" \"\$SUB_DOMAIN\" \"\$WEB_DOMAIN\" \"\$ADMIN_LOGIN\" \"\$GATEWAY_LISTEN\""
)"
expect "inspect_backup CLI overrides win" "aio|new.example.com|newsub.example.com||boss|:11443" "$got_override"

# Dedicated 3rd panel domain survives overriding only the node domain.
cat >"$tmp/fake-vynel-3dom" <<'EOF'
#!/usr/bin/env bash
cat <<'ENV'
BACKUP_ADMIN_LOGIN='admin'
BACKUP_COUNTRY='NL'
BACKUP_DOMAIN='vpn.example.com'
BACKUP_EMAIL='ops@example.com'
BACKUP_GATEWAY_LISTEN=':9443'
BACKUP_HAS_BOT='1'
BACKUP_HAS_CERTS='1'
BACKUP_KEEP_REMOTE_NODES='1'
BACKUP_LOGIN_MODE='password'
BACKUP_MIGRATION='1'
BACKUP_MODE='aio'
BACKUP_NAME='NL'
BACKUP_PASSWORD=''
BACKUP_REMOTE_NODES='2'
BACKUP_SESSION_PATHS=''
BACKUP_SUB_DOMAIN='sub.example.com'
BACKUP_USERS='5'
BACKUP_WEB_DOMAIN='panel.example.com'
ENV
EOF
chmod +x "$tmp/fake-vynel-3dom"
got_3dom="$(
  RESTORE="$tmp/fake-backup.tar.gz" SETUP_BIN="$tmp/fake-vynel-3dom" BACKUP_INSPECTED=0 \
  MODE="restore" DOMAIN="vpn2.example.com" SUB_DOMAIN="" WEB_DOMAIN="" EMAIL="" NAME="" COUNTRY="" ADMIN_LOGIN="admin" \
  LOGIN_MODE="" SESSION_PATHS="" DOMAIN_SET=1 SUB_DOMAIN_SET=0 WEB_DOMAIN_SET=0 ADMIN_LOGIN_SET=0 GATEWAY_SET=0 GATEWAY_LISTEN=":9443" \
  bash -c "$valid_fn; $gateway_fns; $inspect_fn; inspect_backup; printf '%s|%s|%s|%s' \"\$MODE\" \"\$DOMAIN\" \"\$SUB_DOMAIN\" \"\$WEB_DOMAIN\""
)"
expect "inspect_backup keeps dedicated sub and panel domains on node domain override" "aio|vpn2.example.com|sub.example.com|panel.example.com" "$got_3dom"

(
  eval "$gateway_fns"
  MODE=aio GATEWAY_SET=0 BACKUP_REMOTE_NODES=0 BACKUP_GATEWAY_LISTEN="[2001:db8::7]:10443"
  # A current inspection binary can report local address ownership without iproute2.
  ip() { return 127; }
  red() { :; }; die() { echo "$*"; exit 1; }
  BACKUP_GATEWAY_IP_MISSING=0
  restore_gateway
  [[ "$GATEWAY_LISTEN" == "[2001:db8::7]:10443" ]] || exit 1
  BACKUP_GATEWAY_IP_MISSING=1
  restore_gateway
  [[ "$GATEWAY_LISTEN" == "127.0.0.1:10443" ]] || exit 1
  ask_yes() { [[ "$1" == *10443 && "$2" == n ]]; }
  ask_gateway
  [[ "$GATEWAY_LISTEN" == ":10443" ]] || exit 1
  ask_yes() { return 1; }
  ask_gateway
  [[ "$GATEWAY_LISTEN" == "127.0.0.1:10443" ]] || exit 1
  BACKUP_REMOTE_NODES=1
  if (restore_gateway); then exit 1; fi
  unset BACKUP_GATEWAY_IP_MISSING
  if (restore_gateway); then exit 1; fi
  GATEWAY_SET=1 GATEWAY_LISTEN=":11443"
  restore_gateway
  ask_gateway
  [[ "$GATEWAY_LISTEN" == ":11443" ]]
) || bad "gateway restore/wizard changed an address or port without a matching choice"

(
  eval "$(sed -n '/^login_mode()/,/^}/p' scripts/install.sh)"
  SESSION_PATHS="" LOGIN_MODE=""
  admin() { printf '%s\n' "$*"; }
  login_mode
  LOGIN_MODE=password
  admin() { [[ "$*" == "web mode password" ]]; }
  login_mode
) || bad "installer did not apply an explicit password login mode"

# ---- install-aio.sh validates VYNEL_RELEASE ----
mkdir -p "$tmp/aio"
cp scripts/install-aio.sh "$tmp/aio/install-aio.sh"
for bad_rel in "../evil" "v1.0.0;id" "v1/2" "bad release" ""; do
  [[ -z "$bad_rel" ]] && continue
  rc=0; VYNEL_RELEASE="$bad_rel" bash "$tmp/aio/install-aio.sh" >/dev/null 2>&1 || rc=$?
  [[ "$rc" == 2 ]] || bad "install-aio.sh accepted VYNEL_RELEASE='$bad_rel' (rc=$rc, want 2)"
done

# A partial download must not execute. A complete installer gets the original arguments.
mkdir "$tmp/mock-bin"
cat >"$tmp/mock-bin/curl" <<'EOF'
#!/usr/bin/env bash
echo 'printf "%s" "$1" >"$INSTALL_MARKER"'
exit "$CURL_STATUS"
EOF
chmod +x "$tmp/mock-bin/curl"
rc=0
PATH="$tmp/mock-bin:$PATH" INSTALL_MARKER="$tmp/ran" CURL_STATUS=22 bash "$tmp/aio/install-aio.sh" || rc=$?
[[ $rc == 22 && ! -e "$tmp/ran" ]] || bad "install-aio executed a failed download"
PATH="$tmp/mock-bin:$PATH" INSTALL_MARKER="$tmp/ran" CURL_STATUS=0 bash "$tmp/aio/install-aio.sh" "two words"
expect "install-aio forwards arguments" "two words" "$(cat "$tmp/ran")"

# Install a binary only after the new file and its rollback copy are ready.
eval "$(sed -n '/^install_vynel_binary()/,/^)/p' scripts/install.sh)"
printf '#!/bin/sh\n# old\n' >"$tmp/vynel"
chmod 755 "$tmp/vynel"
printf '#!/bin/sh\n# new\n' >"$tmp/new-binary"
mkdir "$tmp/vynel.prev"
install_vynel_binary "$tmp/new-binary" "$tmp/vynel" 2>/dev/null && bad "failed backup reported success"
expect "failed backup preserves running binary" "# old" "$(tail -n1 "$tmp/vynel")"
rmdir "$tmp/vynel.prev"
install_vynel_binary "$tmp/new-binary" "$tmp/vynel"
expect "installed binary" "# new" "$(tail -n1 "$tmp/vynel")"
expect "rollback binary" "# old" "$(tail -n1 "$tmp/vynel.prev")"

# The running binary and the staging path can differ during an update.
(
  eval "$(sed -n '/^install_release_binary()/,/^}/p; /^install_vynel()/,/^}/p' scripts/install.sh)"
  VYNEL_BIN="$tmp/custom vynel" VYNEL_TARGET="$tmp/staged" VYNEL_CHANGED=0
  GOARCH=amd64 RELEASE=latest LOCAL_BIN="" VYNEL_RELEASE_TRIES=1 FROM_SOURCE=0 ASSUME_YES=1
  printf '#!/bin/sh\necho custom-version\n' >"$VYNEL_BIN"
  chmod 755 "$VYNEL_BIN"
  info() { :; }
  green() { echo "$*"; }
  red() { :; }
  release_sums() { sha256sum "$VYNEL_BIN" | awk '{print $1, "vynel-linux-amd64"}' >"$1/SHA256SUMS"; }
  release_binary() { return 1; }
  build_from_source() { exit 2; }
  [[ "$(install_vynel)" == *"already the latest: custom-version" ]] || exit 1
  release_sums() { return 1; }
  rc=0; install_vynel || rc=$?
  [[ $rc == 1 && $VYNEL_CHANGED == 0 && ! -e "$VYNEL_TARGET" ]]
) || bad "update ignored the configured vynel binary"

# An unsuccessful join leaves the old files in place and resumes a previously running service.
(
  export CASE_DIR="$tmp/node-rejoin"
  mkdir -p "$CASE_DIR/node"
  for f in node.key ca.crt panel.json node.crt; do printf '%s' "$f" >"$CASE_DIR/node/$f"; done
  {
    sed -n '/^do_node()/,/^)/p' scripts/install.sh
    cat <<'TEST'
set -euo pipefail
NODE_DATA="$CASE_DIR/node" NODE_UNIT="$CASE_DIR/node.service" MODE=node WIZARD=0
TOKEN=vyn1.test COUNTRY=NL FIREWALL="" NODE_INSTALLED=1 VYNEL_CHANGED=0
BASE_PKGS=()
detect_ip() { :; }; detect_country() { :; }; preflight_ports() { :; }; ensure_ntp() { :; }
ensure_packages() { :; }; install_xray() { :; }; install_nginx() { :; }
drop_temp_swap() { rm -f "$CASE_DIR/temp-swap"; }; open_ports() { :; }; info() { :; }; wait_active() { :; }
install_vynel() { touch "$CASE_DIR/temp-swap"; [[ "$FAIL" != build ]]; }
die() { exit 1; }
systemctl() { printf '%s\n' "$*" >>"$CASE_DIR/systemctl"; }
check_ports() { systemctl stop vynel-node; }
vynel() { [[ "$*" != "node join "* ]]; }
do_node
TEST
  } >"$CASE_DIR/run.sh"
  rc=0; FAIL=build bash "$CASE_DIR/run.sh" || rc=$?
  [[ $rc -eq 1 && ! -e "$CASE_DIR/temp-swap" ]] || exit 1
  ! grep -qx 'stop vynel-node' "$CASE_DIR/systemctl" || exit 1
  rc=0; FAIL=join bash "$CASE_DIR/run.sh" || rc=$?
  [[ $rc -eq 1 && ! -e "$CASE_DIR/temp-swap" ]] || exit 1
  for f in node.key ca.crt panel.json node.crt; do [[ "$(cat "$CASE_DIR/node/$f")" == "$f" ]] || exit 1; done
  grep -qx 'stop vynel-node' "$CASE_DIR/systemctl" &&
    grep -qx 'start vynel-node' "$CASE_DIR/systemctl"
) || bad "failed join did not preserve the previous credentials and service"

# Older vynel-update workers launch bash without passing a locked fd 3.
# Stop at the first installer step after locking, before touching the installation.
(
  export INSTALL_ENV="$tmp/worker.env"
  {
    sed -n '/^update_unit_cgroup()/,/^}/p; /^has_ancestor_pid()/,/^}/p; /^do_update()/,/^)/p' scripts/install.sh
    cat <<'TEST'
set -euo pipefail
die() { echo "$*" >&2; exit 1; }
systemctl() {
  case "$*" in
    "is-active --quiet vynel-update") [[ -n "$WORKER_PID" ]] ;;
    "show -p MainPID --value vynel-update")
      case "$WORKER_PID" in
        unknown) return 1 ;;
        self) echo "$$" ;;
        *) echo "$WORKER_PID" ;;
      esac
      ;;
    *) die "unexpected systemctl call: $*" ;;
  esac
}
load_update_source() {
  if flock -n "$INSTALL_ENV.lock" true; then die "installer did not hold the lock"; fi
  exit 0
}
do_update
TEST
  } >"$tmp/worker.sh"
  export WORKER_PID=$BASHPID
  bash "$tmp/worker.sh" 3>&- || exit 1
  # Direct unit execution (MainPID == $$) and wrapper shell (MainPID == grandparent).
  WORKER_PID=self bash "$tmp/worker.sh" 3>&- || exit 1
  bash -c 'bash "$1"' _ "$tmp/worker.sh" 3>&- || exit 1
  # Competing unit PIDs (init, zero, unrelated sibling process) and lookup failure must fail closed.
  if WORKER_PID=1 bash "$tmp/worker.sh" 3>&- 2>"$tmp/busy"; then exit 1; fi
  grep -qx 'an update is already running' "$tmp/busy" || exit 1
  if WORKER_PID=0 bash "$tmp/worker.sh" 3>&- 2>"$tmp/busy"; then exit 1; fi
  grep -qx 'an update is already running' "$tmp/busy" || exit 1
  sleep 30 &
  other_pid=$!
  rc=0
  WORKER_PID="$other_pid" bash "$tmp/worker.sh" 3>&- 2>"$tmp/busy" || rc=$?
  kill "$other_pid" 2>/dev/null || true
  wait "$other_pid" 2>/dev/null || true
  [[ $rc -ne 0 ]] || exit 1
  grep -qx 'an update is already running' "$tmp/busy" || exit 1
  if WORKER_PID=unknown bash "$tmp/worker.sh" 3>&- 2>"$tmp/busy"; then exit 1; fi
  grep -qx 'cannot identify the active vynel-update process' "$tmp/busy" || exit 1
  WORKER_PID="" bash "$tmp/worker.sh" 3>&- || exit 1
  exec 3<>"$INSTALL_ENV.lock"
  flock -n 3 || exit 1
  if bash "$tmp/worker.sh" 3>&- 2>"$tmp/busy"; then exit 1; fi
  grep -qx 'an update is already running' "$tmp/busy" || exit 1
  bash "$tmp/worker.sh"
) || bad "update lock did not distinguish its own worker from a competing update"

# cgroup matching recognises vynel-update.service in v1/v2 layouts without matching similar unit names.
(
  eval "$(sed -n '/^update_unit_cgroup()/,/^}/p' scripts/install.sh)"
  for good in \
    '0::/system.slice/vynel-update.service' \
    '1:name=systemd:/system.slice/vynel-update.service' \
    '0::/system.slice/vynel-update.service/child' \
    '0::/vynel-update.service'; do
    printf '%s\n' "$good" >"$tmp/cgroup"
    update_unit_cgroup "$tmp/cgroup" || exit 1
  done
  for bad_cg in \
    '0::/user.slice/user-0.slice/session-1.scope' \
    '0::/system.slice/vynel.service' \
    '0::/system.slice/other-vynel-update.service' \
    '0::/system.slice/vynel-update.service.bak'; do
    printf '%s\n' "$bad_cg" >"$tmp/cgroup"
    if update_unit_cgroup "$tmp/cgroup"; then exit 1; fi
  done
  if update_unit_cgroup "$tmp/no-such-cgroup"; then exit 1; fi
) || bad "update_unit_cgroup matched wrong cgroup entries"

(
  eval "$(sed -n '/^commit_migration_handoff()/,/^}/p; /^wait_active()/,/^}/p' scripts/install.sh)"
  DATA="$tmp/panel" NODE_DATA="$tmp/node" MIGRATE_FROM=fixture
  PUBLIC_IP="" BACKUP_REMOTE_NODES=0 MIGRATE_SOURCE_IP="" MIGRATE_URL=""
  red() { :; }; green() { :; }; info() { :; }
  slept=0
  sleep() { slept=$((slept + $1)); SECONDS=$((SECONDS + $1)); }
  systemctl() { if [[ $1 == is-active ]]; then echo active; else echo 42; fi; }
  curl() {
    [[ "$*" == *"--unix-socket $want "* ]] || return 1
    if [[ -e "$tmp/slow" ]]; then rm "$tmp/slow"; return 1; fi
    echo "$pid_reply"
  }
  want="$NODE_DATA/vynel-node.ready.sock" pid_reply=41 slept=0
  if wait_active vynel-node 30 ready; then exit 1; fi
  (( slept >= 30 && slept <= 34 )) || exit 1
  pid_reply=42
  touch "$tmp/slow"
  wait_active vynel-node 30 ready || exit 1
  want="$DATA/vynel.ready.sock"
  wait_active vynel 30 ready || exit 1
  admin() {
    echo "$*" >>"$tmp/resumes"
    [[ "$*" != "bot resume" || $mode != resume-fails ]]
  }
  vynel() {
    [[ "$*" == "migrate commit fixture" ]] || return 1
    [[ $mode != rejected ]] || return 1
    if [[ -f "$tmp/lost" ]]; then rm "$tmp/lost"; return 1; fi
    echo "handoff committed"
  }
  mode=rejected
  commit_migration_handoff
  [[ $MIGRATE_HANDOFF == warn && ! -e "$tmp/resumes" ]] || exit 1
  mode=lost
  touch "$tmp/lost"
  commit_migration_handoff
  [[ $MIGRATE_HANDOFF == ok && "$(cat "$tmp/resumes")" == $'setting webhooks.paused false\nbot resume' ]] || exit 1
  mode=resume-fails
  commit_migration_handoff
  [[ $MIGRATE_HANDOFF == resume_failed ]]
) || bad "migration handoff or application readiness"

(
  touch "$tmp/own-archive"
  for reason in normal error signal; do
    touch "$tmp/snapshot"
    bash -c '
      eval "$(sed -n "/^cleanup_migrate_tmp()/,/^}/p; /^cleanup_setup_dir()/,/^}/p; /^trap cleanup_setup_dir EXIT/p" scripts/install.sh)"
      MIGRATE_TMP="$1/snapshot" RESTORE="$1/own-archive" SETUP_DIR=""
      drop_temp_swap() { :; }
      case "$2" in error) exit 1 ;; signal) kill -TERM "$$" ;; esac
    ' _ "$tmp" "$reason" || [[ "$reason" != normal ]] || exit 1
    [[ ! -e "$tmp/snapshot" && -e "$tmp/own-archive" ]] || exit 1
  done
) || bad "migration snapshot cleanup"

# A dependency failure leaves the live binary intact. A failing candidate restores the
# previously working binary, data, Xray and service after its attempted startup.
(
  export CASE_DIR="$tmp/update"
  mkdir -p "$CASE_DIR/data" "$CASE_DIR/xray"
  printf old-data >"$CASE_DIR/data/panel.db"
  printf old-xray >"$CASE_DIR/xray/xray"
  printf old-source >"$CASE_DIR/install.env"
  printf 'After=network-online.target\n' >"$CASE_DIR/vynel.service"
  cat >"$CASE_DIR/vynel" <<'TEST'
#!/usr/bin/env bash
case "$1" in
  version) echo "vynel old" ;;
  admin) printf 'encrypted backup fixture' >"${!#}" ;;
esac
TEST
  cat >"$CASE_DIR/next" <<'TEST'
#!/usr/bin/env bash
case "$1" in
  version)
    if [[ "${2:-}" == --readiness-protocol ]]; then
      [[ "$FAIL" != legacy ]] || exit 1
      echo 1
    else
      echo "vynel next"
    fi ;;
  admin) [[ "$(cat "$3/panel.db")" == old-data ]] && printf schema-check >"$3/panel.db" ;;
esac
TEST
  chmod 755 "$CASE_DIR/vynel" "$CASE_DIR/next"
  cp -p "$CASE_DIR/vynel" "$CASE_DIR/old"
  {
    sed -n '/^install_vynel_binary()/,/^)/p; /^backup_before_update()/,/^}/p; /^update_unit_cgroup()/,/^}/p; /^has_ancestor_pid()/,/^}/p; /^do_update()/,/^)/p' scripts/install.sh
    cat <<'TEST'
set -euo pipefail
export PATH="$CASE_DIR:$PATH"
DATA="$CASE_DIR/data" PANEL_UNIT="$CASE_DIR/vynel.service" NODE_UNIT="$CASE_DIR/vynel-node.service"
VYNEL_BIN="$CASE_DIR/vynel" INSTALL_ENV="$CASE_DIR/install.env" LOCAL_BIN=""
XRAY_DIR="$CASE_DIR/xray" XRAY_LINK="$CASE_DIR/xray-link"
WIZARD=0 PANEL_INSTALLED=1 PANEL_WITH_NODE=1 NODE_INSTALLED=0 BASE_PKGS=()
flock() { :; }; load_update_source() { :; }; configure_release() { :; }; installed_text() { :; }
ensure_ntp() { :; }; ensure_packages() { :; }; info() { :; }; red() { :; }; green() { :; }
drop_temp_swap() { rm -f "$CASE_DIR/temp-swap"; }; installed_node_mode() { echo node; }; journalctl() { :; }
die() { echo "$*"; exit 1; }
install_vynel() { touch "$CASE_DIR/temp-swap"; cp -p "$CASE_DIR/next" "$VYNEL_TARGET"; VYNEL_CHANGED=1; }
install_nginx() { vynel version | grep -qx 'vynel old'; if [[ "$FAIL" == nginx ]]; then die "nginx failed"; fi; }
install_xray() { printf new-xray >"$XRAY_DIR/xray"; }
systemctl() {
  printf '%s\n' "$*" >>"$CASE_DIR/systemctl"
  if [[ "$1" == is-active && "${!#}" == vynel-update ]]; then return 1; fi
  if [[ "$1" == start ]] && vynel version | grep -qx 'vynel next'; then printf migrated >"$DATA/panel.db"; fi
}
wait_active() {
  case "$FAIL:${3:-}" in setting:ready|legacy:) return 0 ;; esac
  vynel version | grep -qx 'vynel old'
}
save_install_env() { printf changed-source >"$INSTALL_ENV"; }
script_command() { echo installer; }
admin() { return 1; }
pink() { :; }; line() { :; }; print_security_block() { :; }
apply_firewall() { :; }; apply_ssh() { :; }
do_update
TEST
  } >"$CASE_DIR/run.sh"
  for scenario in nginx start; do
    rc=0; FAIL="$scenario" bash "$CASE_DIR/run.sh" || rc=$?
    [[ $rc -eq 1 && ! -e "$CASE_DIR/temp-swap" && "$("$CASE_DIR/vynel" version)" == "vynel old" &&
       "$(cat "$CASE_DIR/xray/xray")" == old-xray &&
       "$(cat "$CASE_DIR/data/panel.db")" == old-data &&
       "$(cat "$CASE_DIR/install.env")" == old-source ]] || exit 1
    if [[ "$scenario" == nginx ]]; then
      ! grep -qx 'stop vynel' "$CASE_DIR/systemctl" || exit 1
    else
      grep -qx 'start vynel' "$CASE_DIR/systemctl" || exit 1
      grep -qx 'After=network-online.target' "$CASE_DIR/vynel.service" || exit 1
    fi
  done
  for scenario in setting legacy; do
    cp -p "$CASE_DIR/old" "$CASE_DIR/vynel"
    printf old-data >"$CASE_DIR/data/panel.db"
    printf old-xray >"$CASE_DIR/xray/xray"
    printf old-source >"$CASE_DIR/install.env"
    FAIL="$scenario" bash "$CASE_DIR/run.sh" &&
      [[ "$("$CASE_DIR/vynel" version)" == "vynel next" &&
       "$(cat "$CASE_DIR/data/panel.db")" == migrated &&
       "$(cat "$CASE_DIR/install.env")" == changed-source ]] || exit 1
  done
) || bad "failed update changed the previous installation"

if command -v jq >/dev/null; then
  # A manually resumed release accepts the same tag and a draft, and refuses a different SHA
  # or a published release. A failed query must also stop the release.
  release_step="$(sed -n '/^          if \[ "\$GITHUB_EVENT_NAME"/,/^      - name: Release text/s/^          //p' .github/workflows/release.yml)"
  release_check() {
    GITHUB_EVENT_NAME=workflow_dispatch INPUT_VERSION=1.2.3 GITHUB_ENV="$tmp/release.env" GITHUB_REPOSITORY=example/vynel \
      REMOTE_SHA="$1" MOCK_RELEASE="$2" bash -e -o pipefail -c '
        git() {
          case "$1" in
            rev-parse) echo aaaa0000 ;;
            ls-remote) printf "%s\trefs/tags/v1.2.3\n" "$REMOTE_SHA" ;;
          esac
        }
        gh() {
          case "$MOCK_RELEASE" in
            none) echo "[]" ;;
            fail) return 1 ;;
            mixed) echo "[{\"tag_name\":\"v1.2.3\",\"draft\":true},{\"tag_name\":\"v1.2.3\",\"draft\":false}]" ;;
            *) printf "[{\"tag_name\":\"v1.2.3\",\"draft\":%s}]\n" "$MOCK_RELEASE" ;;
          esac
        }
        eval "$1"
      ' _ "$release_step"
  }
  release_check aaaa0000 none && release_check aaaa0000 true || bad "manual release cannot resume an existing tag"
  if release_check bbbb0000 true || release_check aaaa0000 false || release_check aaaa0000 mixed || release_check aaaa0000 fail; then
    bad "manual release ignored a wrong tag, a published release or a failed lookup"
  fi
fi

# The installer imports the exported subscription tokens by default.
(
  eval "$(sed -n '/^import_users()/,/^}/p' scripts/install.sh)"
  RESTORE="" USERS_FILE="$tmp/users export.json"
  touch "$USERS_FILE"
  info() { :; }; green() { :; }
  admin() { printf '%s\n' "$@" >"$tmp/import-args"; }
  import_users
)
diff -u <(printf '%s\n' user transfer import --mode upsert "$tmp/users export.json") "$tmp/import-args" || bad "installer changed the user import options"

# The Go download catalogue contains a separate digest for every OS and architecture.
eval "$(sed -n '/^go_archive_sha256()/,/^}/p' scripts/install.sh)"
want_go="$(printf 'a%.0s' {1..64})"
got_go="$(
  curl() {
    [[ "${!#}" == 'https://go.dev/dl/?mode=json&include=all' ]] || return 22
    printf '[{"files":[{"filename":"go.linux-arm64.tar.gz","sha256":"other"},{"filename":"go.linux-amd64.tar.gz","sha256":"%s"}]}]' "$want_go"
  }
  go_archive_sha256 go.linux-amd64.tar.gz
)"
expect "Go archive checksum by filename" "$want_go" "$got_go"

# ---- xray_digest_ok and caddy_digest_ok are fail-closed ----
xray_fn="$(sed -n '/^xray_digest_ok()/,/^}/p' scripts/install.sh)"
caddy_fn="$(sed -n '/^caddy_digest_ok()/,/^}/p' scripts/install.sh)"
[[ -n "$xray_fn" ]] || bad "xray_digest_ok not found in install.sh"
[[ -n "$caddy_fn" ]] || bad "caddy_digest_ok not found in install.sh"
printf 'payload' >"$tmp/payload.bin"
good_sha="$(sha256sum "$tmp/payload.bin" | awk '{print $1}')"
bad_sha="$(printf '0%.0s' {1..64})"

run_digest_test() { # fn_body allow_unsigned mock_body call_args...
  local fn_body="$1" allow="$2" mock_body="$3"; shift 3
  ALLOW_UNSIGNED="$allow" bash -c "
    red() { :; }
    gh() { printf '%s' \"\$1\"; }
    curl() { $mock_body; }
    $fn_body
    \"\$@\"
  " _ "$@"
}

run_digest_test "$xray_fn" 0 'return 22' xray_digest_ok https://example.com/xray.zip "$tmp/payload.bin" && bad "xray_digest_ok accepted missing .dgst"
run_digest_test "$xray_fn" 1 'return 22' xray_digest_ok https://example.com/xray.zip "$tmp/payload.bin" || bad "xray_digest_ok did not allow missing .dgst with ALLOW_UNSIGNED=1"
run_digest_test "$xray_fn" 0 'out=""; while [[ $# -gt 0 ]]; do [[ "$1" == -o ]] && out="$2"; shift; done; printf "MD5= 1234\n" >"$out"' xray_digest_ok https://example.com/xray.zip "$tmp/payload.bin" && bad "xray_digest_ok accepted .dgst without SHA2-256="
run_digest_test "$xray_fn" 1 "out=''; while [[ \$# -gt 0 ]]; do [[ \"\$1\" == -o ]] && out=\"\$2\"; shift; done; printf 'SHA2-256= %s\n' '$bad_sha' >\"\$out\"" xray_digest_ok https://example.com/xray.zip "$tmp/payload.bin" && bad "xray_digest_ok accepted mismatched SHA2-256"
run_digest_test "$xray_fn" 0 "out=''; while [[ \$# -gt 0 ]]; do [[ \"\$1\" == -o ]] && out=\"\$2\"; shift; done; printf 'SHA2-256= %s\n' '$good_sha' >\"\$out\"" xray_digest_ok https://example.com/xray.zip "$tmp/payload.bin" || bad "xray_digest_ok rejected valid SHA2-256"

run_digest_test "$caddy_fn" 0 'return 22' caddy_digest_ok v2.9.0 caddy_2.9.0_linux_amd64.tar.gz "$tmp/payload.bin" && bad "caddy_digest_ok accepted missing checksums"
run_digest_test "$caddy_fn" 1 'return 22' caddy_digest_ok v2.9.0 caddy_2.9.0_linux_amd64.tar.gz "$tmp/payload.bin" || bad "caddy_digest_ok did not allow missing checksums with ALLOW_UNSIGNED=1"
run_digest_test "$caddy_fn" 1 "out=''; while [[ \$# -gt 0 ]]; do [[ \"\$1\" == -o ]] && out=\"\$2\"; shift; done; printf '%s  caddy_2.9.0_linux_amd64.tar.gz\n' '$bad_sha' >\"\$out\"" caddy_digest_ok v2.9.0 caddy_2.9.0_linux_amd64.tar.gz "$tmp/payload.bin" && bad "caddy_digest_ok accepted mismatched SHA-256"
run_digest_test "$caddy_fn" 0 "out=''; while [[ \$# -gt 0 ]]; do [[ \"\$1\" == -o ]] && out=\"\$2\"; shift; done; printf '%s  caddy_2.9.0_linux_amd64.tar.gz\n' '$good_sha' >\"\$out\"" caddy_digest_ok v2.9.0 caddy_2.9.0_linux_amd64.tar.gz "$tmp/payload.bin" || bad "caddy_digest_ok rejected valid SHA-256"

sha512="$(sha512sum "$tmp/payload.bin" | awk '{print $1}')"
printf '%s  %s\n' "$sha512" caddy_2.11.9_linux_amd64.tar.gz >"$tmp/caddy-sums"
mock_sums='while [[ "$1" != -o ]]; do shift; done; cp "$CADDY_SUMS" "$2"'
CADDY_SUMS="$tmp/caddy-sums" run_digest_test "$caddy_fn" 0 "$mock_sums" caddy_digest_ok v2.11.9 caddy_2.11.9_linux_amd64.tar.gz "$tmp/payload.bin" || bad "caddy_digest_ok rejected valid SHA-512"
printf 'changed' >"$tmp/payload.bin"
CADDY_SUMS="$tmp/caddy-sums" run_digest_test "$caddy_fn" 1 "$mock_sums" caddy_digest_ok v2.11.9 caddy_2.11.9_linux_amd64.tar.gz "$tmp/payload.bin" && bad "caddy_digest_ok accepted mismatched SHA-512"

# ---- mode_ports, check_busy_ports and cert_summary_text ----
port_fns="$(sed -n '/^gateway_port_spec()/,/^# Required ports must be free/p' scripts/install.sh | sed '$d')"
cert_summary_fn="$(sed -n '/^cert_summary_text()/,/^}/p' scripts/install.sh)"
[[ -n "$port_fns" ]] || bad "port check functions not found in install.sh"
[[ -n "$cert_summary_fn" ]] || bad "cert_summary_text not found in install.sh"

run_port_test() { # tcp_ss_output mode gw_listen [udp_ss_output [panel_installed [node_installed [panel_with_node]]]]
  SS_MOCK="$1" SS_UDP_MOCK="${4:-}" PANEL_INSTALLED="${5:-0}" NODE_INSTALLED="${6:-0}" PANEL_WITH_NODE="${7:-0}" bash -c "
    set -euo pipefail
    red() { printf '%s\n' \"\$*\"; }
    ss() {
      case \$1 in
        -Hltnp) printf '%s\n' \"\$SS_MOCK\" ;;
        -Hlunp) printf '%s\n' \"\$SS_UDP_MOCK\" ;;
      esac
    }
    $port_fns
    check_busy_ports \"\$1\" \"\$2\"
  " _ "$2" "$3"
}

got_gw="$(bash -c "$port_fns; printf '%s|%s' \"\$(gateway_port_spec ':9443')\" \"\$(gateway_port_spec '127.0.0.1:19443')\"")"
expect "gateway_port_spec" "9443:any|19443:loopback" "$got_gw"
expect "localhost gateway bind" "19443:loopback" "$(bash -c "$port_fns; gateway_port_spec localhost:19443")"
expect "empty gateway listen port" "9443" "$(bash -c "$port_fns; gateway_port ''")"
expect "IPv6 gateway bind" "19443:loopback6" "$(bash -c "$port_fns; gateway_port_spec '[::1]:19443'")"

aio_ports="$(bash -c "$port_fns; mode_ports aio ':9443' | cut -d: -f1 | paste -sd, -")"
panel_ports="$(bash -c "$port_fns; mode_ports panel ':9443' | cut -d: -f1 | paste -sd, -")"
node_ports="$(bash -c "$port_fns; mode_ports node ':9443' | cut -d: -f1 | paste -sd, -")"
manual_ports="$(bash -c "$port_fns; mode_ports node-manual ':9443'")"
expect "aio mode_ports" "80,443,8443,2096,2097,9443,10085,443/udp" "$aio_ports"
expect "panel mode_ports" "80,443,2096,2097,9443" "$panel_ports"
expect "node mode_ports" "80,443,8443,10085,443/udp" "$node_ports"
expect "node-manual mode_ports" "" "$manual_ports"

ss_clean=$'LISTEN 0 4096 127.0.0.53%lo:53 0.0.0.0:* users:(("systemd-resolve",pid=512,fd=14))\nLISTEN 0 4096 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=600,fd=3))'
run_port_test "$ss_clean" aio ":9443" >/dev/null || bad "check_busy_ports flagged clean server"

ss_udp_443='UNCONN 0 0 0.0.0.0:443 0.0.0.0:* users:(("hysteria",pid=4242,fd=7))'
rc=0; out="$(run_port_test "" node ":9443" "$ss_udp_443" 2>&1)" || rc=$?
[[ "$rc" -ne 0 ]] || bad "fresh managed node did not catch busy 443/udp"
[[ "$out" == *"443/udp"* && "$out" == *"hysteria (pid 4242, 0.0.0.0:443)"* ]] || bad "unexpected UDP conflict output: $out"
[[ "$out" != *"443/tcp"* ]] || bad "UDP 443 owner also reported as TCP"
run_port_test "" node ":9443" "$ss_udp_443" 0 1 >/dev/null || bad "existing node flagged busy 443/udp"
run_port_test "" aio ":9443" "$ss_udp_443" 1 0 1 >/dev/null || bad "existing aio flagged busy 443/udp"
rc=0; out="$(run_port_test "" aio ":9443" "$ss_udp_443" 1 0 0 2>&1)" || rc=$?
[[ "$rc" -ne 0 && "$out" == *"443/udp"* ]] || bad "panel to aio upgrade missed busy 443/udp: $out"
run_port_test "" panel ":9443" "$ss_udp_443" >/dev/null || bad "panel falsely flagged UDP 443"
run_port_test "" restore ":9443" "$ss_udp_443" >/dev/null || bad "restore falsely flagged UDP 443 before reading mode"
ss_tcp_443='LISTEN 0 128 0.0.0.0:443 0.0.0.0:* users:(("haproxy",pid=707,fd=7))'
rc=0; out="$(run_port_test "$ss_tcp_443" aio ":9443" "$ss_udp_443" 2>&1)" || rc=$?
[[ "$rc" -ne 0 && "$out" == *"443/tcp (VPN и HTTPS) — haproxy (pid 707, 0.0.0.0:443)"* && "$out" == *"443/udp (Hysteria2) — hysteria (pid 4242, 0.0.0.0:443)"* ]] || bad "shared port owners mixed: $out"
rc=0; out="$(run_port_test "$ss_tcp_443" aio ":9443" "$ss_udp_443" 1 0 1 2>&1)" || rc=$?
[[ "$rc" -ne 0 && "$out" == *"443/tcp"* && "$out" != *"443/udp"* ]] || bad "existing aio did not report only the TCP conflict: $out"

# UFW translates its status on non-English hosts.
open_ports_fn="$(sed -n '/^open_ports()/,/^}/p' scripts/install.sh)"
ufw_rules="$(LC_ALL='' LANGUAGE=ru_RU:ru bash -c "
  set -euo pipefail
  info() { :; }
  ufw() {
    case \$1 in
      status) if [[ \$LC_ALL == C && \$LANGUAGE == C ]]; then echo 'Status: active'; else echo 'Статус: активен'; fi ;;
      allow) printf '%s\n' \"\$2\" >>\"\$rules_file\" ;;
    esac
  }
  rules_file=\$1
  $open_ports_fn
  open_ports 443 443/udp
  if [[ -f \$rules_file ]]; then cat \"\$rules_file\"; fi
" _ "$tmp/ufw-rules")"
expect "UFW rules on a localized host" $'443/tcp\n443/udp' "$ufw_rules"

ss_python_8443=$'LISTEN 0 128 0.0.0.0:8443 0.0.0.0:* users:(("python",pid=415781,fd=7))\nLISTEN 0 4096 0.0.0.0:22 0.0.0.0:*'
out=""
rc=0; out="$(run_port_test "$ss_python_8443" aio ":9443" 2>&1)" || rc=$?
[[ "$rc" -ne 0 ]] || bad "aio did not catch 0.0.0.0:8443 held by python"
[[ "$out" == *"127.0.0.1:8443"* && "$out" == *"python (pid 415781, 0.0.0.0:8443)"* && "$out" == *"ps -fp 415781 && systemctl status 415781"* ]] || bad "unexpected aio 8443 output: $out"
rc=0; run_port_test "$ss_python_8443" node ":9443" >/dev/null 2>&1 || rc=$?
[[ "$rc" -ne 0 ]] || bad "node did not catch 0.0.0.0:8443"
run_port_test "$ss_python_8443" panel ":9443" >/dev/null || bad "panel falsely flagged 8443"

ss_pub_8443='LISTEN 0 128 203.0.113.10:8443 0.0.0.0:* users:(("other",pid=900,fd=5))'
run_port_test "$ss_pub_8443" aio ":9443" >/dev/null || bad "loopback 8443 falsely conflicted with non-loopback 203.0.113.10:8443"

ss_nginx_80=$'LISTEN 0 511 0.0.0.0:80 0.0.0.0:* users:(("nginx",pid=101,fd=6))\nLISTEN 0 511 [::]:80 [::]:* users:(("nginx",pid=101,fd=7))'
rc=0; out="$(run_port_test "$ss_nginx_80" aio ":9443" 2>&1)" || rc=$?
[[ "$rc" -ne 0 ]] || bad "aio did not catch nginx on :80"
[[ "$out" == *"systemctl disable --now nginx"* ]] || bad "nginx hint missing: $out"

ss_gw_9443='LISTEN 0 128 0.0.0.0:9443 0.0.0.0:* users:(("custom",pid=777,fd=4))'
rc=0; run_port_test "$ss_gw_9443" aio ":9443" >/dev/null 2>&1 || rc=$?
[[ "$rc" -ne 0 ]] || bad "aio did not catch busy gateway port 9443"
run_port_test "$ss_gw_9443" aio ":19443" >/dev/null || bad "aio checked 9443 even with custom --gateway-listen :19443"
run_port_test "$ss_gw_9443" aio "[::1]:9443" >/dev/null || bad "IPv4-only listener conflicted with IPv6 loopback gateway"
ss_gw_ipv6='LISTEN 0 128 [::1]:9443 [::]:* users:(("custom",pid=777,fd=4))'
rc=0; out="$(run_port_test "$ss_gw_ipv6" aio "[::1]:9443" 2>&1)" || rc=$?
[[ "$rc" -ne 0 && "$out" == *"[::1]:9443"* ]] || bad "IPv6 loopback gateway conflict missing: $out"

got_summary="$(bash -c "$cert_summary_fn; CERT_OK=1 CERT_FAIL_REASON='' ; a=\"\$(cert_summary_text)\"; CERT_OK=0 CERT_FAIL_REASON=nginx; b=\"\$(cert_summary_text)\"; CERT_OK=0 CERT_FAIL_REASON=service; c=\"\$(cert_summary_text)\"; CERT_OK=0 CERT_FAIL_REASON=''; d=\"\$(cert_summary_text)\"; printf '%s|%s|%s|%s' \"\$a\" \"\$b\" \"\$c\" \"\$d\"")"
[[ "$got_summary" == "выпущен|не выпущен — nginx не запустился"* && "$got_summary" == *"служба vynel не запущена"* && "$got_summary" == *"проверьте DNS и порт 80" ]] || bad "cert_summary_text unexpected: $got_summary"

# ---- --flag=value and missing value errors ----
rc=0; bash scripts/install.sh --gh-proxy=http://insecure.example/ >/dev/null 2>&1 || rc=$?
[[ "$rc" == 2 ]] || bad "--gh-proxy=http:// exited with $rc, want 2"
rc=0; miss_out="$(bash scripts/install.sh --domain 2>&1)" || rc=$?
[[ "$rc" -ne 0 && "$miss_out" == *"missing value for --domain"* ]] || bad "missing value for --domain not reported (rc=$rc): $miss_out"
rc=0; miss_out="$(bash scripts/install.sh --mode aio --email 2>&1)" || rc=$?
[[ "$rc" -ne 0 && "$miss_out" == *"missing value for --email"* ]] || bad "missing value for --email not reported (rc=$rc): $miss_out"

# ---- summary uses safe backup command and prints credentials at the end ----
if grep -q 'скопировать папку' scripts/install.sh; then
  bad "install.sh still recommends copying data folder as backup"
fi
grep -q 'бэкап: vynel admin backup' scripts/install.sh || bad "install.sh missing 'vynel admin backup' hint"
grep -q 'wait_active vynel-node 30 ready' scripts/install.sh || bad "do_node does not wait for vynel-node readiness socket"

# ---- wait_cert skips 300s hang when DNS mismatches (even without RESTORE) ----
wait_cert_fn="$(sed -n '/^wait_cert()/,/^}/p' scripts/install.sh)"
[[ -n "$wait_cert_fn" ]] || bad "wait_cert not found in install.sh"
rc=0
wc_out="$(bash -c "
  set -euo pipefail
  RESTORE='' PUBLIC_IP='203.0.113.10' CERT_OK=1
  pink() { printf '%s\n' \"\$*\"; }
  resolve() { echo '198.51.100.99'; }
  info() { exit 99; }
  $wait_cert_fn
  wait_cert example.com 203.0.113.10
" 2>&1)" || rc=$?
[[ "$rc" -eq 1 && "$wc_out" == *"ожидание сертификата пропущено"* ]] || bad "wait_cert did not skip on DNS mismatch (rc=$rc): $wc_out"

exit $fail
