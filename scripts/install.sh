#!/usr/bin/env bash
# vynel installer: one script for every role (docs/INSTALL_GUIDE.md).
#
#   bash <(curl -fsSL https://github.com/vyto4ka/vynel/releases/latest/download/install.sh)
#
# The installer is always taken from a release, never from a branch, and installs the binary of
# that same release: the latest published release (stable channel, the default) or, for trying a
# commit before it is released, the build CI makes of a branch (dev channel):
#
#   bash <(curl -fsSL https://github.com/vyto4ka/vynel/releases/download/edge-BRANCH/install.sh)
#   install.sh --channel dev --ref BRANCH      (BRANCH with "/" written as "-" in the URL above)
#   install.sh --binary ./vynel-linux-amd64    (a build from a CI run's artifacts, see docs/DEVELOPMENT.md)
#
# Without arguments it shows a menu: everything on one server, panel only, node only, update,
# uninstall. Every choice can also run unattended:
#
#   install.sh --mode aio   --domain nl.example.com [--email you@example.com] [--admin-login boss] --yes
#   install.sh --mode panel --domain panel.example.com [--email ...] --yes
#   install.sh --mode node  --token vyn1.…            (the command is shown in the panel: Ноды → + Нода)
#   install.sh --mode update
#   install.sh --mode harden  [--ssh-keys-only] [--ssh-port random|N] [--firewall on|off]
#   install.sh --mode uninstall [--purge] [--yes]
#
# Without a downloadable release vynel can be built from source (slow on small servers). Updates
# keep all data.
set -euo pipefail
# vynel: transactional update

# CI fills these in when it publishes this file as a release asset (scripts/release-assets.sh) and
# they are empty in the repository: the copy that came from a release follows that release. A
# stable release's installer follows the latest release, a dev build's follows its branch.
BUILT_RELEASE=""
BUILT_REF=""

REPO="${VYNEL_REPO:-https://github.com/vyto4ka/vynel.git}"
REF="${VYNEL_REF:-${BUILT_REF:-main}}"
# --ref (or VYNEL_REF) without --channel means the dev channel of that branch, as before channels existed.
REF_SET=0 CHANNEL="${VYNEL_CHANNEL:-}" LOCAL_BIN=""
[[ -n "${VYNEL_REF:-}" ]] && REF_SET=1
PROXY_SET=0
[[ -v VYNEL_GH_PROXY ]] && PROXY_SET=1
INSTALL_ENV=/etc/vynel/install.env
SRC=/opt/vynel-src
DATA=/var/lib/vynel
NODE_DATA=/var/lib/vynel-node
PANEL_UNIT=/etc/systemd/system/vynel.service
NODE_UNIT=/etc/systemd/system/vynel-node.service

MODE="" DOMAIN="" SUB_DOMAIN="" WEB_DOMAIN="" EMAIL="" NAME="" COUNTRY="" PUBLIC_IP="" GATEWAY_LISTEN=":9443"
ADMIN_LOGIN="admin" TOKEN="" BOT_TOKEN="" RESTORE="" BACKUP_PASSWORD="" USERS_FILE="" ASSUME_YES=0 PURGE=0 WIZARD=0
MIGRATE_FROM="" MIGRATE_SOURCE_IP="" MIGRATE_URL="" MIGRATE_TMP="" MIGRATE_HANDOFF="" MIGRATE_NODES_AUTO=0 MIGRATE_NODES_FAILED=""
DOMAIN_SET=0 SUB_DOMAIN_SET=0 WEB_DOMAIN_SET=0 ADMIN_LOGIN_SET=0 GATEWAY_SET=0
BACKUP_MODE="" BACKUP_DOMAIN="" BACKUP_SUB_DOMAIN="" BACKUP_WEB_DOMAIN="" BACKUP_EMAIL="" BACKUP_NAME=""
BACKUP_COUNTRY="" BACKUP_ADMIN_LOGIN="" BACKUP_LOGIN_MODE="" BACKUP_SESSION_PATHS="" BACKUP_REMOTE_NODES=""
BACKUP_HAS_BOT="" BACKUP_HAS_CERTS="" BACKUP_KEEP_REMOTE_NODES="" BACKUP_INSPECTED=0
PENDING_DNS_DOMAINS=()
GH_PROXY="${VYNEL_GH_PROXY:-}" FROM_SOURCE=0 ALLOW_UNSIGNED="${VYNEL_ALLOW_UNSIGNED_UPDATES:-0}"
VPN_IP="" SUB_IP="" FIREWALL="" SSH_PORT="" SSH_KEYS_ONLY="" SUB_PATH="" PANEL_PATH=""
LOGIN_MODE="" SESSION_PATHS="" MANUAL=0
NO_TUI="${VYNEL_NO_TUI:-0}" TUI=0 SETUP_BIN=""

cleanup_migrate_tmp() {
  if [[ -n "${MIGRATE_TMP:-}" ]]; then rm -f "$MIGRATE_TMP"; fi
}

red() { printf '\033[31m%s\033[0m\n' "$*"; }
green() { printf '\033[32m%s\033[0m\n' "$*"; }
pink() { printf '\033[35m%s\033[0m\n' "$*"; }
info() { printf '\033[36m==>\033[0m %s\n' "$*"; }
die() { red "error: $*" >&2; exit 1; }

usage() {
  cat <<EOF
Usage: install.sh                               (menu)
       install.sh --mode MODE [options]

Modes:
  aio        panel + VPN node on this server (one IP, one domain is enough)
  panel      panel only; VPN nodes are other servers
  node       VPN node for an existing panel (needs --token from the panel)
  node-manual  manual VPN node: the panel manages only Xray; nginx, certificates and the
             network (sysctl, firewall) stay with the admin (implies --manual)
  update     update everything installed here, keep the data
  harden     protect this server: firewall, SSH by key only, another SSH port
  uninstall  remove the services (--purge also deletes all data and binaries)

Options:
  --domain DOMAIN        aio: node domain; panel: panel domain (A record -> this server)
  --sub-domain DOMAIN    aio/panel: separate subscription domain (optional)
  --web-domain DOMAIN    aio/panel: separate panel UI domain (optional; overrides web.domain)
  --email EMAIL          email for Let's Encrypt (default admin@DOMAIN)
  --name NAME            aio: server name shown in VPN clients
  --country CC           aio: 2-letter country code for the flag (default: detected)
  --ip IP                public IP (default: detected)
  --vpn-ip IP            aio: address the VPN listens on (servers with several IPs)
  --sub-ip IP            aio: address of the subscriptions and the panel (default: the VPN one)
  --firewall on|off      firewall: only SSH and what vynel serves is open (default on for new installs)
  --ssh-keys-only        SSH: turn password login off (only when keys are installed)
  --ssh-port random|N    SSH: move to another port (the old one stays until you confirm)
  --gateway-listen ADDR  port for additional nodes (default :9443; 127.0.0.1:9443 = none)
  --admin-login LOGIN    web panel login (default admin; the password is generated)
  --login-mode MODE      aio/panel: password (default), link (no password: one-time links from the bot
                         or vynel admin login-link), miniapp (Telegram Mini App only, needs --bot-token)
  --session-paths        with --login-mode link: a random panel address for every session
  --sub-path PATH        aio/panel: path of subscription links (default /s/), e.g. sub, api/v1/client or /
  --panel-path PATH      aio/panel: secret path of the web panel (default: random, 12 characters)
  --token TOKEN          node: join token from the panel
  --manual               node: manual mode — only Xray is installed and managed by the panel;
                         nginx, certificates, sysctl and the firewall stay with the admin
  --bot-token TOKEN      aio/panel: Telegram bot token from @BotFather (optional)
  --restore FILE         aio/panel: restore users, nodes and keys from a backup (.tar.gz, or .age if encrypted)
  --migrate-from TOKEN   aio/panel: pull a one-time migration snapshot from an existing panel (vynm1.…)
                         and hand off the Telegram bot cleanly; combine with --domain/--sub-domain/--web-domain
                         to change domains during the move
  --migrate-source-ip IP optional direct IP of the source panel if DNS already moved
  --migrate-url URL      optional override for the source panel URL encoded in the migration token
  --users FILE           aio/panel: import users from a vynel export file (users only; see
                         "vynel admin user transfer export" on the old server). Remnawave and
                         3x-ui users are imported after the install: vynel admin user transfer
  --backup-password PASS password of an encrypted backup (asked when needed and not given)
  --channel CHANNEL      stable: the latest published release (default); dev: the build CI makes of a
                         branch from every push, to try a commit before it is released (see --ref)
  --ref BRANCH           the branch of the dev channel (implies --channel dev); "/" in the name is "-" in release names
  --binary FILE          install this vynel binary (e.g. from a CI run's artifacts) instead of downloading one
  --gh-proxy URL         HTTPS prefix for github.com downloads when GitHub is slow or blocked,
                         e.g. https://ghfast.top/ (also VYNEL_GH_PROXY)
  --allow-unsigned-updates  allow installing or updating when no release public key is configured
  --build-from-source    allow compiling vynel when no prebuilt release can be downloaded
  --no-tui               plain questions instead of the terminal form (also VYNEL_NO_TUI=1)
  --purge                uninstall: also delete data and binaries
  --yes                  do not ask questions
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --mode=*|--domain=*|--sub-domain=*|--web-domain=*|--email=*|--name=*|--country=*|--ip=*|--vpn-ip=*|--sub-ip=*|--firewall=*|--ssh-port=*|--gateway-listen=*|--admin-login=*|--login-mode=*|--sub-path=*|--panel-path=*|--bot-token=*|--restore=*|--migrate-from=*|--migrate-source-ip=*|--migrate-url=*|--users=*|--backup-password=*|--token=*|--ref=*|--channel=*|--binary=*|--gh-proxy=*)
      _opt="${1%%=*}"
      _val="${1#*=}"
      shift
      set -- "$_opt" "$_val" "$@"
      ;;
  esac
  case "$1" in
    --mode) [[ $# -ge 2 ]] || die "missing value for $1"; MODE="$2"; shift 2 ;;
    --domain) [[ $# -ge 2 ]] || die "missing value for $1"; DOMAIN="$2"; DOMAIN_SET=1; shift 2 ;;
    --sub-domain) [[ $# -ge 2 ]] || die "missing value for $1"; SUB_DOMAIN="$2"; SUB_DOMAIN_SET=1; shift 2 ;;
    --web-domain) [[ $# -ge 2 ]] || die "missing value for $1"; WEB_DOMAIN="$2"; WEB_DOMAIN_SET=1; shift 2 ;;
    --email) [[ $# -ge 2 ]] || die "missing value for $1"; EMAIL="$2"; shift 2 ;;
    --name) [[ $# -ge 2 ]] || die "missing value for $1"; NAME="$2"; shift 2 ;;
    --country) [[ $# -ge 2 ]] || die "missing value for $1"; COUNTRY="$2"; shift 2 ;;
    --ip) [[ $# -ge 2 ]] || die "missing value for $1"; PUBLIC_IP="$2"; shift 2 ;;
    --vpn-ip) [[ $# -ge 2 ]] || die "missing value for $1"; VPN_IP="$2"; shift 2 ;;
    --sub-ip) [[ $# -ge 2 ]] || die "missing value for $1"; SUB_IP="$2"; shift 2 ;;
    --firewall) [[ $# -ge 2 ]] || die "missing value for $1"; FIREWALL="$2"; shift 2 ;;
    --ssh-keys-only) SSH_KEYS_ONLY=yes; shift ;;
    --ssh-port) [[ $# -ge 2 ]] || die "missing value for $1"; SSH_PORT="$2"; shift 2 ;;
    --gateway-listen) [[ $# -ge 2 ]] || die "missing value for $1"; GATEWAY_LISTEN="$2"; GATEWAY_SET=1; shift 2 ;;
    --admin-login) [[ $# -ge 2 ]] || die "missing value for $1"; ADMIN_LOGIN="$2"; ADMIN_LOGIN_SET=1; shift 2 ;;
    --login-mode) [[ $# -ge 2 ]] || die "missing value for $1"; LOGIN_MODE="$2"; shift 2 ;;
    --session-paths) SESSION_PATHS=yes; shift ;;
    --sub-path) [[ $# -ge 2 ]] || die "missing value for $1"; SUB_PATH="$2"; shift 2 ;;
    --panel-path) [[ $# -ge 2 ]] || die "missing value for $1"; PANEL_PATH="$2"; shift 2 ;;
    --bot-token) [[ $# -ge 2 ]] || die "missing value for $1"; BOT_TOKEN="$2"; shift 2 ;;
    --restore) [[ $# -ge 2 ]] || die "missing value for $1"; RESTORE="$2"; shift 2 ;;
    --migrate-from) [[ $# -ge 2 ]] || die "missing value for $1"; MIGRATE_FROM="$2"; shift 2 ;;
    --migrate-source-ip) [[ $# -ge 2 ]] || die "missing value for $1"; MIGRATE_SOURCE_IP="$2"; shift 2 ;;
    --migrate-url) [[ $# -ge 2 ]] || die "missing value for $1"; MIGRATE_URL="$2"; shift 2 ;;
    --users) [[ $# -ge 2 ]] || die "missing value for $1"; USERS_FILE="$2"; shift 2 ;;
    --backup-password) [[ $# -ge 2 ]] || die "missing value for $1"; export VYNEL_BACKUP_PASSWORD="$2"; shift 2 ;;
    --token) [[ $# -ge 2 ]] || die "missing value for $1"; TOKEN="$2"; shift 2 ;;
    --manual) MANUAL=1; shift ;;
    --ref) [[ $# -ge 2 ]] || die "missing value for $1"; REF="$2"; REF_SET=1; shift 2 ;;
    --channel) [[ $# -ge 2 ]] || die "missing value for $1"; CHANNEL="$2"; shift 2 ;;
    --binary) [[ $# -ge 2 ]] || die "missing value for $1"; LOCAL_BIN="$2"; shift 2 ;;
    --gh-proxy) [[ $# -ge 2 ]] || die "missing value for $1"; GH_PROXY="$2"; PROXY_SET=1; shift 2 ;;
    --allow-unsigned-updates) ALLOW_UNSIGNED=1; shift ;;
    --build-from-source) FROM_SOURCE=1; shift ;;
    --yes|-y) ASSUME_YES=1; shift ;;
    --interactive|-i) WIZARD=1; shift ;;
    --uninstall) MODE=uninstall; shift ;;
    --update) MODE=update; shift ;;
    --purge) PURGE=1; shift ;;
    --no-tui) NO_TUI=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) usage; die "unknown option $1" ;;
  esac
done

PROXY_URL_RE='^https://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~/-]*)?$'
if [[ -n "$GH_PROXY" ]]; then
  if ! [[ "$GH_PROXY" =~ $PROXY_URL_RE ]]; then
    red "error: --gh-proxy must start with https:// (got '$GH_PROXY')" >&2
    exit 2
  fi
  [[ "$GH_PROXY" == */ ]] || GH_PROXY+="/"
fi
if [[ -n "${VYNEL_RELEASE_URL:-}" ]] && ! [[ "$VYNEL_RELEASE_URL" =~ $PROXY_URL_RE ]]; then
  red "error: VYNEL_RELEASE_URL must start with https:// (got '$VYNEL_RELEASE_URL')" >&2
  exit 2
fi

[[ $EUID -eq 0 ]] || die "run as root"

# ---- terminal helpers ----

have_tty() { [[ -r /dev/tty ]] && { : </dev/tty; } 2>/dev/null; }

# ask VAR "question" "default"
ask() {
  local answer="" prompt="$2"
  [[ -n "$3" ]] && prompt+=" [$3]"
  read -r -p "  $prompt: " answer </dev/tty || true
  printf -v "$1" '%s' "${answer:-$3}"
}

# ask_yes "question" y|n
ask_yes() {
  local answer="" hint="y/N"
  [[ "$2" == y ]] && hint="Y/n"
  read -r -p "  $1 [$hint]: " answer </dev/tty || true
  answer="${answer:-$2}"
  [[ "$answer" =~ ^[YyДд] ]]
}

# confirm "question": yes only on an explicit answer; without a terminal only with --yes.
confirm() {
  [[ $ASSUME_YES -eq 1 ]] && return 0
  local answer=""
  have_tty || { red "no terminal to ask: add --yes"; return 1; }
  printf '  %s [y/N] ' "$1"
  read -r answer </dev/tty || true
  [[ "$answer" =~ ^[YyДд] ]]
}

# resolve DOMAIN: its A record as public DNS sees it. Not /etc/hosts: Debian maps the server's own
# name to 127.0.1.1 there, and a domain named like the server would "resolve" to loopback.
resolve() {
  local bin ip=""
  for bin in "$SETUP_BIN" /usr/local/bin/vynel; do
    if [[ -n "$bin" && -x "$bin" ]] && ip="$("$bin" net resolve "$1" 2>/dev/null | head -1)" && [[ -n "$ip" ]]; then
      printf '%s' "$ip"
      return 0
    fi
  done
  ip="$(curl -fsS --max-time 5 -H 'accept: application/dns-json' "https://1.1.1.1/dns-query?name=$1&type=A" 2>/dev/null |
    grep -o '"data":"[0-9.]*"' | head -1 | cut -d'"' -f4 || true)"
  [[ -n "$ip" ]] || ip="$(getent ahostsv4 "$1" | awk '$1 !~ /^127\./ {print $1; exit}' || true)"
  printf '%s' "$ip"
}

# ask_domain VAR "question" "default" [IP] -> asks until the A record points at IP (default: the
# public IP) or the user accepts
ask_domain() {
  local d="" r want="${4:-$PUBLIC_IP}"
  while true; do
    ask d "$2" "${d:-$3}"
    d="$(printf '%s' "$d" | tr '[:upper:]' '[:lower:]' | sed 's#^https\?://##; s#/.*##')"
    if [[ ! "$d" =~ ^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$ ]]; then
      red "  «$d» не похоже на домен"
      d=""
      continue
    fi
    r="$(resolve "$d")"
    if [[ "$r" == "$want" ]]; then
      green "  ✓ $d → $want"
      break
    fi
    if [[ "$r" =~ ^(104\.(1[6-9]|2[0-7])|172\.(6[4-9]|7[01])|188\.114\.(9[6-9]|1[01][0-9])|162\.15[89]|141\.101|108\.162|190\.93|198\.41)\. ]]; then
      red "  ✗ $d за прокси Cloudflare (оранжевое облако). Включите «DNS only» (серое облако): A-запись $d → $want."
    else
      red "  ✗ $d → ${r:-ничего}, а нужно $want. Создайте A-запись $d → $want."
    fi
    ask_yes "Продолжить всё равно (сертификат не выпустится, пока DNS не поправлен)?" n && break
  done
  printf -v "$1" '%s' "$d"
}

# Pads by characters, not bytes (Cyrillic is two bytes per letter in UTF-8).
line() {
  local n pad
  n="$(printf '%s' "$1" | LC_ALL=C.UTF-8 wc -m 2>/dev/null || printf '%s' "$1" | wc -c)"
  pad=$(( 26 - n )); (( pad < 1 )) && pad=1
  printf '  %s%*s%s\n' "$1" "$pad" "" "$2"
}

country_name() {
  case "$1" in
    NL) echo "Нидерланды" ;; DE) echo "Германия" ;; FI) echo "Финляндия" ;; SE) echo "Швеция" ;;
    FR) echo "Франция" ;; GB) echo "Великобритания" ;; US) echo "США" ;; CA) echo "Канада" ;;
    PL) echo "Польша" ;; LV) echo "Латвия" ;; LT) echo "Литва" ;; EE) echo "Эстония" ;;
    AT) echo "Австрия" ;; CH) echo "Швейцария" ;; CZ) echo "Чехия" ;; ES) echo "Испания" ;;
    IT) echo "Италия" ;; RO) echo "Румыния" ;; BG) echo "Болгария" ;; HU) echo "Венгрия" ;;
    RS) echo "Сербия" ;; MD) echo "Молдова" ;; TR) echo "Турция" ;; KZ) echo "Казахстан" ;;
    AM) echo "Армения" ;; GE) echo "Грузия" ;; AE) echo "ОАЭ" ;; JP) echo "Япония" ;;
    SG) echo "Сингапур" ;; HK) echo "Гонконг" ;; RU) echo "Россия" ;; UA) echo "Украина" ;;
    *) echo "VPN" ;;
  esac
}

# ---- what is installed here ----

PANEL_INSTALLED=0 PANEL_WITH_NODE=0 NODE_INSTALLED=0
[[ -f "$PANEL_UNIT" ]] && PANEL_INSTALLED=1
[[ $PANEL_INSTALLED -eq 1 ]] && grep -q -- "--with-node" "$PANEL_UNIT" && PANEL_WITH_NODE=1
[[ -f "$NODE_UNIT" ]] && NODE_INSTALLED=1

installed_node_mode() {
  if grep -Eq '^ExecStart=.*[[:space:]]--manual(=true)?([[:space:]]|$)' "$NODE_UNIT" 2>/dev/null; then
    echo node-manual
  else
    echo node
  fi
}

installed_text() {
  if [[ $PANEL_WITH_NODE -eq 1 ]]; then echo "панель + нода (all-in-one)"
  elif [[ $PANEL_INSTALLED -eq 1 ]]; then echo "панель"
  elif [[ $NODE_INSTALLED -eq 1 ]]; then echo "нода"
  else echo "ничего"
  fi
}

# Back-compatible guesses for flag-only runs.
if [[ -z "$MODE" ]]; then
  if [[ -n "$TOKEN" ]]; then MODE=node
  elif [[ -n "${MIGRATE_FROM:-}" && ${WIZARD:-0} -eq 0 ]]; then MODE=restore
  elif [[ -n "${RESTORE:-}" && ${WIZARD:-0} -eq 0 ]]; then MODE=restore
  elif [[ -n "$DOMAIN" ]]; then MODE=aio
  fi
fi
if [[ "$MANUAL" == 1 && "$MODE" == node ]]; then
  MODE=node-manual
fi

# clear_screen: the questions start at the top of a clean terminal (the download and the curl
# command above them are of no use any more). Scrollback is kept.
clear_screen() {
  [[ -t 1 && "${TERM:-dumb}" != dumb ]] && printf '\033[H\033[2J'
  return 0
}

# bash_menu: the plain menu (no terminal form: --no-tui, an old release, a dumb terminal).
bash_menu() {
  clear_screen
  echo
  pink "  vynel — установка"
  echo "  На этом сервере сейчас: $(installed_text)"
  echo
  echo "  1) Всё на этом сервере: панель + VPN-нода   (проще всего начать с этого)"
  echo "  2) Только панель (VPN-ноды будут на других серверах)"
  echo "  3) Только VPN-нода для существующей панели  (нужен токен из панели)"
  echo "  4) Нода (ручная): только Xray, nginx и сеть настраиваются сами"
  echo "  5) Обновить установленное"
  echo "  6) Защитить сервер: файрвол, SSH только по ключу, другой порт SSH"
  echo "  7) Удалить"
  echo "  8) Восстановить из бэкапа: переезд или возврат 1 в 1 (.tar.gz / .age)"
  echo "  9) Переезд со старой панели по токену (vynm1.…)"
  echo
  local def=1 choice=""
  [[ $PANEL_INSTALLED -eq 1 || $NODE_INSTALLED -eq 1 ]] && def=5
  ask choice "Выберите" "$def"
  case "$choice" in
    1) MODE=aio ;; 2) MODE=panel ;; 3) MODE=node ;; 4) MODE=node-manual; MANUAL=1 ;; 5) MODE=update ;; 6) MODE=harden ;; 7) MODE=uninstall ;; 8) MODE=restore ;;
    9)
      MODE=restore
      ask MIGRATE_FROM "Токен переезда со старой панели (vynm1.…)" "$MIGRATE_FROM"
      MIGRATE_FROM="$(printf '%s' "$MIGRATE_FROM" | tr -d '[:space:]')"
      [[ "$MIGRATE_FROM" == vynm1.* && "${#MIGRATE_FROM}" -gt 6 ]] || die "токен переезда должен начинаться с vynm1."
      ;;
    *) die "нет такого пункта: $choice" ;;
  esac
  WIZARD=1
}

if [[ -z "$MODE" ]]; then
  have_tty || { usage; die "--mode is required when there is no terminal to ask questions"; }
  if [[ "$NO_TUI" == 1 || "${TERM:-dumb}" == dumb ]]; then
    bash_menu
  else
    MODE=tui # the form opens once the vynel binary is here (below)
  fi
fi
case "$MODE" in aio|panel|restore|node|node-manual|update|harden|uninstall|tui) ;; *) usage; die "unknown mode $MODE" ;; esac
case "$FIREWALL" in ""|on|off) ;; *) die "--firewall: on or off" ;; esac
[[ -z "$SSH_PORT" || "$SSH_PORT" == random || ( "$SSH_PORT" =~ ^[0-9]+$ && "$SSH_PORT" -ge 1024 && "$SSH_PORT" -le 65535 ) ]] || die "--ssh-port: random or 1024–65535"

# ---- uninstall ----

do_uninstall() {
  [[ $PANEL_INSTALLED -eq 1 || $NODE_INSTALLED -eq 1 ]] || { green "vynel не установлен"; exit 0; }
  echo "  Установлено: $(installed_text)"
  if [[ $WIZARD -eq 1 && $PURGE -eq 0 ]] && ask_yes "Удалить и все данные (пользователи, ключи, сертификаты)?" n; then
    PURGE=1
  fi
  if [[ $PURGE -eq 1 ]]; then
    confirm "Удалить $DATA, $NODE_DATA (пользователи, ключи, сертификаты) и бинарные файлы?" || die "отменено"
  elif [[ $WIZARD -eq 1 ]]; then
    confirm "Удалить службы (данные останутся в $DATA)?" || die "отменено"
  fi
  vynel firewall off >/dev/null 2>&1 || true # the rules follow the services; do not leave a closed server
  for unit in vynel vynel-node; do
    systemctl disable --now "$unit" 2>/dev/null || true
  done
  rm -f "$PANEL_UNIT" "$NODE_UNIT"
  systemctl daemon-reload
  if [[ $PURGE -eq 1 ]]; then
    systemctl disable vynel-ips 2>/dev/null || true
    rm -f /etc/systemd/system/vynel-ips.service /etc/modprobe.d/vynel-no-sctp.conf \
      /etc/apt/sources.list.d/vynel-nginx.list /etc/apt/preferences.d/99vynel-nginx /usr/share/keyrings/vynel-nginx-archive-keyring.gpg
    rm -rf "$DATA" "$NODE_DATA" /etc/sysctl.d/90-vynel.conf "$SRC" /etc/vynel \
      /usr/local/bin/vynel /usr/local/bin/vynel.prev /usr/local/bin/xray /usr/local/bin/caddy /usr/local/share/xray /var/www/vynel /var/www/vynel-node
  fi
  green "Удалено$([[ $PURGE -eq 1 ]] && echo " вместе со всеми данными")"
}

if [[ "$MODE" == uninstall ]]; then
  do_uninstall
  exit 0
fi

# ---- system checks ----

command -v apt-get >/dev/null || die "only Debian/Ubuntu are supported"
case "$(uname -m)" in
  x86_64) GOARCH=amd64 ;;
  aarch64|arm64) GOARCH=arm64 ;;
  *) die "unsupported architecture $(uname -m)" ;;
esac

check_mode() {
  if [[ "$MODE" == update || "$MODE" == harden ]]; then
    [[ $PANEL_INSTALLED -eq 1 || $NODE_INSTALLED -eq 1 ]] || die "nothing to $MODE: vynel is not installed here (run without --mode for the menu)"
  fi
  if [[ ( "$MODE" == node || "$MODE" == node-manual ) && $PANEL_INSTALLED -eq 1 ]]; then
    die "this server runs the panel (ports 80/443 are taken); a node needs another server — or choose all-in-one to run a node here"
  fi
  if [[ ( "$MODE" == aio || "$MODE" == panel ) && $NODE_INSTALLED -eq 1 ]]; then
    die "this server runs a node of another panel; remove it first (install.sh --mode uninstall)"
  fi
  return 0
}
check_mode

export DEBIAN_FRONTEND=noninteractive
# apt waits for a lock held by unattended-upgrades instead of failing, and gives up on a mirror
# that stops answering instead of hanging.
# apt never runs silently: every step shows one live line (what it is doing, for how long) and
# writes everything to $APT_LOG. A mirror that stops answering is cut off and retried over IPv4,
# instead of hanging the installer for half an hour.
APT_LOG=/var/log/vynel-install.log
# The form's answers survive a cancelled or failed run; removed once an install succeeds.
if install -d -m 700 /run/vynel-install 2>/dev/null; then
  STATE_FILE=/run/vynel-install/state.json
else
  STATE_DIR="$(mktemp -d "${TMPDIR:-/tmp}/vynel-install.XXXXXX")"
  chmod 700 "$STATE_DIR"
  STATE_FILE="$STATE_DIR/state.json"
fi
APT_OPTS=(-o DPkg::Lock::Timeout=600 -o Acquire::Retries=2 -o Acquire::http::Timeout=20 -o Acquire::https::Timeout=20
  -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold -o Dpkg::Use-Pty=0 -o quiet=0)
# A server without an IPv6 route: apt would try the mirrors' IPv6 addresses first and wait on each.
if command -v ip >/dev/null && [[ -z "$(ip -6 route show default 2>/dev/null)" ]]; then
  APT_OPTS+=(-o Acquire::ForceIPv4=true)
fi
export NEEDRESTART_MODE=a # Ubuntu's needrestart must not stop apt with a dialog
# Hooks that run after `apt-get update` (Ubuntu rebuilds its command-not-found index there and sits
# at "100% [Working]" for up to a minute on a small server). The installer needs none of them.
APT_CONF=/run/vynel-apt.conf
if printf '#clear APT::Update::Post-Invoke-Success;\n' >"$APT_CONF" 2>/dev/null; then
  APT_OPTS+=(-c "$APT_CONF")
fi

fmt_secs() { printf '%d:%02d' $(($1 / 60)) $(($1 % 60)); }

# run_step LABEL STALL MAX CMD...: runs CMD with its output in $APT_LOG and shows one live line:
# a spinner, the time so far and the last thing CMD said. Returns CMD's code, or 124 when it said
# nothing for STALL seconds (0 = no limit) or ran longer than MAX seconds. With STEP_SOFT=1 a
# failure is not an error yet (the caller has another way): it is shown dimmed, not in red.
run_step() {
  local label="$1" stall="$2" max="$3"; shift 3
  local from size prev=-1 changed start rc=0 line i=0 cols tty=0
  local spin=('|' '/' '-' "\\")
  [[ -t 1 ]] && tty=1
  cols="$(tput cols 2>/dev/null || echo 80)"
  printf '\n--- %s %s: %s\n' "$(date '+%F %T')" "$label" "$*" >>"$APT_LOG"
  from="$(wc -c <"$APT_LOG")"
  if [[ $tty -eq 0 ]]; then
    echo "  → $label..."
  fi
  "$@" >>"$APT_LOG" 2>&1 </dev/null &
  local pid=$!
  start=$SECONDS changed=$SECONDS
  while kill -0 "$pid" 2>/dev/null; do
    size="$(wc -c <"$APT_LOG")"
    if [[ "$size" != "$prev" ]]; then prev="$size" changed=$SECONDS; fi
    if (( (stall > 0 && SECONDS - changed >= stall) || (max > 0 && SECONDS - start >= max) )); then
      kill "$pid" 2>/dev/null; sleep 2; kill -9 "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      rc=124
      echo "--- stopped: no output for $((SECONDS - changed)) s" >>"$APT_LOG"
      break
    fi
    line="$(tail -c +"$((from + 1))" "$APT_LOG" | tr '\r' '\n' | grep -v '^[[:space:]]*$' | tail -n 1 | cut -c1-$((cols - ${#label} - 16)) || true)"
    if [[ $tty -eq 1 ]]; then
      printf '\r\033[K  %s %s %s  \033[2m%s\033[0m' "${spin[i++ % 4]}" "$label" "$(fmt_secs $((SECONDS - start)))" "$line"
    elif (( (SECONDS - start) % 3 == 2 )); then
      echo "  … $label $(fmt_secs $((SECONDS - start)))${line:+: $line}"
    fi
    sleep 1
  done
  if [[ $rc -eq 0 ]]; then wait "$pid" || rc=$?; fi
  [[ $tty -eq 1 ]] && printf '\r\033[K'
  if [[ $rc -eq 0 ]]; then
    green "  ✓ $label ($(fmt_secs $((SECONDS - start))))"
  elif [[ "${STEP_SOFT:-0}" == 1 ]]; then
    printf '  \033[2m· %s: %s\033[0m\n' "$label" "$([[ $rc -eq 124 ]] && echo "no progress" || echo "not this way")"
  else
    red "  ✗ $label: $([[ $rc -eq 124 ]] && echo "no progress, stopped" || echo "exit code $rc")"
    local tail_n=20
    [[ $tty -eq 1 ]] && tail_n=12
    tail -c +"$((from + 1))" "$APT_LOG" | tr '\r' '\n' | grep -v '^[[:space:]]*$' | tail -n "$tail_n" | sed 's/^/    /' || true
  fi
  return $rc
}

# wait_apt_idle: right after a server's first boot the system updates itself and holds apt for
# minutes. Wait for it in plain sight rather than inside a silent apt.
wait_apt_idle() {
  local start=$SECONDS who
  while true; do
    who="$(pgrep -x apt-get || pgrep -x apt || pgrep -x dpkg || pgrep -x aptitude || pgrep -f '/usr/bin/unattended-upgrade( |$)' || true)"
    who="${who%%$'\n'*}"
    [[ -n "$who" ]] || break
    if (( SECONDS - start >= 900 )); then
      [[ -t 1 ]] && printf '\r\033[K'
      red "  apt is still busy after 15 minutes ($(ps -o args= -p "$who" 2>/dev/null | cut -c1-60)); trying anyway"
      return 0
    fi
    if [[ -t 1 ]]; then
      printf '\r\033[K  … ждём, пока система закончит своё обновление пакетов %s  \033[2m%s\033[0m' \
        "$(fmt_secs $((SECONDS - start)))" "$(ps -o args= -p "$who" 2>/dev/null | cut -c1-50)"
    elif (( (SECONDS - start) % 30 == 0 )); then
      echo "  … apt is busy (automatic updates), waiting $(fmt_secs $((SECONDS - start)))"
    fi
    sleep 2
  done
  if (( SECONDS - start > 0 )); then
    [[ -t 1 ]] && printf '\r\033[K'
    green "  ✓ the system finished its own update ($(fmt_secs $((SECONDS - start))))"
  fi
}

apt_update() {
  local rc=0
  run_step "apt-get update" 60 600 apt-get "${APT_OPTS[@]}" update || rc=$?
  if [[ $rc -eq 124 && " ${APT_OPTS[*]} " != *ForceIPv4* ]]; then
    echo "  a mirror stopped answering — retrying over IPv4"
    APT_OPTS+=(-o Acquire::ForceIPv4=true)
    rc=0
    run_step "apt-get update (IPv4)" 60 600 apt-get "${APT_OPTS[@]}" update || rc=$?
  fi
  return $rc
}

# apt_install PKG...: downloads first (safe to stop when a mirror hangs), then installs (never
# stopped halfway: an interrupted dpkg breaks the system).
apt_install() {
  local rc=0
  run_step "downloading $*" 60 900 apt-get "${APT_OPTS[@]}" install -y --download-only --no-install-recommends "$@" || rc=$?
  if [[ $rc -eq 124 && " ${APT_OPTS[*]} " != *ForceIPv4* ]]; then
    APT_OPTS+=(-o Acquire::ForceIPv4=true)
    rc=0
    run_step "downloading $* (IPv4)" 60 900 apt-get "${APT_OPTS[@]}" install -y --download-only --no-install-recommends "$@" || rc=$?
  fi
  [[ $rc -eq 0 ]] || return $rc
  run_step "installing $*" 0 1800 apt-get "${APT_OPTS[@]}" install -y --no-install-recommends "$@"
}

# lists_fresh PKG...: the package lists know every PKG and are less than a day old. Fresh cloud
# images often ship without lists (nothing to install from) or with lists weeks old (the .deb
# files they name are gone from the mirror): either way `apt-get update` has to come first.
lists_fresh() {
  local p
  # Release files keep the mirror's own date; the directory and the stamp show the last update here.
  [[ -n "$(find /var/lib/apt/lists /var/lib/apt/periodic/update-success-stamp -maxdepth 0 -mmin -1440 2>/dev/null)" ]] || return 1
  for p in "$@"; do
    # Not a pipe into grep -q: with pipefail its early exit fails the pipe.
    [[ "$(apt-cache policy "$p" 2>/dev/null)" =~ Candidate:\ [^\(] ]] || return 1
  done
}

# try_packages / ensure_packages PKG...: install what is missing, after the questions (ensure_
# stops the installer when it cannot). Nothing runs when all is there. The package lists are
# refreshed first when they are missing or stale, otherwise only if installing without it fails.
try_packages() {
  local p missing=()
  for p in "$@"; do
    dpkg-query -W -f='${Status}' "$p" 2>/dev/null | grep -q "install ok installed" || missing+=("$p")
  done
  [[ ${#missing[@]} -gt 0 ]] || return 0
  info "packages: ${missing[*]}  (full log: $APT_LOG)"
  wait_apt_idle
  if [[ -n "$(dpkg --audit 2>/dev/null)" ]]; then
    run_step "finishing an interrupted dpkg" 0 900 dpkg --configure -a || true
  fi
  if lists_fresh "${missing[@]}"; then
    STEP_SOFT=1 apt_install "${missing[@]}" && return 0
    echo "  the package lists are out of date — refreshing them"
  fi
  apt_update || red "  apt-get update failed — trying to install anyway"
  apt_install "${missing[@]}" && return 0
  red "  last lines of $APT_LOG:"
  tail -n 15 "$APT_LOG" | sed 's/^/    /'
  return 1
}

ensure_packages() {
  try_packages "$@" || die "cannot install $*: see $APT_LOG"
}
# What the installation needs (the questions need nothing beyond curl, which got this script here).
BASE_PKGS=(curl unzip xz-utils ca-certificates iproute2 psmisc nftables openssl)

detect_ip() {
  [[ -n "$PUBLIC_IP" ]] && return 0
  PUBLIC_IP="$(curl -4 -fsS --max-time 10 https://api.ipify.org 2>/dev/null || true)"
  [[ -n "$PUBLIC_IP" ]] || PUBLIC_IP="$(ip -4 route get 1.1.1.1 | awk '{for (i=1;i<NF;i++) if ($i=="src") print $(i+1)}')"
  [[ -n "$PUBLIC_IP" ]] || die "cannot detect the public IP, pass --ip"
}

detect_country() {
  if [[ -z "$COUNTRY" ]]; then
    COUNTRY="$(curl -fsS --max-time 5 "https://ipinfo.io/${PUBLIC_IP}/country" 2>/dev/null | tr -d '[:space:]' || true)"
    [[ "$COUNTRY" =~ ^[A-Za-z]{2}$ ]] || COUNTRY=""
  fi
  COUNTRY="$(printf '%s' "$COUNTRY" | tr '[:lower:]' '[:upper:]')"
}

# check_dns DOMAIN[@IP]...: every domain must point at its IP (default: the public IP).
check_dns() {
  local arg d want resolved
  for arg in "$@"; do
    d="${arg%@*}" want="$PUBLIC_IP"
    [[ "$arg" == *@* ]] && want="$(public_of "${arg#*@}")"
    resolved="$(resolve "$d")"
    if [[ "$resolved" != "$want" && $WIZARD -eq 0 ]]; then
      if [[ -n "$RESTORE" ]]; then
        PENDING_DNS_DOMAINS+=("$d -> $want (сейчас ${resolved:-нет A-записи})")
        pink "  DNS: $d сейчас указывает на ${resolved:-ничего}, а не на этот сервер ($want)."
        if [[ "${BACKUP_HAS_CERTS:-0}" == 1 ]]; then
          echo "       Действующие TLS-сертификаты переносятся со старой панели — HTTPS заработает сразу после перевода A-записи."
        else
          echo "       Панель и VPN запустятся сразу; сертификат Let's Encrypt выпустится сам после перевода A-записи."
        fi
        if [[ $ASSUME_YES -eq 0 && $TUI -eq 0 ]] && have_tty; then
          ask_yes "Продолжить перенос сейчас?" y || die "отменено"
        fi
      else
        red "DNS: $d -> ${resolved:-nothing}, expected $want"
        red "     create an A record $d -> $want, otherwise the certificate cannot be issued"
        confirm "continue anyway?" || die "aborted"
      fi
    fi
  done
}

# ---- addresses (docs/INBOUNDS.md §2.7) ----

# list_ips: "IP INTERFACE" for global IPv4 addresses of real interfaces.
list_ips() {
  ip -o -4 addr show scope global 2>/dev/null | awk '{split($4, a, "/"); print a[1], $2}' |
    grep -Ev ' (docker|br-|veth|virbr|cni|flannel|cali|lxc|tun|tap|wg)' || true
}
primary_ip() { ip -4 route get 1.1.1.1 2>/dev/null | awk '{for (i=1;i<NF;i++) if ($i=="src") print $(i+1)}'; }
is_private() { [[ "$1" =~ ^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.) ]]; }
# public_of IP: what the world sees for an interface address (a private one sits behind NAT).
public_of() { if is_private "$1"; then printf '%s' "$PUBLIC_IP"; else printf '%s' "$1"; fi; }

# choose_ip VAR "question" DEFAULT: a number from the list or an address.
choose_ip() {
  local answer i
  ask answer "$2 (номер или IP)" "$3"
  if [[ "$answer" =~ ^[0-9]+$ ]] && (( answer >= 1 && answer <= ${#IPS[@]} )); then
    answer="${IPS[$((answer - 1))]%% *}"
  fi
  for i in "${IPS[@]}"; do
    if [[ "${i%% *}" == "$answer" ]]; then printf -v "$1" '%s' "$answer"; return 0; fi
  done
  die "$answer — нет такого адреса на сервере (vynel net add-ip, если его нужно добавить)"
}

# ask_ips: on a server with several addresses, which one serves the VPN and which the panel.
IPS=()
ask_ips() {
  mapfile -t IPS < <(list_ips)
  (( ${#IPS[@]} > 1 )) || return 0
  local prim n=1 i ip note
  prim="$(primary_ip)"
  echo
  echo "  На сервере несколько IP:"
  for i in "${IPS[@]}"; do
    ip="${i%% *}" note=""
    [[ "$ip" == "$prim" ]] && note+=" · основной"
    is_private "$ip" && note+=" · за NAT, снаружи $PUBLIC_IP"
    printf '    %d) %-16s %s%s\n' "$n" "$ip" "${i#* }" "$note"
    n=$((n + 1))
  done
  echo "  VPN и панель можно развести по разным IP: заблокируют один — второй продолжит работать."
  choose_ip VPN_IP "IP для VPN" "${VPN_IP:-$prim}"
  choose_ip SUB_IP "IP для подписок и веб-панели" "${SUB_IP:-$VPN_IP}"
}

# ---- security (docs/INSTALL_GUIDE.md §7) ----

SSHD_DROPIN=/etc/ssh/sshd_config.d/90-vynel.conf
ssh_value() { sshd -T 2>/dev/null | awk -v k="$1" '$1==k {print $2}' | head -1 || true; }
ssh_ports() { sshd -T 2>/dev/null | awk '$1=="port" {print $2}' | sort -un | tr '\n' ' ' | sed 's/ $//' || true; }
has_ssh_keys() {
  local f
  for f in /root/.ssh/authorized_keys /home/*/.ssh/authorized_keys; do
    [[ -s "$f" ]] && grep -qE '^(ssh-|ecdsa-|sk-)' "$f" && return 0
  done
  return 1
}

# ask_security: the wizard's questions; flags answer them without a terminal.
ask_security() {
  echo
  pink "  Защита сервера"
  echo "  Файрвол: открыты только SSH и то, что обслуживает vynel (порты он знает сам)."
  echo "  Всё остальное молчит, стелс-сканы и флуд отсекаются, сканер закрытых портов блокируется на 30 минут."
  if ask_yes "Включить файрвол?" y; then FIREWALL=on; else FIREWALL=off; fi
  if [[ "$(ssh_value passwordauthentication)" == yes ]]; then
    if has_ssh_keys; then
      ask_yes "Вход по SSH только по ключу (пароль выключить)? Ключи на сервере найдены" y && SSH_KEYS_ONLY=yes
    else
      echo "  SSH принимает пароль, а ключей на сервере нет — оставляю как есть. Добавьте ключ (ssh-copy-id) и запустите «Защитить сервер»."
    fi
  fi
  local cur
  cur="$(ssh_ports)"
  if [[ "$cur" == 22 ]] && ask_yes "Перенести SSH с 22 на случайный порт? (боты перебирают пароли на 22; старый закроется после проверки)" n; then
    SSH_PORT=random
  fi
}

# apply_firewall: turns the managed firewall on or off and waits for the rules.
FW_OK=0
apply_firewall() {
  [[ -n "$FIREWALL" ]] || return 0
  if [[ "$FIREWALL" == off ]]; then
    vynel firewall off >/dev/null 2>&1 || true
    return 0
  fi
  command -v nft >/dev/null || try_packages nftables || true
  command -v nft >/dev/null || { red "  nftables is not installed: firewall skipped"; return 0; }
  info "firewall: only SSH and what vynel serves stays open"
  vynel firewall on >/dev/null
  local i
  for i in $(seq 1 30); do
    if [[ "$(vynel firewall status 2>/dev/null | head -1)" == "firewall   on" ]]; then FW_OK=1; break; fi
    sleep 1
  done
  [[ $FW_OK -eq 1 ]] || red "  the firewall rules did not load: journalctl -u vynel -u vynel-node | grep firewall"
}

reload_ssh() {
  if systemctl is-active --quiet ssh.socket 2>/dev/null; then
    systemctl daemon-reload && systemctl restart ssh.socket
  else
    systemctl reload ssh 2>/dev/null || systemctl reload sshd 2>/dev/null || systemctl restart ssh 2>/dev/null || systemctl restart sshd
  fi
}

# write_sshd PORTS...: the drop-in with our settings; an invalid config is never left behind.
write_sshd() {
  mkdir -p /etc/ssh/sshd_config.d
  if ! grep -qiE '^[[:space:]]*Include[[:space:]]+/etc/ssh/sshd_config\.d/\*\.conf' /etc/ssh/sshd_config; then
    sed -i '1i Include /etc/ssh/sshd_config.d/*.conf' /etc/ssh/sshd_config
  fi
  local keys_only=0
  if [[ "$SSH_KEYS_ONLY" == yes ]] || grep -qs '^PasswordAuthentication no' "$SSHD_DROPIN"; then keys_only=1; fi
  {
    echo "# managed by vynel install.sh --mode harden"
    if [[ $keys_only -eq 1 ]]; then
      echo "PasswordAuthentication no"
      echo "KbdInteractiveAuthentication no"
      echo "PermitRootLogin prohibit-password"
    fi
    echo "PermitEmptyPasswords no"
    echo "MaxAuthTries 3"
    echo "LoginGraceTime 30"
    echo "MaxStartups 10:30:60"
    echo "X11Forwarding no"
    echo "AllowAgentForwarding no"
    echo "ClientAliveInterval 60"
    echo "ClientAliveCountMax 3"
    local p
    for p in "$@"; do echo "Port $p"; done
  } >"$SSHD_DROPIN.new"
  local old=""
  [[ -f "$SSHD_DROPIN" ]] && old="$(cat "$SSHD_DROPIN")"
  mv -f "$SSHD_DROPIN.new" "$SSHD_DROPIN"
  local err_file
  err_file="$(mktemp)"
  if ! sshd -t 2>"$err_file"; then
    red "  sshd rejected the settings, nothing changed: $(cat "$err_file")"
    rm -f "$err_file"
    if [[ -n "$old" ]]; then printf '%s\n' "$old" >"$SSHD_DROPIN"; else rm -f "$SSHD_DROPIN"; fi
    return 1
  fi
  rm -f "$err_file"
  reload_ssh
}

# apply_ssh: keys only and/or a new port. A new port is opened next to the old one; the old one
# closes only after you log in on the new one from another window.
SSH_NOTE=""
apply_ssh() {
  [[ "$SSH_KEYS_ONLY" == yes || -n "$SSH_PORT" ]] || return 0
  if [[ "$SSH_KEYS_ONLY" == yes ]] && ! has_ssh_keys; then
    red "  no SSH keys in authorized_keys: password login stays on (it would lock you out)"
    SSH_KEYS_ONLY=""
  fi
  local cur new keep=()
  cur="$(ssh_ports)"
  read -r -a keep <<<"$cur"
  (( ${#keep[@]} > 0 )) || keep=(22)
  if [[ -n "$SSH_PORT" ]]; then
    new="$SSH_PORT"
    [[ "$new" == random ]] && new=$(( 20000 + RANDOM % 40000 ))
    info "SSH: opening port $new next to ${cur:-22}"
    write_sshd "${keep[@]}" "$new" || return 0
    # The firewall follows sshd within 15 s.
    local i
    for i in $(seq 1 30); do
      [[ "$(vynel firewall status 2>/dev/null)" != *"firewall   on"* ]] && break
      [[ "$(vynel firewall status 2>/dev/null | awk '$1=="ssh"')" == *"$new"* ]] && break
      sleep 1
    done
    if [[ $ASSUME_YES -eq 0 || $TUI -eq 1 ]] && have_tty; then
      echo
      pink "  Проверьте вход по новому порту в ДРУГОМ окне, это окно не закрывайте:"
      echo "    ssh -p $new root@$PUBLIC_IP"
      if ask_yes "Вход по порту $new работает?" n; then
        write_sshd "$new" && SSH_NOTE="порт $new (22 закрыт)"
      else
        write_sshd "${keep[@]}" && SSH_NOTE="порт не менялся (${cur:-22}): новый не подтвердили"
        red "  Порт не сменён. Возможно, его закрывает файрвол хостера — откройте $new там и повторите."
      fi
    else
      SSH_NOTE="порты ${cur:-22} и $new; после проверки входа по $new закройте старый: install.sh --mode harden --ssh-port $new"
    fi
  else
    write_sshd "${keep[@]}" || return 0
  fi
  [[ "$SSH_KEYS_ONLY" == yes ]] && SSH_NOTE="только ключ${SSH_NOTE:+, $SSH_NOTE}"
  return 0
}

print_security_block() {
  pink "  Защита"
  local st
  st="$(vynel firewall status 2>/dev/null || true)"
  if [[ "$st" == "firewall   on"* ]]; then
    line "  файрвол" "включён"
    awk '$1=="ssh" || $1=="open" {sub(/^[ \t]*/, ""); print "    " $0}' <<<"$st"
    line "  сканеры и DDoS" "бан сканеров на 30 мин, лимиты SYN/UDP/соединений (vynel firewall status)"
  else
    line "  файрвол" "выключен (включить: install.sh --mode harden)"
  fi
  local pw ports
  pw="$(ssh_value passwordauthentication)" ports="$(ssh_ports)"
  line "  SSH" "порт ${ports:-22}, $([[ "$pw" == no ]] && echo "только по ключу" || echo "пароль разрешён")"
  [[ -n "$SSH_NOTE" ]] && line "" "$SSH_NOTE"
  return 0
}

# preflight_system: host prerequisites (systemd and free disk space for a fresh install).
preflight_system() {
  if [[ ! -d /run/systemd/system ]]; then
    die "systemd не запущен (/run/systemd/system отсутствует) — для установки vynel нужен Linux с systemd"
  fi
  if [[ $PANEL_INSTALLED -eq 0 && $NODE_INSTALLED -eq 0 ]]; then
    local check_dir=/ avail_mb=""
    [[ -d /var/lib ]] && check_dir=/var/lib
    avail_mb="$(df -Pm "$check_dir" 2>/dev/null | awk 'NR==2 {print $4}' || true)"
    if [[ "$avail_mb" =~ ^[0-9]+$ ]] && (( avail_mb < 250 )); then
      die "мало свободного места на диске ($check_dir): доступно ${avail_mb} МБ, для установки нужно минимум 250 МБ"
    fi
  fi
}

# gateway_port_spec ADDR -> prints "PORT:BIND" for a gateway listen address.
gateway_port_spec() {
  local addr="${1:-:9443}" port bind="any"
  port="${addr##*:}"
  [[ "$port" =~ ^[0-9]+$ ]] || port=9443
  case "$addr" in
    127.*:*|localhost:*) bind="loopback" ;;
    '[::1]:'*) bind="loopback6" ;;
  esac
  printf '%s:%s\n' "$port" "$bind"
}

gateway_port() {
  local spec
  spec="$(gateway_port_spec "$1")"
  printf '%s\n' "${spec%%:*}"
}

ask_gateway() {
  [[ $GATEWAY_SET -eq 0 ]] || return 0
  local spec port default=n
  spec="$(gateway_port_spec "$GATEWAY_LISTEN")"
  port="${spec%%:*}"
  if [[ "$spec" == *:any ]]; then default=y; fi
  if ask_yes "Подключать к этой панели другие серверы (ноды) в будущем? Откроет порт $port" "$default"; then
    if [[ "$default" == n ]]; then GATEWAY_LISTEN=":$port"; fi
  elif [[ "$default" == y ]]; then
    GATEWAY_LISTEN="127.0.0.1:$port"
  fi
}

# mode_ports MODE [GATEWAY_LISTEN] -> prints "PORT[/udp]:BIND:ROLE" lines required by MODE.
mode_ports() {
  local mode="$1" gw="${2:-:9443}" gw_spec gw_port gw_bind
  gw_spec="$(gateway_port_spec "$gw")"
  gw_port="${gw_spec%%:*}"
  gw_bind="${gw_spec#*:}"
  case "$mode" in
    aio)
      printf '%s\n' \
        "80:any:HTTP и сертификаты Let's Encrypt" \
        "443:any:VPN и HTTPS" \
        "8443:loopback:локальный nginx (self-steal / заглушка)" \
        "2096:loopback:сервер подписок" \
        "2097:loopback:веб-панель" \
        "${gw_port}:${gw_bind}:шлюз подключения нод" \
        "10085:loopback:Xray API" \
        "443/udp:any:Hysteria2"
      ;;
    panel)
      printf '%s\n' \
        "80:any:HTTP и сертификаты Let's Encrypt" \
        "443:any:HTTPS панели и подписок" \
        "2096:loopback:сервер подписок" \
        "2097:loopback:веб-панель" \
        "${gw_port}:${gw_bind}:шлюз подключения нод"
      ;;
    node)
      printf '%s\n' \
        "80:any:HTTP и сертификаты Let's Encrypt" \
        "443:any:VPN и HTTPS" \
        "8443:loopback:локальный nginx (self-steal / заглушка)" \
        "10085:loopback:Xray API" \
        "443/udp:any:Hysteria2"
      ;;
    restore)
      printf '%s\n' \
        "80:any:HTTP и сертификаты Let's Encrypt" \
        "443:any:VPN и HTTPS" \
        "2096:loopback:сервер подписок" \
        "2097:loopback:веб-панель" \
        "${gw_port}:${gw_bind}:шлюз подключения нод"
      ;;
  esac
}

# check_busy_ports MODE [GATEWAY_LISTEN]: reports every busy required port with its owner process.
check_busy_ports() {
  local mode="$1" gw="${2:-:9443}" ss_tcp ss_udp="" ss_out specs report=""
  specs="$(mode_ports "$mode" "$gw")"
  [[ -n "$specs" ]] || return 0
  ss_tcp="$(ss -Hltnp 2>/dev/null || true)"
  # An existing installation can still have Xray listening on UDP.
  if [[ $PANEL_WITH_NODE -eq 0 && $NODE_INSTALLED -eq 0 && "$specs" == *'/udp:'* ]]; then
    ss_udp="$(ss -Hlunp 2>/dev/null || true)"
  fi

  local spec port proto bind role matches label details
  local -a web_svcs=()
  local other_pid="" busy_tcp=0 busy_udp=0
  while IFS= read -r spec; do
    [[ -n "$spec" ]] || continue
    port="${spec%%:*}"
    proto=tcp
    ss_out="$ss_tcp"
    if [[ "$port" == */udp ]]; then
      [[ -n "$ss_udp" ]] || continue
      port="${port%/udp}"
      proto=udp
      ss_out="$ss_udp"
    fi
    bind="${spec#*:}"; bind="${bind%%:*}"
    role="${spec#*:*:}"
    matches="$(awk -v port="$port" -v bind="$bind" '
      {
        addr = $4
        i = match(addr, /:[0-9]+$/)
        if (i == 0) next
        if (substr(addr, i + 1) != port) next
        host = substr(addr, 1, i - 1)
        sub(/%[^]]*/, "", host)
        gsub(/^\[|\]$/, "", host)
        if (bind == "loopback" && host != "127.0.0.1" && host != "0.0.0.0" && host != "*" && host != "::" && host != "::ffff:0.0.0.0" && host != "::ffff:127.0.0.1") next
        if (bind == "loopback6" && host != "::1" && host != "::" && host != "*") next
        print $0
      }
    ' <<<"$ss_out")"
    [[ -n "$matches" ]] || continue

    label="$port"
    [[ "$bind" == loopback ]] && label="127.0.0.1:$port"
    [[ "$bind" == loopback6 ]] && label="[::1]:$port"
    if [[ "$proto" == udp ]]; then busy_udp=1; else busy_tcp=1; fi
    details="$(awk '
      {
        addr = $4
        rest = ""
        for (k = 6; k <= NF; k++) rest = rest (k > 6 ? " " : "") $k
        found = 0
        while (match(rest, /"[^"]+",pid=[0-9]+/)) {
          tok = substr(rest, RSTART, RLENGTH)
          rest = substr(rest, RSTART + RLENGTH)
          split(tok, a, "\"")
          proc = a[2]
          pid = tok
          sub(/.*pid=/, "", pid)
          key = proc ":" pid
          if (!(key in seen)) {
            seen[key] = 1
            out = out (out != "" ? ", " : "") proc " (pid " pid ", " addr ")"
          }
          found = 1
        }
        if (!found && !(addr in bare)) {
          bare[addr] = 1
          out = out (out != "" ? ", " : "") addr
        }
      }
      END { print out }
    ' <<<"$matches")"
    report+="  • ${label}/${proto} (${role}) — ${details}"$'\n'

    local proc pid svc
    while IFS=: read -r proc pid; do
      [[ -n "$proc" ]] || continue
      svc=""
      case "$proc" in
        nginx) svc=nginx ;;
        apache2|httpd) svc=apache2 ;;
        caddy) svc=caddy ;;
        haproxy) svc=haproxy ;;
      esac
      if [[ -n "$svc" ]]; then
        [[ " ${web_svcs[*]:-} " == *" $svc "* ]] || web_svcs+=("$svc")
      elif [[ -n "$pid" && -z "$other_pid" ]]; then
        other_pid="$pid"
      fi
    done < <(awk '
      {
        rest = ""
        for (k = 6; k <= NF; k++) rest = rest (k > 6 ? " " : "") $k
        while (match(rest, /"[^"]+",pid=[0-9]+/)) {
          tok = substr(rest, RSTART, RLENGTH)
          rest = substr(rest, RSTART + RLENGTH)
          split(tok, a, "\"")
          pid = tok
          sub(/.*pid=/, "", pid)
          print a[2] ":" pid
        }
      }
    ' <<<"$matches")
  done <<<"$specs"

  [[ -n "$report" ]] || return 0
  red "Нужные для установки порты уже заняты:"
  printf '%s' "$report"
  if [[ ${#web_svcs[@]} -gt 0 ]]; then
    echo "  Остановить веб-сервер: systemctl disable --now ${web_svcs[*]}"
  fi
  if [[ -n "$other_pid" ]]; then
    echo "  Посмотреть процесс:    ps -fp $other_pid && systemctl status $other_pid"
  elif [[ ${#web_svcs[@]} -eq 0 ]]; then
    if [[ $busy_tcp -eq 1 ]]; then echo "  Посмотреть процессы:   ss -Hltnp"; fi
    if [[ $busy_udp -eq 1 ]]; then echo "  Посмотреть процессы:   ss -Hlunp"; fi
  fi
  return 1
}

# Required ports must be free (our own services are stopped first when updating/reconfiguring).
check_ports() {
  preflight_system
  [[ "$MODE" == node-manual ]] && return 0
  if [[ "$MODE" == node ]]; then
    if [[ $NODE_INSTALLED -eq 1 ]]; then systemctl stop vynel-node; fi
  else
    systemctl stop vynel 2>/dev/null || true
  fi
  command -v ss >/dev/null 2>&1 || return 0
  check_busy_ports "$MODE" "$GATEWAY_LISTEN" || die "освободите занятые порты и запустите установщик заново"
}

# preflight_ports: stop early on a fresh server before questions or apt-get when prerequisites
# fail or default ports are already held by another process.
preflight_ports() {
  preflight_system
  [[ "$MODE" == node-manual ]] && return 0
  [[ $PANEL_INSTALLED -eq 1 || $NODE_INSTALLED -eq 1 ]] && return 0
  command -v ss >/dev/null 2>&1 || return 0
  check_busy_ports "$MODE" "$GATEWAY_LISTEN" || die "освободите занятые порты и запустите установщик заново"
}

# ---- binaries ----
# vynel: a prebuilt binary from a GitHub release. Two channels:
#   stable  the latest published release (.github/workflows/release.yml): the default, and the
#           only one that moves when a release is published on purpose;
#   dev     the pre-release CI builds of a branch on every push (.github/workflows/edge.yml), for
#           trying a commit on your own server before it is released.
# Building from source is the fallback only: on a 1 vCPU / 1 GB VPS it takes 10–20 minutes.
edge_tag() {
  if [[ "$1" != *[-/]* ]]; then printf 'edge-%s\n' "$1"; return; fi
  local slug="${1//\//-}" hash
  hash="$(printf '%s' "$1" | sha256sum)"
  printf 'edge--%.72s-%.16s\n' "$slug" "$hash"
}

# release_dir RELEASE: where the files of a release are downloaded from.
release_dir() {
  if [[ "$1" == latest ]]; then echo "https://github.com/vyto4ka/vynel/releases/latest/download"
  else echo "https://github.com/vyto4ka/vynel/releases/download/$1"; fi
}
configure_release() {
  case "$CHANNEL" in
    ""|stable|dev) ;;
    *) die "unknown channel '$CHANNEL' (stable or dev)" ;;
  esac
  [[ "$REF" =~ ^[A-Za-z0-9._/-]{1,100}$ ]] || die "bad branch name '$REF'"
  if [[ -n "${VYNEL_RELEASE:-}" ]]; then
    RELEASE="$VYNEL_RELEASE"
  elif [[ "$CHANNEL" == dev || ( -z "$CHANNEL" && $REF_SET -eq 1 ) ]]; then
    RELEASE="$(edge_tag "$REF")"
  elif [[ "$CHANNEL" == stable ]]; then
    RELEASE=latest
  else
    RELEASE="${BUILT_RELEASE:-latest}"
  fi
  [[ "$RELEASE" =~ ^[A-Za-z0-9._+-]{1,110}$ ]] || die "bad release name '$RELEASE'"
  if [[ "$RELEASE" == "${SAVED_RELEASE:-}" && ! -v VYNEL_RELEASE_URL && -n "${SAVED_RELEASE_URL:-}" ]]; then
    VYNEL_RELEASE_URL="$SAVED_RELEASE_URL"
  fi
  RELEASE_URL="${VYNEL_RELEASE_URL:-$(release_dir "$RELEASE")}"
}

load_update_source() {
  local key value old_ref="" old_release="" old_url="" old_proxy=""
  [[ -f "$INSTALL_ENV" ]] || return 0
  while IFS='=' read -r key value || [[ -n "$key$value" ]]; do
    value="${value%$'\r'}"
    value="${value#\"}"; value="${value%\"}"
    value="${value#\'}"; value="${value%\'}"
    case "$key" in
      VYNEL_REF) [[ "$value" =~ ^[A-Za-z0-9._/-]{1,100}$ ]] && old_ref="$value" ;;
      VYNEL_RELEASE) [[ "$value" =~ ^[A-Za-z0-9._+-]{1,110}$ ]] && old_release="$value" ;;
      VYNEL_RELEASE_URL) [[ "$value" =~ $PROXY_URL_RE ]] && old_url="$value" ;;
      VYNEL_GH_PROXY) [[ "$value" =~ $PROXY_URL_RE ]] && old_proxy="$value" ;;
    esac
  done <"$INSTALL_ENV"
  if [[ $REF_SET -eq 0 && -n "$old_ref" ]]; then REF="$old_ref"; fi
  if [[ $PROXY_SET -eq 0 && -n "$old_proxy" ]]; then GH_PROXY="${old_proxy%/}/"; fi
  if [[ -n "$old_ref" && ( -z "$old_release" || "$old_release" == "edge-${old_ref//\//-}" ) ]]; then
    old_release="$(edge_tag "$old_ref")"
  fi
  SAVED_RELEASE="$old_release" SAVED_RELEASE_URL="$old_url"
  if [[ $REF_SET -eq 0 && -z "$CHANNEL" && ! -v VYNEL_RELEASE ]]; then
    VYNEL_RELEASE="$old_release"
  fi
}

[[ "$MODE" == update ]] || configure_release
TEMP_SWAP=0
# Releases are signed (Ed25519, SHA256SUMS.signed): stable releases with RELEASE_PUBKEY and dev
# builds (edge-*) with EDGE_PUBKEY, so switching between stable and dev or across branches works
# seamlessly while keeping the stable signing key isolated to release.yml.
RELEASE_PUBKEY="${VYNEL_RELEASE_PUBKEY:-MCowBQYDK2VwAyEAsAWzgGeydtQfKeLRU9hIjt8FoDz8GzJlfycb4gvj8vo=}"
EDGE_PUBKEY="${VYNEL_EDGE_PUBKEY:-MCowBQYDK2VwAyEA+WlQ1hzk7fl1nISTaGOx2zWcBaaSu4AGpuOIPpKv6Qs=}"
active_pubkey() {
  if [[ "$RELEASE" == edge-* ]]; then
    printf '%s' "$EDGE_PUBKEY"
  else
    printf '%s' "$RELEASE_PUBKEY"
  fi
}

go_archive_sha256() {
  curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 30 'https://go.dev/dl/?mode=json&include=all' |
    jq -er --arg file "$1" '.[] | .files[] | select(.filename == $file) | .sha256'
}

ensure_go() {
  export PATH="/usr/local/go/bin:$PATH"
  export GOTOOLCHAIN=auto GOFLAGS=-mod=mod
  if command -v go >/dev/null; then
    local v
    if v="$(go env GOVERSION 2>/dev/null)" && [[ "$v" == go* ]] &&
       [[ "$(printf '%s\n1.21\n' "${v#go}" | sort -V | head -1)" == "1.21" ]]; then
      return 0
    fi
  fi
  local gov tarball tgz want got
  gov="$(curl -fsSL --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 30 'https://go.dev/VERSION?m=text' | head -1)"
  [[ -n "$gov" ]] || die "cannot reach go.dev to install Go"
  [[ "$gov" =~ ^go[0-9]+\.[0-9]+(\.[0-9]+)?$ ]] || die "unexpected Go version from go.dev: $gov"
  tarball="${gov}.linux-${GOARCH}.tar.gz"
  command -v jq >/dev/null || ensure_packages jq
  info "installing $gov"
  tgz="$(mktemp)"
  if ! fetch "https://go.dev/dl/${tarball}" "$tgz" "Go"; then
    rm -f "$tgz"
    die "cannot download Go"
  fi
  want="$(go_archive_sha256 "$tarball" || true)"
  if [[ ! "$want" =~ ^[0-9a-fA-F]{64}$ ]]; then
    if [[ "$ALLOW_UNSIGNED" == "1" ]]; then
      red "  Go: cannot fetch valid SHA-256 checksum for $tarball — proceeding because --allow-unsigned-updates is set"
    else
      rm -f "$tgz"
      die "Go: cannot fetch valid SHA-256 checksum for $tarball (pass --allow-unsigned-updates to bypass)"
    fi
  else
    got="$(sha256sum "$tgz" | awk '{print $1}')"
    if [[ "$got" != "${want,,}" ]]; then
      rm -f "$tgz"
      die "Go: archive checksum mismatch (changed on the way?)"
    fi
  fi
  rm -rf /usr/local/go
  tar -C /usr/local -xzf "$tgz"
  rm -f "$tgz"
}

# The Go compiler needs ~1.5 GB for this project; small VPSes get a temporary swap file.
ensure_memory() {
  local mem swap
  mem="$(awk '/MemTotal/ {print int($2/1024)}' /proc/meminfo)"
  swap="$(awk '/SwapTotal/ {print int($2/1024)}' /proc/meminfo)"
  if (( mem + swap < 2000 )) && [[ ! -e /swapfile-vynel ]]; then
    info "only ${mem} MB RAM: adding a 2 GB swap file for the build"
    fallocate -l 2G /swapfile-vynel 2>/dev/null || dd if=/dev/zero of=/swapfile-vynel bs=1M count=2048 status=none
    TEMP_SWAP=1
    chmod 600 /swapfile-vynel
    mkswap /swapfile-vynel >/dev/null
    swapon /swapfile-vynel
    TEMP_SWAP=2
  fi
}

# with_progress "message" command...: prints a dot every 10 seconds so a long step does not look hung.
with_progress() {
  local msg="$1"; shift
  local build_log
  build_log="$(mktemp)"
  printf '\033[36m==>\033[0m %s ' "$msg"
  ( while true; do sleep 10; printf '.'; done ) &
  local dots=$! rc=0
  "$@" >"$build_log" 2>&1 || rc=$?
  kill "$dots" 2>/dev/null; wait "$dots" 2>/dev/null || true
  if [[ $rc -eq 0 ]]; then echo " ok"; else echo " failed"; tail -20 "$build_log"; fi
  rm -f "$build_log"
  return $rc
}

# ---- downloads ----

# gh URL: a github.com URL through the optional mirror (--gh-proxy).
gh() { printf '%s%s' "$GH_PROXY" "$1"; }

# fetch URL FILE [LABEL]: download with a visible progress bar. It never hangs: the connection
# must open within 20 s and a transfer slower than 2 KB/s for 30 s is aborted, with 2 retries.
# A slow but moving download is allowed to finish. Without a terminal (`vynel update`, the panel's
# update log) the size so far is printed every 10 s instead of the bar. Returns curl's code
# (22 = HTTP error).
STALL_SECS="${VYNEL_STALL_SECS:-30}"
fetch() {
  local url="$1" out="$2" label="${3:-}" progress=(-sS) watch="" rc=0
  [[ -t 1 && -n "$label" ]] && progress=(--progress-bar)
  if [[ -n "$label" ]]; then
    echo "  $label: $url"
    if [[ ! -t 1 ]]; then
      ( while sleep 3; do
          [[ -f "$out" ]] && echo "  … $label: $(stat -c %s "$out" 2>/dev/null | awk '{printf "%.1f", $1 / 1048576}') MB"
        done ) &
      watch=$!
    fi
  fi
  curl -fL --proto '=https' --proto-redir '=https' "${progress[@]}" --connect-timeout 20 --speed-limit 2048 --speed-time "$STALL_SECS" \
    --retry 2 --retry-delay 3 --retry-connrefused -o "$out" "$url" || rc=$?
  if [[ -n "$watch" ]]; then
    kill "$watch" 2>/dev/null || true
    wait "$watch" 2>/dev/null || true
  fi
  if [[ $rc -eq 0 && ! -t 1 && -n "$label" && -f "$out" ]]; then
    echo "  ✓ $label ($(stat -c %s "$out" 2>/dev/null | awk '{if ($1 >= 1048576) printf "%.1f MB", $1 / 1048576; else printf "%.1f KB", $1 / 1024}'))"
  fi
  return $rc
}

# gh_latest OWNER/REPO [ASSET]: the latest release tag, or nothing. Tried in order: the
# redirect of releases/latest/download/ASSET, the redirect of /releases/latest (neither has the
# API's 60 requests/hour limit, both work through --gh-proxy), then the API.
gh_latest() {
  local loc tag=""
  if [[ -n "${2:-}" ]]; then
    loc="$(curl -sS --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 30 -o /dev/null -w '%{redirect_url}' "$(gh "https://github.com/$1/releases/latest/download/$2")" 2>/dev/null || true)"
    [[ "$loc" == */releases/download/*/* ]] && tag="${loc#*/releases/download/}" && tag="${tag%%/*}"
  fi
  if [[ -z "$tag" ]]; then
    loc="$(curl -sS --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 30 -o /dev/null -w '%{redirect_url}' "$(gh "https://github.com/$1/releases/latest")" 2>/dev/null || true)"
    [[ "$loc" == */tag/* ]] && tag="${loc##*/tag/}"
  fi
  if [[ -z "$tag" ]]; then
    tag="$(curl -fsS --proto '=https' --proto-redir '=https' --connect-timeout 15 --max-time 30 "https://api.github.com/repos/$1/releases/latest" 2>/dev/null | grep -o '"tag_name": *"[^"]*"' | cut -d'"' -f4 || true)"
  fi
  printf '%s' "$tag"
}

# install_release_binary: 0 = installed, 2 = already this version, 1 = not available (yet),
# 3 = network trouble (timeout, reset: GitHub is slow or blocked from here).
# release_sums DIR: the release's SHA256SUMS into DIR (signature checked with the channel's key).
# 0 = ok, 1 = no release (yet), 3 = network trouble.
release_sums() {
  local rc=0 pubkey
  pubkey="$(active_pubkey)"
  if [[ -n "$pubkey" ]]; then
    fetch "$(gh "$RELEASE_URL/SHA256SUMS.signed")" "$1/SHA256SUMS.signed" "SHA256SUMS.signed" || rc=$?
    if [[ $rc -eq 0 ]]; then
      verify_signed "$1/SHA256SUMS.signed" "$1/SHA256SUMS" "$pubkey" || die "the release signature does not match: the download was changed on the way (proxy?). Nothing installed"
      [[ ! -t 1 ]] && echo "  ✓ подпись SHA256SUMS проверена"
    fi
  elif [[ "$ALLOW_UNSIGNED" == "1" ]]; then
    fetch "$(gh "$RELEASE_URL/SHA256SUMS")" "$1/SHA256SUMS" "SHA256SUMS" || rc=$?
  else
    die "releases are not signed (no public key configured); pass --allow-unsigned-updates or configure a release public key"
  fi
  [[ $rc -eq 0 ]] && return 0
  [[ $rc -eq 22 ]] && return 1
  return 3
}

# release_binary DIR: downloads vynel for this machine into DIR/vynel and checks it -> 0/1/3.
# A release that has it gives the binary xz-compressed: about a quarter of the size, which matters
# where GitHub is slow. Its checksum is checked before unpacking, the binary's after.
release_binary() {
  local want packed rc=0
  want="$(awk -v f="vynel-linux-$GOARCH" '$2 == f {print $1}' "$1/SHA256SUMS")"
  [[ -n "$want" ]] || return 1
  if [[ -n "$SETUP_BIN" && "$(sha256sum "$SETUP_BIN" 2>/dev/null | awk '{print $1}')" == "$want" ]]; then
    cp -f "$SETUP_BIN" "$1/vynel" || die "cannot copy the verified setup binary"
    return 0
  fi
  packed="$(awk -v f="vynel-linux-$GOARCH.xz" '$2 == f {print $1}' "$1/SHA256SUMS")"
  if [[ -n "$packed" ]] && command -v xz >/dev/null; then
    fetch "$(gh "$RELEASE_URL/vynel-linux-$GOARCH.xz")" "$1/vynel.xz" "vynel" || rc=$?
    if [[ $rc -eq 0 ]]; then
      [[ ! -t 1 ]] && echo "  → проверка SHA-256 и распаковка vynel.xz..."
      if [[ "$(sha256sum "$1/vynel.xz" | awk '{print $1}')" != "$packed" ]] || ! xz -dc "$1/vynel.xz" >"$1/vynel"; then
        echo "  checksum does not match yet (the release is being updated)"
        return 1
      fi
      rm -f "$1/vynel.xz"
    fi
  else
    fetch "$(gh "$RELEASE_URL/vynel-linux-$GOARCH")" "$1/vynel" "vynel" || rc=$?
  fi
  if [[ $rc -ne 0 ]]; then
    [[ $rc -eq 22 ]] && return 1
    return 3
  fi
  if [[ "$(sha256sum "$1/vynel" | awk '{print $1}')" != "$want" ]]; then
    # CI replaces the release file by file: a binary and checksums from different builds.
    echo "  checksum does not match yet (the release is being updated)"
    return 1
  fi
  chmod 755 "$1/vynel"
}

# Stage both files on the destination filesystem. A failed copy must leave the running
# binary and its previous backup intact, including when a caller is checking our exit status.
install_vynel_binary() (
  local src="$1" dst="$2" stage
  stage="$(mktemp -d -- "$(dirname "$dst")/.vynel-install.XXXXXX")" || return 1
  trap 'rm -rf -- "$stage"' EXIT
  install -m 755 -- "$src" "$stage/vynel" || return 1
  if [[ -x "$dst" ]]; then
    cp -p -- "$dst" "$stage/previous" && mv -fT -- "$stage/previous" "$dst.prev" || return 1
  fi
  mv -fT -- "$stage/vynel" "$dst"
)

install_release_binary() {
  local tmp want have rc=0
  tmp="$(mktemp -d)"
  release_sums "$tmp" || rc=$?
  if [[ $rc -ne 0 ]]; then
    rm -rf "$tmp"
    return $rc
  fi
  want="$(awk -v f="vynel-linux-$GOARCH" '$2 == f {print $1}' "$tmp/SHA256SUMS")"
  [[ -n "$want" ]] || { rm -rf "$tmp"; return 1; }
  have="$(sha256sum "$VYNEL_BIN" 2>/dev/null | awk '{print $1}' || true)"
  if [[ "$have" == "$want" ]]; then
    rm -rf "$tmp"
    return 2
  fi
  release_binary "$tmp" || rc=$?
  if [[ $rc -ne 0 ]]; then
    rm -rf "$tmp"
    return $rc
  fi
  [[ ! -t 1 ]] && echo "  → установка нового бинарника $VYNEL_BIN..."
  if ! install_vynel_binary "$tmp/vynel" "$VYNEL_TARGET"; then
    rm -rf "$tmp"
    die "could not install the verified vynel binary"
  fi
  rm -rf "$tmp"
  return 0
}

# verify_signed SIGNED OUT [PUBKEY]: checks "# ed25519 SIG" (the last line) over the lines above it and
# writes them to OUT.
verify_signed() {
  local dir sig pubkey="${3:-$RELEASE_PUBKEY}"
  command -v openssl >/dev/null || ensure_packages openssl
  dir="$(dirname "$2")"
  sig="$(tail -n 1 "$1")"
  [[ "$sig" == "# ed25519 "* ]] || return 1
  head -n -1 "$1" >"$2"
  printf '%s' "${sig#\# ed25519 }" | base64 -d >"$dir/sums.sig" 2>/dev/null || return 1
  printf -- '-----BEGIN PUBLIC KEY-----\n%s\n-----END PUBLIC KEY-----\n' "$pubkey" >"$dir/release.pub"
  openssl pkeyutl -verify -pubin -inkey "$dir/release.pub" -rawin -in "$2" -sigfile "$dir/sums.sig" >/dev/null 2>&1
}

build_from_source() {
  ensure_packages git
  ensure_go
  ensure_memory
  info "fetching source ($REF)"
  if [[ -d "$SRC/.git" ]]; then
    timeout 600 git -C "$SRC" fetch -q --depth 1 origin "$REF"
    git -C "$SRC" reset -q --hard FETCH_HEAD
  else
    rm -rf "$SRC"
    timeout 600 git clone -q --depth 1 -b "$REF" "$REPO" "$SRC"
  fi
  local commit
  commit="$(git -C "$SRC" rev-parse --short HEAD)"
  with_progress "building vynel $commit from source (10–20 minutes on a small VPS)" \
    bash -c "cd '$SRC' && CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -X github.com/vyto4ka/vynel/internal/buildinfo.Version=$commit -X github.com/vyto4ka/vynel/internal/buildinfo.Commit=$commit' -o bin/vynel ./cmd/vynel"
  install_vynel_binary "$SRC/bin/vynel" "$VYNEL_TARGET" || die "could not install the compiled vynel binary"
  red "  note: a source build has no web UI inside (it is built in CI); the panel will say so. Use the release when it is available."
}

# save_install_env: where this server takes its updates from. `vynel update` (and the panel's
# «Обновить») runs this script again with the same branch, release and GitHub mirror.
save_install_env() {
  local dir tmp
  dir="$(dirname "$INSTALL_ENV")"
  mkdir -p "$dir"
  tmp="$(mktemp -- "$dir/.install.env.XXXXXX")"
  {
    echo "# written by scripts/install.sh; read by \`vynel update\`"
    printf 'VYNEL_REF=%s\n' "$REF"
    printf 'VYNEL_RELEASE=%s\n' "$RELEASE"
    [[ -n "${VYNEL_RELEASE_URL:-}" ]] && printf 'VYNEL_RELEASE_URL=%s\n' "$VYNEL_RELEASE_URL"
    [[ -n "$GH_PROXY" ]] && printf 'VYNEL_GH_PROXY=%s\n' "$GH_PROXY"
    true
  } >"$tmp" && chmod 644 "$tmp" && mv -fT -- "$tmp" "$INSTALL_ENV" || { rm -f -- "$tmp"; return 1; }
}

# install_vynel: VYNEL_CHANGED=1 when a new binary was put in place.
VYNEL_BIN=/usr/local/bin/vynel VYNEL_TARGET=/usr/local/bin/vynel
VYNEL_CHANGED=0
install_vynel() {
  if [[ -n "$LOCAL_BIN" ]]; then
    [[ -f "$LOCAL_BIN" ]] || die "--binary: no such file: $LOCAL_BIN"
    local ver
    ver="$(chmod 755 "$LOCAL_BIN" 2>/dev/null; "$LOCAL_BIN" version 2>/dev/null)" || die "--binary: $LOCAL_BIN does not run here (wrong architecture?)"
    info "vynel: installing the binary you gave ($ver); the next \`vynel update\` returns this server to its channel"
    install_vynel_binary "$LOCAL_BIN" "$VYNEL_TARGET" || die "could not install $LOCAL_BIN"
    VYNEL_CHANGED=1
    green "  ready: $("$VYNEL_TARGET" version)"
    return 0
  fi
  info "vynel: checking the release $RELEASE"
  # Right after a push CI rebuilds the release (2–3 minutes): wait for it instead of compiling.
  local attempt rc tries="${VYNEL_RELEASE_TRIES:-10}" netfail=0
  for ((attempt = 1; attempt <= tries; attempt++)); do
    rc=0
    install_release_binary || rc=$?
    case $rc in
      0) VYNEL_CHANGED=1; green "  ready: $("$VYNEL_TARGET" version)"; return 0 ;;
      2) green "  already the latest: $("$VYNEL_BIN" version)"; return 0 ;;
      3) netfail=$((netfail + 1))
         if [[ $netfail -ge 2 ]]; then
           red "  GitHub does not answer from this server (timeouts)."
           break
         fi ;;
    esac
    if [[ $attempt -lt $tries ]]; then
      if [[ $rc -eq 3 ]]; then echo "  GitHub is slow or unreachable, retrying in 20 s"
      else echo "  release not available yet (CI rebuilds it after a push), retrying in 20 s ($attempt/$((tries - 1)))"; fi
      sleep 20
    fi
  done
  if [[ -x "$VYNEL_BIN" && $FROM_SOURCE -eq 0 ]]; then
    red "  cannot download the release: nothing changed, vynel keeps running."
    red "  Check https://github.com/vyto4ka/vynel/releases and run the update again;"
    red "  if GitHub is slow from this server, add --gh-proxy https://ghfast.top/"
    return 1
  fi
  if [[ $FROM_SOURCE -eq 0 && $ASSUME_YES -eq 0 ]] && have_tty; then
    ask_yes "Собрать vynel из исходников? Это 10–20 минут на маленьком сервере" n || die "отменено: запустите позже или с --gh-proxy"
  fi
  build_from_source
  VYNEL_CHANGED=1
}

# install_xray [force]: latest Xray release; skipped when it is already installed. An update keeps
# the old one if the download fails.
# xray_digest_ok URL FILE: FILE against Xray's own URL.dgst (SHA2-256). The digest is taken
# straight from GitHub when it answers, so a mirror (--gh-proxy) cannot swap both the archive and
# its checksum; through the mirror otherwise. Fail-closed unless --allow-unsigned-updates is set.
xray_digest_ok() {
  local d want got
  d="$(mktemp)"
  if ! curl -fsSL --proto '=https' --proto-redir '=https' --max-time 20 "$1.dgst" -o "$d" 2>/dev/null &&
     ! curl -fsSL --proto '=https' --proto-redir '=https' --max-time 20 "$(gh "$1.dgst")" -o "$d" 2>/dev/null; then
    rm -f "$d"
    if [[ "$ALLOW_UNSIGNED" == "1" ]]; then
      red "  Xray: no checksum file (.dgst) — proceeding because --allow-unsigned-updates is set"
      return 0
    fi
    red "  Xray: no checksum file (.dgst) — refusing unverified download (pass --allow-unsigned-updates to bypass)"
    return 1
  fi
  want="$(awk '$1 == "SHA2-256=" {print $2; exit}' "$d")"
  rm -f "$d"
  if [[ ! "$want" =~ ^[0-9a-fA-F]{64}$ ]]; then
    if [[ "$ALLOW_UNSIGNED" == "1" ]]; then
      red "  Xray: the checksum file has no valid SHA2-256 — proceeding because --allow-unsigned-updates is set"
      return 0
    fi
    red "  Xray: the checksum file has no valid SHA2-256 — refusing unverified download (pass --allow-unsigned-updates to bypass)"
    return 1
  fi
  got="$(sha256sum "$2" | awk '{print $1}')"
  if [[ "$got" != "${want,,}" ]]; then
    red "  Xray: the download does not match its checksum (changed on the way?)"
    return 1
  fi
}

XRAY_DIR=/usr/local/share/xray XRAY_LINK=/usr/local/bin/xray
install_xray() {
  if [[ -x "$XRAY_DIR/xray" && "${1:-}" != force ]]; then
    ln -sf "$XRAY_DIR/xray" "$XRAY_LINK"
    return 0
  fi
  info "Xray: checking the latest release"
  local asset tmp latest have
  case "$GOARCH" in amd64) asset=Xray-linux-64.zip ;; arm64) asset=Xray-linux-arm64-v8a.zip ;; esac
  latest="$(gh_latest XTLS/Xray-core "$asset")"
  have="$("$XRAY_DIR/xray" version 2>/dev/null | awk 'NR==1 {print "v"$2}' || true)"
  if [[ -n "$latest" && "$latest" == "$have" ]]; then
    ln -sf "$XRAY_DIR/xray" "$XRAY_LINK"
    green "  already the latest: Xray ${have#v}"
    return 0
  fi
  tmp="$(mktemp)"
  local url="https://github.com/XTLS/Xray-core/releases/latest/download/$asset"
  [[ -n "$latest" ]] && url="https://github.com/XTLS/Xray-core/releases/download/$latest/$asset"
  if fetch "$(gh "$url")" "$tmp" "Xray ${latest:-latest}" && unzip -tq "$tmp" >/dev/null 2>&1 && xray_digest_ok "$url" "$tmp"; then
    # Unpack aside and swap files: writing over a running xray fails with "Text file busy".
    local dir
    dir="$(mktemp -d)"
    unzip -o -q "$tmp" -d "$dir"
    mkdir -p "$XRAY_DIR"
    local f
    for f in "$dir"/*; do install -m "$([[ "$(basename "$f")" == xray ]] && echo 755 || echo 644)" "$f" "$XRAY_DIR/"; done
    rm -rf "$dir"
  elif [[ -x "$XRAY_DIR/xray" ]]; then
    red "  Xray download failed, keeping the installed one"
  else
    rm -f "$tmp"
    die "cannot download Xray (slow GitHub? try --gh-proxy https://ghfast.top/)"
  fi
  rm -f "$tmp"
  ln -sf "$XRAY_DIR/xray" "$XRAY_LINK"
  green "  $("$XRAY_LINK" version 2>/dev/null | head -1)"
}

# disable_sctp_autoload: blocks unprivileged autoloading of the kernel sctp module (used in
# NGINX2Root worker sandbox/privilege-escalation chains) when SCTP is not already loaded.
disable_sctp_autoload() {
  if ! awk 'NR>1 {print $1}' /proc/modules 2>/dev/null | grep -qx sctp; then
    mkdir -p /etc/modprobe.d
    printf '# written by vynel: prevent unprivileged autoload of kernel sctp\ninstall sctp /bin/false\nblacklist sctp\n' >/etc/modprobe.d/vynel-no-sctp.conf 2>/dev/null || true
  fi
}

# nginx_is_patched: 0 when installed nginx includes fixes for CVE-2026-123007..CVE-2026-113425
# (upstream 1.30.7+ / 1.31.9+, Debian security changelog, or Ubuntu USN-9159-1).
nginx_is_patched() {
  command -v nginx >/dev/null 2>&1 || return 1
  local v maj min pat cl pkg ver
  v="$(nginx -v 2>&1 || true)"
  if [[ "$v" =~ nginx/([0-9]+)\.([0-9]+)\.([0-9]+) ]]; then
    maj="${BASH_REMATCH[1]}" min="${BASH_REMATCH[2]}" pat="${BASH_REMATCH[3]}"
    if (( maj > 1 )) || (( maj == 1 && min == 30 && pat >= 7 )) || (( maj == 1 && min == 31 && pat >= 9 )) || (( maj == 1 && min >= 32 )); then
      return 0
    fi
  fi
  for cl in /usr/share/doc/nginx*/changelog.Debian.gz; do
    [[ -f "$cl" ]] && zgrep -q "CVE-2026-123007" "$cl" 2>/dev/null && return 0
  done
  for pkg in nginx-core nginx nginx-common nginx-full nginx-light nginx-extras; do
    ver="$(dpkg-query -W -f='${Version}' "$pkg" 2>/dev/null || true)"
    [[ -n "$ver" ]] || continue
    case "$ver" in
      1.18.0-0ubuntu1.*) dpkg --compare-versions "$ver" ge "1.18.0-0ubuntu1.7+esm5" && return 0 ;;
      1.18.0-6ubuntu14.*) dpkg --compare-versions "$ver" ge "1.18.0-6ubuntu14.23" && return 0 ;;
      1.24.0-2ubuntu7.*) dpkg --compare-versions "$ver" ge "1.24.0-2ubuntu7.20" && return 0 ;;
      1.28.3-2ubuntu1.*) dpkg --compare-versions "$ver" ge "1.28.3-2ubuntu1.13" && return 0 ;;
      1.30.4-7ubuntu1.*) dpkg --compare-versions "$ver" ge "1.30.4-7ubuntu1.2" && return 0 ;;
    esac
  done
  return 1
}

# install_nginx_upstream: installs official nginx 1.30.7+ (built with --with-stream) from nginx.org
# when the distribution repository has not yet published a backport for NGINX2Root.
install_nginx_upstream() {
  local os_id="" codename="" key_tmp fprs f count=0 p drop=()
  if [[ -r /etc/os-release ]]; then
    # shellcheck disable=SC1091
    os_id="$(. /etc/os-release && printf '%s' "${ID:-}")"
    # shellcheck disable=SC1091
    codename="$(. /etc/os-release && printf '%s' "${VERSION_CODENAME:-}")"
  fi
  case "$os_id" in debian|ubuntu) ;; *) return 1 ;; esac
  [[ "$codename" =~ ^[a-z0-9-]+$ ]] || return 1
  STEP_SOFT=1 try_packages ca-certificates gpg || return 1
  key_tmp="$(mktemp -d)"
  if ! curl -fsSL --proto '=https' --proto-redir '=https' --max-time 20 https://nginx.org/keys/nginx_signing.key -o "$key_tmp/nginx.asc" 2>/dev/null ||
     ! gpg --batch --dearmor -o "$key_tmp/nginx.gpg" "$key_tmp/nginx.asc" 2>/dev/null; then
    rm -rf "$key_tmp"
    return 1
  fi
  fprs="$(gpg --batch --no-default-keyring --keyring "$key_tmp/nginx.gpg" --with-colons --fingerprint 2>/dev/null |
    awk -F: '$1=="pub"{p=1; next} $1=="sub"{p=0} $1=="fpr" && p{print $10}')"
  for f in $fprs; do
    case "$f" in
      8540A6F18833A80E9C1653A42FD21310B49F6B46|573BFD6B3D8FBC641079A6ABABF5BD827BD9BF62|9E9BE90EACBCDE69FE9B204CBCDCD8A38D88A2B3)
        count=$((count + 1)) ;;
      *)
        red "  unexpected fingerprint in nginx.org key ($f) — keeping distribution nginx"
        rm -rf "$key_tmp"
        return 1 ;;
    esac
  done
  if (( count == 0 )); then
    rm -rf "$key_tmp"
    return 1
  fi
  mkdir -p /usr/share/keyrings /etc/apt/sources.list.d /etc/apt/preferences.d
  install -m 644 "$key_tmp/nginx.gpg" /usr/share/keyrings/vynel-nginx-archive-keyring.gpg
  rm -rf "$key_tmp"
  printf 'deb [signed-by=/usr/share/keyrings/vynel-nginx-archive-keyring.gpg] https://nginx.org/packages/%s %s nginx\n' "$os_id" "$codename" >/etc/apt/sources.list.d/vynel-nginx.list
  printf 'Package: *\nPin: origin nginx.org\nPin: release o=nginx\nPin-Priority: 900\n' >/etc/apt/preferences.d/99vynel-nginx
  wait_apt_idle
  if ! STEP_SOFT=1 apt_update; then
    rm -f /etc/apt/sources.list.d/vynel-nginx.list /etc/apt/preferences.d/99vynel-nginx
    return 1
  fi
  for p in libnginx-mod-stream libnginx-mod-http-geoip2 libnginx-mod-http-image-filter libnginx-mod-http-xslt-filter libnginx-mod-mail nginx-core nginx-full nginx-light nginx-extras nginx-common; do
    [[ "$(dpkg-query -W -f='${Status}' "$p" 2>/dev/null || true)" == *"install ok installed"* ]] && drop+=("${p}-")
  done
  if ! STEP_SOFT=1 apt_install nginx "${drop[@]}"; then
    rm -f /etc/apt/sources.list.d/vynel-nginx.list /etc/apt/preferences.d/99vynel-nginx
    STEP_SOFT=1 apt_update || true
    return 1
  fi
  return 0
}

# install_nginx: nginx with the stream module (SNI routing on a shared port), patched against
# NGINX2Root. vynel runs its own nginx instance; the distribution's nginx.service must not hold
# ports 80/443, so it is not started by the package and stays disabled.
install_nginx() {
  info "nginx"
  disable_sctp_autoload
  local policy=0 mod
  if [[ ! -e /usr/sbin/policy-rc.d ]]; then
    # The package would start nginx.service, which fails while our web server holds :80.
    printf '#!/bin/sh\nexit 101\n' >/usr/sbin/policy-rc.d && chmod +x /usr/sbin/policy-rc.d && policy=1
  fi
  if [[ -f /etc/apt/sources.list.d/vynel-nginx.list ]]; then
    if ! nginx_is_patched; then
      wait_apt_idle
      STEP_SOFT=1 apt_update || true
      apt_install nginx || { [[ $policy -eq 1 ]] && rm -f /usr/sbin/policy-rc.d; die "cannot install nginx: see $APT_LOG"; }
    else
      try_packages nginx || { [[ $policy -eq 1 ]] && rm -f /usr/sbin/policy-rc.d; die "cannot install nginx: see $APT_LOG"; }
    fi
  else
    # try_packages skips what is installed; a removed package with its config left counts as missing.
    try_packages nginx libnginx-mod-stream || { [[ $policy -eq 1 ]] && rm -f /usr/sbin/policy-rc.d; die "cannot install nginx: see $APT_LOG"; }
    if ! nginx_is_patched; then
      wait_apt_idle
      STEP_SOFT=1 apt_update || true
      STEP_SOFT=1 apt_install nginx libnginx-mod-stream || true
    fi
    if ! nginx_is_patched; then
      info "nginx: distribution build is not patched for CVE-2026-123007 — installing patched nginx from nginx.org"
      install_nginx_upstream || red "  could not install nginx from nginx.org — vynel disables HTTP/2 until nginx is updated"
    fi
    # The package is there but its module is not (files deleted by hand): put them back.
    mod="$(nginx_stream_missing)"
    if [[ -n "$mod" && ! -f /etc/apt/sources.list.d/vynel-nginx.list ]]; then
      echo "  $mod is missing — reinstalling libnginx-mod-stream"
      wait_apt_idle
      apt_install --reinstall libnginx-mod-stream || true
    fi
  fi
  [[ $policy -eq 1 ]] && rm -f /usr/sbin/policy-rc.d
  systemctl disable --now nginx >/dev/null 2>&1 || true
  mod="$(nginx_stream_missing)"
  [[ -z "$mod" ]] || red "  nginx has no stream module ($mod): SNI routing on a shared port will not work"
  green "  $(nginx -v 2>&1 | sed 's|^nginx version: ||')"
}

# nginx_stream_missing: prints the stream module nginx needs but does not have ("" = fine).
nginx_stream_missing() {
  local v dir
  v="$(nginx -V 2>&1)" || return 0
  # Built in, or a module file (Ubuntu 22.04's nginx -V does not mention stream at all).
  grep -qE -- '--with-stream( |$)' <<<"$v" && return 0
  dir="$(sed -n 's/.*--modules-path=\([^ ]*\).*/\1/p' <<<"$v")"
  [[ -f "${dir:-/usr/lib/nginx/modules}/ngx_stream_module.so" ]] || echo "${dir:-/usr/lib/nginx/modules}/ngx_stream_module.so"
}

# caddy_digest_ok VERSION ASSET FILE: FILE against Caddy's published SHA-512 or SHA-256 digest.
# Taken straight from GitHub when it answers, through --gh-proxy otherwise. Fail-closed unless
# --allow-unsigned-updates is set.
caddy_digest_ok() {
  local cv="$1" asset="$2" file="$3" sums_url d want got
  sums_url="https://github.com/caddyserver/caddy/releases/download/${cv}/caddy_${cv#v}_checksums.txt"
  d="$(mktemp)"
  if ! curl -fsSL --proto '=https' --proto-redir '=https' --max-time 20 "$sums_url" -o "$d" 2>/dev/null &&
     ! curl -fsSL --proto '=https' --proto-redir '=https' --max-time 20 "$(gh "$sums_url")" -o "$d" 2>/dev/null; then
    rm -f "$d"
    if [[ "$ALLOW_UNSIGNED" == "1" ]]; then
      red "  Caddy: no checksums file — proceeding because --allow-unsigned-updates is set"
      return 0
    fi
    red "  Caddy: no checksums file — refusing unverified download (pass --allow-unsigned-updates to bypass)"
    return 1
  fi
  want="$(awk -v f="$asset" '$2 == f {print $1; exit}' "$d")"
  rm -f "$d"
  if [[ "$want" =~ ^[0-9a-fA-F]{128}$ ]]; then
    got="$(sha512sum "$file" | awk '{print $1}')"
  elif [[ "$want" =~ ^[0-9a-fA-F]{64}$ ]]; then
    got="$(sha256sum "$file" | awk '{print $1}')"
  else
    if [[ "$ALLOW_UNSIGNED" == "1" ]]; then
      red "  Caddy: checksums file has no valid digest for $asset — proceeding because --allow-unsigned-updates is set"
      return 0
    fi
    red "  Caddy: checksums file has no valid digest for $asset — refusing unverified download (pass --allow-unsigned-updates to bypass)"
    return 1
  fi
  if [[ "$got" != "${want,,}" ]]; then
    red "  Caddy: the download does not match its checksum (changed on the way?)"
    return 1
  fi
}

# install_caddy [force]: only for servers that still run an older vynel (rollback); new installs
# use nginx.
install_caddy() {
  if [[ -x /usr/local/bin/caddy && "${1:-}" != force ]]; then
    return 0
  fi
  info "Caddy: checking the latest release"
  local cv asset tmp have
  tmp="$(mktemp -d)"
  cv="$(gh_latest caddyserver/caddy)"
  have="$(/usr/local/bin/caddy version 2>/dev/null | awk '{print $1}' || true)"
  if [[ -n "$cv" && "$cv" == "$have" ]]; then
    rm -rf "$tmp"
    green "  already the latest: Caddy $have"
    return 0
  fi
  [[ -n "$cv" ]] || echo "  cannot find out the latest Caddy version (GitHub unreachable?)"
  asset="caddy_${cv#v}_linux_${GOARCH}.tar.gz"
  if [[ -n "$cv" ]] && fetch "$(gh "https://github.com/caddyserver/caddy/releases/download/${cv}/${asset}")" "$tmp/caddy.tgz" "Caddy $cv" \
    && caddy_digest_ok "$cv" "$asset" "$tmp/caddy.tgz" \
    && tar -xzf "$tmp/caddy.tgz" -C "$tmp" caddy; then
    install -m 755 "$tmp/caddy" /usr/local/bin/caddy
  elif [[ -x /usr/local/bin/caddy ]]; then
    red "  Caddy download failed, keeping the installed one"
  else
    red "  Caddy download failed, building it from source"
    ensure_go
    ensure_memory
    with_progress "building Caddy (several minutes)" env GOBIN=/usr/local/bin go install github.com/caddyserver/caddy/v2/cmd/caddy@latest
  fi
  rm -rf "$tmp"
  chmod +x /usr/local/bin/caddy
}

drop_temp_swap() {
  if [[ $TEMP_SWAP -eq 2 ]]; then
    swapoff /swapfile-vynel || return
    TEMP_SWAP=1
  fi
  if [[ $TEMP_SWAP -eq 1 ]]; then
    rm -f /swapfile-vynel || return
    TEMP_SWAP=0
  fi
}

# open_ports PORT[/PROTO]...: only when ufw is active; a bare port means TCP.
open_ports() {
  if command -v ufw >/dev/null && [[ "$(LC_ALL=C LANGUAGE=C ufw status 2>/dev/null || true)" == *"Status: active"* ]]; then
    info "opening ports in ufw: $*"
    local p
    for p in "$@"; do
      if [[ "$p" == */* ]]; then ufw allow "$p" >/dev/null; else ufw allow "$p/tcp" >/dev/null; fi
    done
  fi
}

# The command the panel shows for new nodes (Ноды → + Нода).
script_command() {
  printf 'bash <(curl -fsSL %s/install.sh)' "$(release_dir "$RELEASE")"
}

admin() { vynel admin --data-dir "$DATA" "$@"; }

NTP_CHECKED=0
ensure_ntp() {
  [[ $NTP_CHECKED -eq 1 ]] && return 0
  NTP_CHECKED=1
  local synced="no" i
  if command -v timedatectl >/dev/null 2>&1; then
    timedatectl set-ntp true >/dev/null 2>&1 || true
    for i in 1 2 3 4; do
      synced="$(timedatectl show -p NTPSynchronized --value 2>/dev/null || true)"
      [[ "$synced" == yes ]] && return 0
      (( i < 4 )) && sleep 2
    done
  fi
  # NTP may be missing or UDP/123 blocked on a snapshot VM: compare local clock against HTTP Date.
  local url hdr remote_ts local_ts diff abs
  hdr=""
  for url in http://1.1.1.1 http://clients3.google.com/generate_204; do
    hdr="$(curl -fsSI --max-time 5 "$url" 2>/dev/null | awk 'BEGIN{IGNORECASE=1} /^date:/ {sub(/^[^:]+:[ \t]*/, ""); sub(/\r$/, ""); print; exit}' || true)"
    [[ -n "$hdr" ]] && break
  done
  [[ -n "$hdr" ]] || return 0
  remote_ts="$(date -u -d "$hdr" +%s 2>/dev/null || true)"
  [[ "$remote_ts" =~ ^[0-9]+$ ]] || return 0
  local_ts="$(date -u +%s)"
  diff=$(( remote_ts - local_ts ))
  abs="${diff#-}"
  if (( abs <= 60 )); then
    return 0
  fi
  red "  часы сервера расходятся с точным временем на ${abs} с (на сервере $(date -u '+%F %T') UTC)"
  if date -u -s "@$remote_ts" >/dev/null 2>&1; then
    hwclock --systohc >/dev/null 2>&1 || true
    green "  ✓ системное время синхронизировано: $(date -u '+%F %T') UTC"
  else
    red "  не удалось автоматически выставить время (контейнер без прав?) — TLS, apt и Xray Reality могут не работать"
  fi
}

write_panel_unit() {
  local extra="$1"
  cat >"$PANEL_UNIT" <<EOF
[Unit]
Description=vynel panel${extra:+ with a local node (Xray + nginx)}
After=network-online.target time-sync.target
Wants=network-online.target time-sync.target

[Service]
ExecStart=/usr/local/bin/vynel panel --data-dir $DATA --gateway-listen ${GATEWAY_LISTEN:-:9443} --public-addr $PUBLIC_IP:$(gateway_port "$GATEWAY_LISTEN")$extra
Restart=always
RestartSec=3
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF
}

write_node_unit() {
  cat >"$NODE_UNIT" <<EOF
[Unit]
Description=vynel node (Xray + nginx)
After=network-online.target time-sync.target
Wants=network-online.target time-sync.target

[Service]
ExecStart=/usr/local/bin/vynel node run --data-dir $NODE_DATA$([[ "$MODE" == node-manual ]] && echo " --manual")
Restart=always
RestartSec=3
LimitNOFILE=1048576

[Install]
WantedBy=multi-user.target
EOF
}

start_unit() {
  systemctl daemon-reload
  systemctl enable --now "$1" >/dev/null 2>&1
  systemctl restart "$1"
}

# wait_cert DOMAIN [IP] -> sets CERT_OK and returns 0 when https://DOMAIN/ answers 200.
CERT_OK=0
CERT_FAIL_REASON=""
cert_summary_text() {
  if [[ $CERT_OK -eq 1 ]]; then
    echo "выпущен"
  elif [[ "$CERT_FAIL_REASON" == nginx ]]; then
    echo "не выпущен — nginx не запустился (см. journalctl -u vynel -e)"
  elif [[ "$CERT_FAIL_REASON" == service ]]; then
    echo "не выпущен — служба vynel не запущена (см. journalctl -u vynel -e)"
  else
    echo "ещё нет — проверьте DNS и порт 80"
  fi
}

# While waiting it shows how long it has been and the node's last step from the journal
# ("certificate: asking Let's Encrypt", "waiting for Let's Encrypt to check http://…", errors).
wait_cert() {
  local target_ip="${2:-$PUBLIC_IP}" resolved_now="" pre_code=""
  if [[ -n "$RESTORE" ]]; then
    pre_code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 --resolve "$1:443:$target_ip" "https://$1/" || true)"
    if [[ "$pre_code" == "200" ]]; then
      green "  certificate ready for $1 (transferred)"
      CERT_OK=1
      return 0
    fi
  fi
  resolved_now="$(resolve "$1")"
  if [[ "$resolved_now" != "$target_ip" ]]; then
    CERT_OK=0
    pink "  DNS $1 -> ${resolved_now:-ничего} (ожидается $target_ip): ожидание сертификата пропущено."
    echo "  Создайте или переведите A-запись $1 -> $target_ip — служба vynel выпустит сертификат сама в течение минуты."
    return 1
  fi
  info "waiting for the certificate of $1"
  local code start now line msg err last="" beat=0 nginx_err=""
  start="$(date +%s)"
  while :; do
    code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 5 --resolve "$1:443:$target_ip" "https://$1/" || true)"
    now="$(date +%s)"
    if [[ "$code" == "200" ]]; then
      green "  certificate ready in $((now - start))s"
      CERT_OK=1
      return 0
    fi
    if ! systemctl is-active --quiet vynel; then
      CERT_OK=0
      CERT_FAIL_REASON="service"
      red "  служба vynel остановилась — выпуск сертификата прерван (см. journalctl -u vynel -e)"
      return 1
    fi
    line="$(journalctl -u vynel --since "@$start" -o cat --no-pager 2>/dev/null | grep -F "domain=$1" | grep -F 'msg="certificate:' | tail -1 || true)"
    msg="$(sed -n 's/.*msg="certificate: \([^"]*\)".*/\1/p' <<<"$line")"
    err="$(sed -n 's/.* err=\(.*\)$/\1/p' <<<"$line")"
    if [[ -n "$msg" && "$msg$err" != "$last" ]]; then
      echo "  [$((now - start))s] $msg${err:+: $err}"
      last="$msg$err"
      beat=$now
    elif ((now - beat >= 15)); then
      echo "  [$((now - start))s] still waiting${msg:+ ($msg)}"
      beat=$now
    fi
    if [[ -z "$msg" ]] && ((now - start >= 20)); then
      nginx_err="$(journalctl -u vynel --since "@$((start - 30))" -o cat --no-pager 2>/dev/null | grep -E 'still could not bind|Address already in use|msg="panel nginx"|nginx exited:' | tail -1 || true)"
      if [[ -n "$nginx_err" ]]; then
        CERT_OK=0
        CERT_FAIL_REASON="nginx"
        red "  веб-сервер (nginx) не запустился, выпуск сертификата невозможен:"
        echo "    $nginx_err"
        red "  см. journalctl -u vynel -e"
        return 1
      fi
    fi
    if ((now - start >= 300)); then break; fi
    sleep 2
  done
  CERT_OK=0
  red "https://$1/ does not answer yet (DNS or port 80 not reachable?). The certificate is retried by itself; see journalctl -u vynel | grep certificate"
  return 1
}

# set_paths: the subscription link path and the panel's secret path, when given.
set_paths() {
  local p
  if [[ -n "$SUB_PATH" ]]; then
    if [[ "$SUB_PATH" == "/" ]]; then
      if [[ "$SESSION_PATHS" == yes && "${LOGIN_MODE:-password}" == link && "${SUB_DOMAIN:-$DOMAIN}" == "$DOMAIN" ]]; then
        die "--sub-path / cannot be combined with --session-paths on the same domain (pass --sub-domain)"
      fi
      admin setting sub.prefix "/" >/dev/null
    else
      p="${SUB_PATH#/}"; p="${p%/}"
      [[ "$p" =~ ^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$ ]] || die "--sub-path: latin letters, digits, _ - and /"
      admin setting sub.prefix "/$p/" >/dev/null
    fi
  fi
  if [[ -n "$PANEL_PATH" ]]; then
    p="${PANEL_PATH#/}"; p="${p%/}"
    [[ "$p" =~ ^[A-Za-z0-9_-]{6,}$ ]] || die "--panel-path: at least 6 latin letters, digits, _ -"
    admin setting web.path "/$p/" >/dev/null
  fi
  return 0
}

# web_admin: creates the admin once and reads the panel address -> WEB_URL WEB_LOGIN WEB_PASSWORD
web_admin() {
  local out
  out="$(admin web init --login "$ADMIN_LOGIN")"
  WEB_URL="$(awk '$1=="url" {print $2}' <<<"$out")"
  WEB_LOGIN="$(awk '$1=="login" {print $2}' <<<"$out")"
  WEB_PASSWORD="$(awk '$1=="password" && NF==2 {print $2}' <<<"$out")"
  if [[ -z "$LOGIN_MODE" ]]; then
    LOGIN_MODE="$(awk '$1=="mode" {print $2}' <<<"$out")"
    if awk '$1=="paths" && $2=="random" {found=1} END {exit !found}' <<<"$out"; then SESSION_PATHS=yes; fi
  fi
}

# login_mode: how admins sign in (after setup_bot: the Mini App mode needs the bot).
login_mode() {
  case "$LOGIN_MODE" in
    "") return 0 ;;
    password|link|miniapp) ;;
    *) die "--login-mode: password, link or miniapp" ;;
  esac
  local args=("$LOGIN_MODE")
  [[ "$SESSION_PATHS" == yes && "$LOGIN_MODE" == link ]] && args+=(--session-paths)
  if ! admin web mode "${args[@]}" >/dev/null; then
    [[ "$LOGIN_MODE" == miniapp ]] || die "could not set web login mode to $LOGIN_MODE"
    red "  вход только через Telegram требует бота: включён вход по одноразовой ссылке"
    LOGIN_MODE="link"
    admin web mode link >/dev/null
  fi
}

# default_email: Let's Encrypt account email, admin@<domain> unless given.
default_email() {
  [[ -n "$EMAIL" || -z "${1:-}" ]] || EMAIL="admin@$1"
}

# ---- Telegram bot and restore (aio, panel) ----

ask_bot_and_restore() {
  echo "  Telegram-бот: пользователи из чата, вход в панель без пароля, ночные бэкапы, сообщения о нодах."
  ask BOT_TOKEN "Токен бота от @BotFather (Enter — настроить потом)" "$BOT_TOKEN"
  if [[ -z "$RESTORE" && ! -f "$DATA/panel.db" ]] && ask_yes "Восстановить пользователей и ноды из бэкапа?" n; then
    ask RESTORE "Путь к файлу бэкапа (.tar.gz или .age)" ""
  fi
  if [[ -z "$RESTORE" && -z "$USERS_FILE" && ! -f "$DATA/panel.db" ]] && ask_yes "Перенести пользователей из файла экспорта (только пользователи, без нод)?" n; then
    ask USERS_FILE "Путь к файлу экспорта (users-export.json)" ""
  fi
}

# Pick a bind that is usable on this host while keeping remote access an explicit choice.
restore_gateway() {
  [[ ${GATEWAY_SET:-0} -eq 0 && -n "${BACKUP_GATEWAY_LISTEN:-}" ]] || return 0
  local address="$BACKUP_GATEWAY_LISTEN" host port missing="${BACKUP_GATEWAY_IP_MISSING:-}"
  port="$(gateway_port "$address")"
  if [[ -z "$missing" ]]; then
    # Older inspection binaries did not report whether the address is assigned locally.
    host="${address%:*}"
    host="${host#[}"; host="${host%]}"
    case "$host" in
      ""|localhost|127.*|::1|0.0.0.0|::) ;;
      *)
        if ! ip -o addr show 2>/dev/null | awk -v host="$host" '
          $3 == "inet" || $3 == "inet6" { split($4, a, "/"); if (a[1] == host) found=1 }
          END { exit !found }
        '; then missing=1; fi
        ;;
    esac
  fi
  if [[ "$missing" != 1 ]]; then
    GATEWAY_LISTEN="$address"
  elif [[ "$MODE" != aio || "${BACKUP_REMOTE_NODES:-0}" =~ ^[1-9][0-9]*$ ]]; then
    die "шлюз $address недоступен на этом сервере. Укажите --gateway-listen IP:$port с адресом нового сервера, доступным нодам"
  else
    GATEWAY_LISTEN="127.0.0.1:$port"
    red "  шлюз $address недоступен на этом сервере, используется $GATEWAY_LISTEN. Для внешних нод укажите --gateway-listen IP:$port"
  fi
}

# pull_migration: fetches a one-time migration archive from the source panel when --migrate-from is set.
pull_migration() {
  [[ -n "${MIGRATE_FROM:-}" && -z "${RESTORE:-}" ]] || return 0
  if [[ -z "$SETUP_BIN" || ! -x "$SETUP_BIN" ]]; then
    if ! setup_binary; then
      ensure_packages "${BASE_PKGS[@]}"
      install_vynel
      SETUP_BIN=/usr/local/bin/vynel
    fi
  fi
  MIGRATE_TMP="$(mktemp /tmp/vynel-migrate-XXXXXX.tar.gz)"
  chmod 600 "$MIGRATE_TMP"
  info "downloading migration snapshot from source panel"
  local pull_args=("$MIGRATE_FROM" -o "$MIGRATE_TMP")
  [[ -n "${MIGRATE_SOURCE_IP:-}" ]] && pull_args+=(--source-ip "$MIGRATE_SOURCE_IP")
  [[ -n "${MIGRATE_URL:-}" ]] && pull_args+=(--url "$MIGRATE_URL")
  local out
  out="$("$SETUP_BIN" migrate pull "${pull_args[@]}")" || die "не удалось скачать снимок со старой панели"
  green "  $out"
  RESTORE="$MIGRATE_TMP"
}

# ask_restore_domains: on interactive --migrate-from runs without explicit domain flags, lets the
# admin either keep the archived domains 1-in-1 or override them (e.g. moving an AIO server to a
# new domain while the old domain stays in use).
ask_restore_domains() {
  [[ -n "${MIGRATE_FROM:-}" ]] || return 0
  [[ ${DOMAIN_SET:-0} -eq 0 && ${SUB_DOMAIN_SET:-0} -eq 0 && ${WEB_DOMAIN_SET:-0} -eq 0 ]] || return 0
  [[ ${ASSUME_YES:-0} -eq 0 && ${TUI:-0} -eq 0 ]] && have_tty || return 0
  echo
  pink "  Домены из снимка (${MODE})"
  if [[ "$MODE" == aio ]]; then
    line "  нода (VPN)" "${DOMAIN:-—}"
    line "  подписки" "${SUB_DOMAIN:-$DOMAIN}"
    line "  веб-панель" "${WEB_DOMAIN:-${DOMAIN:-—}}"
  else
    line "  веб-панель" "${WEB_DOMAIN:-${DOMAIN:-—}}"
    line "  подписки" "${SUB_DOMAIN:-$DOMAIN}"
  fi
  if ask_yes "Оставить прежние домены (перенесёте A-записи на этот сервер)?" y; then
    return 0
  fi
  local prev_dom="$DOMAIN" prev_sub="${SUB_DOMAIN:-$DOMAIN}" prev_web="${WEB_DOMAIN:-}"
  if [[ "$MODE" == aio ]]; then
    ask_domain DOMAIN "Новый домен ноды (VPN)" "$prev_dom"
    DOMAIN_SET=1
    if [[ "$prev_sub" == "$prev_dom" ]]; then
      if ask_yes "Использовать тот же домен ($DOMAIN) и для подписок?" y; then
        SUB_DOMAIN="$DOMAIN"
      else
        ask_domain SUB_DOMAIN "Домен подписок" "$prev_sub"
      fi
    else
      ask_domain SUB_DOMAIN "Домен подписок (Enter — оставить $prev_sub)" "$prev_sub"
    fi
    SUB_DOMAIN_SET=1
    if [[ -n "$prev_web" && "$prev_web" != "$prev_dom" && "$prev_web" != "$prev_sub" ]]; then
      ask_domain WEB_DOMAIN "Отдельный домен панели (Enter — оставить $prev_web)" "$prev_web"
      WEB_DOMAIN_SET=1
    elif [[ "$SUB_DOMAIN" != "$DOMAIN" ]]; then
      WEB_DOMAIN=""
    fi
  else
    ask_domain DOMAIN "Новый домен панели" "${prev_web:-$prev_dom}"
    DOMAIN_SET=1
    if [[ "$prev_sub" == "$prev_dom" || "$prev_sub" == "$prev_web" ]]; then
      if ask_yes "Использовать тот же домен ($DOMAIN) и для подписок?" y; then
        SUB_DOMAIN="$DOMAIN"
      else
        ask_domain SUB_DOMAIN "Домен подписок" "$prev_sub"
      fi
    else
      ask_domain SUB_DOMAIN "Домен подписок (Enter — оставить $prev_sub)" "$prev_sub"
    fi
    SUB_DOMAIN_SET=1
    WEB_DOMAIN=""
  fi
}

# inspect_backup: reads 1-in-1 settings (mode, domains, email, node name/country, login mode)
# from the archive before configuring the server, keeping any explicit CLI flags on top.
inspect_backup() {
  [[ -n "$RESTORE" ]] || return 0
  [[ $BACKUP_INSPECTED -eq 1 ]] && return 0
  [[ -f "$RESTORE" ]] || die "backup file $RESTORE not found"
  if [[ -z "$SETUP_BIN" || ! -x "$SETUP_BIN" ]]; then
    if ! setup_binary; then
      ensure_packages "${BASE_PKGS[@]}"
      install_vynel
      SETUP_BIN=/usr/local/bin/vynel
    fi
  fi
  local env_out
  env_out="$(mktemp)"
  if ! "$SETUP_BIN" restore --inspect-shell "$RESTORE" >"$env_out"; then
    rm -f "$env_out"
    die "не удалось прочитать бэкап $RESTORE"
  fi
  if ! valid_shell_out "$env_out"; then
    rm -f "$env_out"
    die "backup inspection returned invalid configuration"
  fi
  # shellcheck disable=SC1090
  source "$env_out"
  rm -f "$env_out"
  BACKUP_INSPECTED=1
  [[ -n "${BACKUP_PASSWORD:-}" ]] && export VYNEL_BACKUP_PASSWORD="$BACKUP_PASSWORD"
  if [[ -z "$MODE" || "$MODE" == restore ]]; then
    MODE="${BACKUP_MODE:-aio}"
  fi
  [[ $DOMAIN_SET -eq 0 && -z "$DOMAIN" ]] && DOMAIN="$BACKUP_DOMAIN"
  if [[ $SUB_DOMAIN_SET -eq 0 && -z "$SUB_DOMAIN" ]]; then
    if [[ $DOMAIN_SET -eq 0 || "$DOMAIN" == "$BACKUP_DOMAIN" || "$BACKUP_SUB_DOMAIN" != "$BACKUP_DOMAIN" ]]; then
      SUB_DOMAIN="$BACKUP_SUB_DOMAIN"
    fi
  fi
  if [[ ${WEB_DOMAIN_SET:-0} -eq 0 && -z "${WEB_DOMAIN:-}" && -n "${BACKUP_WEB_DOMAIN:-}" ]]; then
    if [[ $DOMAIN_SET -eq 0 && $SUB_DOMAIN_SET -eq 0 ]]; then
      WEB_DOMAIN="$BACKUP_WEB_DOMAIN"
    elif [[ "$BACKUP_WEB_DOMAIN" != "$BACKUP_DOMAIN" && "$BACKUP_WEB_DOMAIN" != "$BACKUP_SUB_DOMAIN" ]]; then
      # Separate dedicated panel domain (3-domain layout) survives overriding only node/sub domain.
      WEB_DOMAIN="$BACKUP_WEB_DOMAIN"
    fi
  fi
  [[ -z "$EMAIL" ]] && EMAIL="$BACKUP_EMAIL"
  restore_gateway
  [[ -z "$NAME" ]] && NAME="$BACKUP_NAME"
  [[ -z "$COUNTRY" ]] && COUNTRY="$BACKUP_COUNTRY"
  [[ $ADMIN_LOGIN_SET -eq 0 && -n "$BACKUP_ADMIN_LOGIN" ]] && ADMIN_LOGIN="$BACKUP_ADMIN_LOGIN"
  if [[ -z "$LOGIN_MODE" && -n "$BACKUP_LOGIN_MODE" ]]; then
    LOGIN_MODE="$BACKUP_LOGIN_MODE"
    SESSION_PATHS="$BACKUP_SESSION_PATHS"
  fi
}

# restore_backup: before the panel is configured, so setup adapts the restored data to this server.
RESTORED=""
restore_backup() {
  [[ -n "$RESTORE" ]] || return 0
  [[ -f "$RESTORE" ]] || die "backup file $RESTORE not found"
  info "restoring from $RESTORE"
  systemctl stop vynel 2>/dev/null || true
  local out stale_key stale_addr
  # An encrypted backup (.age): the password comes from --backup-password, or vynel asks for it
  # on the terminal. Whole output: `| head` would SIGPIPE under pipefail.
  out="$(vynel restore --data-dir "$DATA" --yes "$RESTORE")"
  RESTORED="${out%%$'\n'*}"
  green "  $RESTORED"
  # Drop stale IP bindings if a non-migration backup came from a server with different IPs.
  for stale_key in web.address sub.address; do
    stale_addr="$(admin setting "$stale_key" 2>/dev/null || true)"
    if [[ -n "$stale_addr" ]] && ! list_ips | awk '{print $1}' | grep -qx "$stale_addr"; then
      admin setting "$stale_key" "" >/dev/null || true
    fi
  done
}

# commit_migration_handoff: tells the source panel that this server is live, pausing its Telegram
# bot, switching connected external nodes to this gateway, and consuming the one-time token.
commit_migration_handoff() {
  [[ -n "${MIGRATE_FROM:-}" ]] || return 0
  local commit_args=("$MIGRATE_FROM")
  [[ -n "${PUBLIC_IP:-}" ]] && commit_args+=(--new-ip "$PUBLIC_IP")
  if [[ "${BACKUP_REMOTE_NODES:-0}" =~ ^[1-9][0-9]*$ && -n "${PUBLIC_IP:-}" && "$(gateway_port_spec "$GATEWAY_LISTEN")" == *:any ]]; then
    commit_args+=(--gateway-addr "${PUBLIC_IP}:$(gateway_port "$GATEWAY_LISTEN")")
  fi
  [[ -n "${MIGRATE_SOURCE_IP:-}" ]] && commit_args+=(--source-ip "$MIGRATE_SOURCE_IP")
  [[ -n "${MIGRATE_URL:-}" ]] && commit_args+=(--url "$MIGRATE_URL")
  local out retry=""
  if (( ${#commit_args[@]} > 1 )); then
    printf -v retry ' %q' "${commit_args[@]:1}"
  fi
  if ! wait_active vynel 30 ready; then
    MIGRATE_HANDOFF="skipped"
    red "  Новая панель не готова. После исправления запуска повторите vynel migrate commit ТОКЕН$retry"
    return 0
  fi
  info "handing off Telegram bot and external nodes from source panel"
  if out="$(vynel migrate commit "${commit_args[@]}" 2>&1)" ||
     out="$(vynel migrate commit "${commit_args[@]}" 2>&1)"; then
    MIGRATE_HANDOFF="ok"
    if [[ "$out" == *"unconfirmed switches: "* ]]; then
      MIGRATE_NODES_FAILED="${out##*unconfirmed switches: }"
    elif [[ "$out" == *"nodes switched:"* ]]; then
      MIGRATE_NODES_AUTO=1
    fi
    green "  $out"
  else
    MIGRATE_HANDOFF="warn"
    red "  передача не подтверждена ($out). На этом сервере повторите vynel migrate commit ТОКЕН$retry и только после успеха — vynel admin setting webhooks.paused false && vynel admin bot resume."
    return 0
  fi
  admin setting webhooks.paused false >/dev/null 2>&1 || true
  if ! admin bot resume >/dev/null 2>&1; then
    MIGRATE_HANDOFF="resume_failed"
    red "  передача подтверждена, бот на паузе. Повторите vynel admin bot resume"
  fi
}

# import_users: after restore_backup (a full backup already has the users). The file keeps
# uuid and subscription tokens, so clients survive the move; links print in the final block.
USERS_IMPORT=""
import_users() {
  [[ -n "$USERS_FILE" ]] || return 0
  [[ -n "$RESTORE" ]] && return 0
  [[ -f "$USERS_FILE" ]] || die "users export file $USERS_FILE not found"
  info "importing users from $USERS_FILE"
  local out
  out="$(admin user transfer import --mode upsert "$USERS_FILE" 2>&1)" || die "users import failed: $out"
  USERS_IMPORT="${out%%$'\n'*}"
  green "  $USERS_IMPORT"
}

# setup_bot: stores the token and makes a bind code -> BOT_CODE BOT_LINK
BOT_CODE="" BOT_LINK=""
setup_bot() {
  if [[ -n "$BOT_TOKEN" ]]; then
    admin bot token "$BOT_TOKEN" >/dev/null || { red "  the bot token was not accepted; set it later in the panel (Telegram)"; return 0; }
  fi
  local st
  st="$(admin bot 2>/dev/null || true)" # captured: `| grep -q` can SIGPIPE the writer under pipefail
  [[ "$st" == *"token    set"* ]] || return 0
  if [[ "$st" == *$'\nadmin '* ]]; then return 0; fi # already bound (update or restore)
  BOT_CODE="$(admin bot code | awk '$1=="code" {print $2}')"
  local tok user
  tok="${BOT_TOKEN}"
  if [[ -n "$tok" ]]; then
    user="$(curl -fsS --max-time 10 "https://api.telegram.org/bot${tok}/getMe" 2>/dev/null | grep -o '"username":"[^"]*"' | cut -d'"' -f4 || true)"
    if [[ -n "$user" ]]; then BOT_LINK="https://t.me/${user}?start=${BOT_CODE}"; fi
  fi
  return 0
}

print_bot_block() {
  if [[ -n "$BOT_CODE" ]]; then
    pink "  Telegram-бот"
    if [[ -n "$BOT_LINK" ]]; then
      line "  привязать себя" "$BOT_LINK"
      line "  или отправьте боту" "/start $BOT_CODE"
    else
      line "  отправьте боту" "/start $BOT_CODE"
    fi
    echo "  Код действует 15 минут; новый: vynel admin bot code (или в панели: Telegram)."
    echo
  elif [[ "$(admin bot 2>/dev/null || true)" != *"token    set"* ]]; then
    echo "  Telegram-бот не настроен: панель → «Telegram» (токен от @BotFather)."
    echo
  fi
  if [[ -n "$RESTORED" ]]; then
    pink "  Восстановлено из бэкапа"
    echo "  $RESTORED"
    case "${MIGRATE_HANDOFF:-}" in
      ok)
        green "  Telegram-бот передан этому серверу (на старой панели он автоматически приостановлен)."
        ;;
      warn)
        red "  Передача не подтверждена. Повторите vynel migrate commit с теми же параметрами."
        ;;
      skipped)
        red "  Устраните ошибку запуска и повторите vynel migrate commit с теми же параметрами."
        ;;
      resume_failed)
        red "  Переезд подтверждён. Для запуска бота повторите vynel admin bot resume."
        ;;
    esac
    if [[ "${#PENDING_DNS_DOMAINS[@]}" -gt 0 ]]; then
      echo "  Осталось перевести A-записи DNS:"
      local d
      for d in "${PENDING_DNS_DOMAINS[@]}"; do
        echo "    • $d"
      done
    fi
    if [[ -n "${BACKUP_SUB_DOMAIN:-}" && -n "${SUB_DOMAIN:-}" && "$SUB_DOMAIN" != "$BACKUP_SUB_DOMAIN" ]]; then
      echo "  Домен подписок изменился: $BACKUP_SUB_DOMAIN → $SUB_DOMAIN (пользователям понадобятся обновлённые ссылки)."
    fi
    if [[ "${BACKUP_REMOTE_NODES:-0}" =~ ^[1-9][0-9]*$ ]]; then
      if [[ "${MIGRATE_NODES_AUTO:-0}" == 1 ]]; then
        green "  Внешние ноды автоматически переключены на этот сервер (${PUBLIC_IP}:$(gateway_port "$GATEWAY_LISTEN"))."
      else
        if [[ -n "${MIGRATE_NODES_FAILED:-}" ]]; then
          red "  Ноды без подтверждения переключения: ${MIGRATE_NODES_FAILED}"
        fi
        echo "  Проверьте подключения в новой панели. Только на оставшихся старых нодах выполните:"
        echo "    vynel node set-panel ${PUBLIC_IP}:$(gateway_port "$GATEWAY_LISTEN") && systemctl restart vynel-node"
        echo "  Если нода не подключается по таймауту (сменился IP ноды): на этой панели vynel firewall gateway open"
      fi
    fi
    echo
  fi
  if [[ -n "$USERS_IMPORT" ]]; then
    pink "  Пользователи перенесены"
    echo "  $USERS_IMPORT"
    echo "  Ссылки подписок: vynel admin user links USERNAME или в панели: Пользователи."
    echo
  fi
}

print_web_block() {
  pink "  Веб-панель"
  case "${LOGIN_MODE:-password}" in
    link)
      if [[ "$SESSION_PATHS" == yes ]]; then
        line "  адрес" "случайный на каждую сессию, по ссылке"
      else
        line "  адрес" "$WEB_URL"
      fi
      line "  вход" "одноразовая ссылка: /login в Telegram-боте или vynel admin login-link"
      echo "  Пароля нет: подобрать нечего. Ссылка живёт минуту и открывается один раз."
      return 0 ;;
    miniapp)
      line "  вход" "кнопка «Панель» в Telegram-боте (сначала привяжите себя кодом ниже)"
      echo "  Из браузера панель не открывается. Вернуть ссылки: vynel admin web mode link"
      return 0 ;;
  esac
  line "  адрес" "$WEB_URL"
  line "  логин" "$WEB_LOGIN"
  if [[ -n "$WEB_PASSWORD" ]]; then
    line "  пароль" "$WEB_PASSWORD"
    red "  Сохраните пароль: он показывается один раз. Адрес секретный — без него панель не найти."
  else
    line "  пароль" "прежний (новый: vynel admin web password)"
  fi
}

print_common_commands() {
  echo "  Сервер"
  line "  интерактивное меню" "vynel"
  line "  адрес и логин панели" "vynel admin web"
  line "  новый пароль панели" "vynel admin web password"
  line "  состояние нод" "vynel admin node list"
  line "  все команды" "vynel admin --help"
  line "  логи" "journalctl -u vynel -f"
  line "  перезапуск" "systemctl restart vynel"
  line "  обновить" "vynel update"
}

# ================================================================== aio
do_aio() {
  detect_ip
  detect_country
  if [[ $WIZARD -eq 1 ]]; then
    preflight_ports
    echo
    green "Всё на одном сервере: панель + VPN-нода"
    echo "  Enter — оставить значение в скобках."
    echo
    ask PUBLIC_IP "Публичный IP сервера" "$PUBLIC_IP"
    ask_ips
    if [[ -n "$VPN_IP" && "$VPN_IP" != "$SUB_IP" ]]; then
      echo "  VPN и панель на разных IP — нужны два домена."
      ask_domain DOMAIN "Домен VPN (A-запись на $(public_of "$VPN_IP"); там же сайт-заглушка)" "$DOMAIN" "$(public_of "$VPN_IP")"
      ask_domain SUB_DOMAIN "Домен подписок и панели (A-запись на $(public_of "$SUB_IP"))" "$SUB_DOMAIN" "$(public_of "$SUB_IP")"
    else
      ask_domain DOMAIN "Домен сервера (A-запись на этот IP; на нём VPN, сайт-заглушка, подписки и панель)" "$DOMAIN" "$(public_of "${VPN_IP:-$PUBLIC_IP}")"
      if ask_yes "Отдельный домен для подписок? (не обязательно, одного домена достаточно)" n; then
        ask_domain SUB_DOMAIN "Домен подписок" "$SUB_DOMAIN" "$(public_of "${SUB_IP:-$PUBLIC_IP}")"
      else
        SUB_DOMAIN="$DOMAIN"
      fi
    fi
    default_email "$DOMAIN"
    ask EMAIL "Email для Let's Encrypt" "$EMAIL"
    ask COUNTRY "Код страны сервера, для флага в клиентах" "$COUNTRY"
    COUNTRY="$(printf '%s' "$COUNTRY" | tr '[:lower:]' '[:upper:]')"
    [[ -z "$COUNTRY" || "$COUNTRY" =~ ^[A-Z]{2}$ ]] || die "код страны — две латинские буквы, например NL"
    ask NAME "Название сервера в клиентах" "${NAME:-$(country_name "$COUNTRY")}"
    ask_bot_and_restore
    inspect_backup
    ask_gateway
    ask ADMIN_LOGIN "Логин для веб-панели (пароль сгенерируется сам)" "$ADMIN_LOGIN"
    ask_security
    SUB_DOMAIN="${SUB_DOMAIN:-$DOMAIN}"
    echo
    echo "  Сервер:    $PUBLIC_IP"
    [[ -n "$VPN_IP" && "$VPN_IP" != "$SUB_IP" ]] && echo "  IP:        VPN $VPN_IP, панель и подписки $SUB_IP"
    echo "  Домен:     $DOMAIN"
    [[ "$SUB_DOMAIN" != "$DOMAIN" && -z "$SUB_IP" ]] && echo "  Панель:    https://$DOMAIN/…"
    echo "  Подписки:  https://$SUB_DOMAIN/s/…"
    echo "  Клиенты:   ${NAME} (${COUNTRY:-без флага})"
    echo "  Email:     ${EMAIL:-—}"
    echo "  Ноды:      $([[ "$(gateway_port_spec "$GATEWAY_LISTEN")" != *:any ]] && echo "только этот сервер" || echo "порт $(gateway_port "$GATEWAY_LISTEN") открыт")"
    echo "  Панель:    логин $ADMIN_LOGIN, пароль будет показан в конце"
    echo "  Защита:    файрвол $([[ "$FIREWALL" == on ]] && echo "включён" || echo "выключен")$([[ "$SSH_KEYS_ONLY" == yes ]] && echo ", SSH только по ключу")$([[ -n "$SSH_PORT" ]] && echo ", SSH на другой порт")"
    echo
    ask_yes "Устанавливаем?" y || die "отменено"
  fi
  inspect_backup
  [[ -n "$DOMAIN" ]] || { usage; die "--domain is required"; }
  [[ "$ADMIN_LOGIN" =~ ^[A-Za-z0-9_.@-]{1,64}$ ]] || die "the login may contain latin letters, digits and _ . - @"
  SUB_DOMAIN="${SUB_DOMAIN:-$DOMAIN}"
  FIREWALL="${FIREWALL:-on}"
  [[ -n "$SUB_IP" && -z "$VPN_IP" ]] && VPN_IP="$(primary_ip)"
  [[ -n "$VPN_IP" && -z "$SUB_IP" ]] && SUB_IP="$VPN_IP"
  if [[ "$VPN_IP" == "$SUB_IP" ]]; then VPN_IP="" SUB_IP=""; fi # one address: listen on all of them
  local ip
  for ip in $VPN_IP $SUB_IP; do
    list_ips | awk '{print $1}' | grep -qx "$ip" || die "$ip is not an address of this server (vynel net add-ip to add one)"
  done
  NAME="${NAME:-$(country_name "$COUNTRY")}"
  info "server $PUBLIC_IP, country ${COUNTRY:-?}, domain $DOMAIN, subscriptions on $SUB_DOMAIN"
  preflight_ports
  local dns_checks=("$DOMAIN@${VPN_IP:-$PUBLIC_IP}")
  [[ "$SUB_DOMAIN" != "$DOMAIN" ]] && dns_checks+=("$SUB_DOMAIN@${SUB_IP:-$PUBLIC_IP}")
  [[ -n "$WEB_DOMAIN" && "$WEB_DOMAIN" != "$DOMAIN" && "$WEB_DOMAIN" != "$SUB_DOMAIN" ]] && dns_checks+=("$WEB_DOMAIN@${SUB_IP:-$PUBLIC_IP}")
  check_dns "${dns_checks[@]}"
  ensure_ntp
  ensure_packages "${BASE_PKGS[@]}"
  check_ports

  install_vynel
  install_xray
  install_nginx
  drop_temp_swap
  # 443/udp: Hysteria2 inbounds (docs/PROFILES.md §9).
  if [[ "$(gateway_port_spec "$GATEWAY_LISTEN")" == *:any ]]; then
    open_ports 80 443 443/udp "$(gateway_port "$GATEWAY_LISTEN")"
  else
    open_ports 80 443 443/udp
  fi

  restore_backup
  info "configuring the panel"
  default_email "$DOMAIN"
  local setup_args=(--domain "$DOMAIN" --sub-domain "$SUB_DOMAIN" --name "$NAME")
  [[ -n "$COUNTRY" ]] && setup_args+=(--country "$COUNTRY")
  [[ -n "$EMAIL" ]] && setup_args+=(--email "$EMAIL")
  setup_args+=(--vpn-ip "$VPN_IP" --sub-ip "$SUB_IP")
  admin setup "${setup_args[@]}"
  import_users
  if [[ -n "$WEB_DOMAIN" ]]; then
    if [[ "$WEB_DOMAIN" != "$SUB_DOMAIN" ]]; then
      admin setting web.domain "$WEB_DOMAIN" >/dev/null
    else
      admin setting web.domain "" >/dev/null
    fi
  fi
  admin setting install.command "$(script_command)" >/dev/null
  set_paths
  setup_bot
  login_mode
  web_admin

  ensure_ntp
  write_panel_unit " --with-node"
  start_unit vynel

  info "waiting for the node to start"
  local ok=0 node_out="" bind_fails=0
  for _ in $(seq 1 60); do
    node_out="$(admin node list 2>/dev/null || true)"
    if [[ "$node_out" == *"in sync"* ]]; then ok=1; break; fi
    if ! systemctl is-active --quiet vynel; then break; fi
    if [[ "$node_out" == *"Address already in use"* || "$node_out" == *"still could not bind"* ]]; then
      bind_fails=$((bind_fails + 1))
      (( bind_fails >= 5 )) && break
    else
      bind_fails=0
    fi
    sleep 2
  done
  if [[ -n "$node_out" ]]; then printf '%s\n' "$node_out"; else admin node list || true; fi
  [[ $ok -eq 1 ]] || red "the node is not in sync yet: journalctl -u vynel -e"
  local all_certs_ok=1
  CERT_FAIL_REASON=""
  if ! systemctl is-active --quiet vynel; then
    all_certs_ok=0
    CERT_FAIL_REASON="service"
    red "служба vynel не запущена — ожидание сертификата пропущено (см. journalctl -u vynel -e)"
  elif [[ $ok -eq 0 && "$node_out" == *"nginx:"* ]]; then
    all_certs_ok=0
    CERT_FAIL_REASON="nginx"
    red "веб-сервер (nginx) не запустился — ожидание сертификата пропущено (см. ошибку выше и journalctl -u vynel -e)"
  else
    if [[ "$SUB_DOMAIN" != "$DOMAIN" ]]; then
      wait_cert "$DOMAIN" "${VPN_IP:-$PUBLIC_IP}" || all_certs_ok=0
    fi
    wait_cert "$SUB_DOMAIN" "${SUB_IP:-$PUBLIC_IP}" || all_certs_ok=0
    if [[ -n "$WEB_DOMAIN" && "$WEB_DOMAIN" != "$DOMAIN" && "$WEB_DOMAIN" != "$SUB_DOMAIN" ]]; then
      wait_cert "$WEB_DOMAIN" "${SUB_IP:-$PUBLIC_IP}" || all_certs_ok=0
    fi
  fi
  CERT_OK=$all_certs_ok
  apply_firewall
  apply_ssh
  commit_migration_handoff

  local sub_prefix
  sub_prefix="$(admin setting sub.prefix 2>/dev/null || true)"
  echo
  pink "══════════════════════  vynel установлен: панель + нода  ══════════════════════"
  echo
  line "Версия" "$(vynel version 2>/dev/null | awk '{print $2}')"
  line "Сервер" "$PUBLIC_IP ($NAME${COUNTRY:+, $COUNTRY})"
  line "Нода (VPN)" "$DOMAIN:443 — $([[ $ok -eq 1 ]] && echo "работает" || echo "запускается — см. логи")"
  line "Сертификат" "$(cert_summary_text)"
  line "Сайт-заглушка" "https://$DOMAIN/"
  line "Подписки" "https://$SUB_DOMAIN${sub_prefix:-/s/}<токен>"
  line "Подключение других нод" "$([[ "$(gateway_port_spec "$GATEWAY_LISTEN")" != *:any ]] && echo "закрыто (только этот сервер)" || echo "порт $(gateway_port "$GATEWAY_LISTEN") открыт")"
  line "Данные" "$DATA  (бэкап: vynel admin backup)"
  echo
  print_security_block
  echo
  echo "  Пользователи — в панели: «Пользователи» → «+ Пользователь», ввести имя, скопировать ссылку."
  echo "  Внешний вид подписки и заголовки для приложений — в панели: «Подписка»."
  echo "  Из терминала:"
  line "  добавить" "vynel admin user add vasya"
  line "  ссылка подписки" "vynel admin user show vasya"
  line "  продлить" "vynel admin user extend vasya --months 1"
  line "  устройства (HWID)" "vynel admin user devices vasya [--rm ID]"
  line "  статистика" "vynel admin stats"
  echo
  print_common_commands
  echo
  echo "  Ссылку подписки откройте на телефоне — там QR-код и кнопки для приложений."
  echo "  Подробно: https://github.com/vyto4ka/vynel/blob/$REF/docs/INSTALL_GUIDE.md"
  echo
  print_web_block
  echo
  print_bot_block
}

# ================================================================== panel
do_panel() {
  detect_ip
  if [[ $WIZARD -eq 1 ]]; then
    preflight_ports
    echo
    green "Только панель: пользователи, подписки и веб-панель. VPN-ноды — на других серверах."
    echo "  Enter — оставить значение в скобках."
    echo
    ask PUBLIC_IP "Публичный IP сервера" "$PUBLIC_IP"
    ask_domain DOMAIN "Домен панели (A-запись на этот IP)" "$DOMAIN"
    if ask_yes "Отдельный домен для подписок? (не обязательно, одного домена достаточно)" n; then
      ask_domain SUB_DOMAIN "Домен подписок (A-запись на этот IP)" "$SUB_DOMAIN"
    else
      SUB_DOMAIN="$DOMAIN"
    fi
    default_email "$DOMAIN"
    ask EMAIL "Email для Let's Encrypt" "$EMAIL"
    ask ADMIN_LOGIN "Логин для веб-панели (пароль сгенерируется сам)" "$ADMIN_LOGIN"
    ask_bot_and_restore
    ask_security
    SUB_DOMAIN="${SUB_DOMAIN:-$DOMAIN}"
    echo
    echo "  Сервер:    $PUBLIC_IP, ноды подключаются на порт $(gateway_port "$GATEWAY_LISTEN")"
    echo "  Домен:     $DOMAIN (панель по секретному пути, сайт-заглушка)"
    echo "  Подписки:  https://$SUB_DOMAIN/s/…"
    echo "  Email:     ${EMAIL:-—}"
    echo "  Панель:    логин $ADMIN_LOGIN, пароль будет показан в конце"
    echo
    ask_yes "Устанавливаем?" y || die "отменено"
  fi
  inspect_backup
  [[ -n "$DOMAIN" ]] || { usage; die "--domain is required"; }
  [[ "$ADMIN_LOGIN" =~ ^[A-Za-z0-9_.@-]{1,64}$ ]] || die "the login may contain latin letters, digits and _ . - @"
  [[ "$(gateway_port_spec "$GATEWAY_LISTEN")" != *:any ]] && die "a panel without its own node needs the node port open (--gateway-listen :9443)"
  SUB_DOMAIN="${SUB_DOMAIN:-$DOMAIN}"
  FIREWALL="${FIREWALL:-on}"
  preflight_ports
  local panel_web="${WEB_DOMAIN:-$DOMAIN}"
  local dns_checks=("$panel_web")
  [[ "$SUB_DOMAIN" != "$panel_web" ]] && dns_checks+=("$SUB_DOMAIN")
  check_dns "${dns_checks[@]}"
  ensure_ntp
  ensure_packages "${BASE_PKGS[@]}"
  check_ports

  install_vynel
  install_nginx
  drop_temp_swap
  open_ports 80 443 "$(gateway_port "$GATEWAY_LISTEN")"

  restore_backup
  info "configuring the panel"
  admin setting sub.domain "$SUB_DOMAIN" >/dev/null
  if [[ "$panel_web" != "$SUB_DOMAIN" ]]; then
    admin setting web.domain "$panel_web" >/dev/null
  else
    admin setting web.domain "" >/dev/null
  fi
  default_email "$panel_web"
  [[ -n "$EMAIL" ]] && admin setting caddy.email "$EMAIL" >/dev/null
  admin setting install.command "$(script_command)" >/dev/null
  set_paths
  # A profile for the nodes to come: Reality self-steal, available to the default group.
  if ! awk 'NR>1 {print $2}' <<<"$(admin profile list 2>/dev/null || true)" | grep -qx Reality; then
    admin profile add --name Reality >/dev/null
  fi
  import_users
  setup_bot
  login_mode
  web_admin

  write_panel_unit ""
  start_unit vynel
  sleep 2
  local all_certs_ok=1
  CERT_FAIL_REASON=""
  wait_cert "$panel_web" || all_certs_ok=0
  if [[ "$SUB_DOMAIN" != "$panel_web" ]]; then
    wait_cert "$SUB_DOMAIN" || all_certs_ok=0
  fi
  CERT_OK=$all_certs_ok
  apply_firewall
  apply_ssh
  commit_migration_handoff

  echo
  pink "══════════════════════════  vynel установлен: панель  ══════════════════════════"
  echo
  line "Версия" "$(vynel version 2>/dev/null | awk '{print $2}')"
  line "Сервер" "$PUBLIC_IP"
  line "Сертификат" "$(cert_summary_text)"
  line "Сайт-заглушка" "https://$DOMAIN/"
  local sub_prefix
  sub_prefix="$(admin setting sub.prefix 2>/dev/null || true)"
  line "Подписки" "https://$SUB_DOMAIN${sub_prefix:-/s/}<токен>"
  line "Ноды подключаются" "$PUBLIC_IP:$(gateway_port "$GATEWAY_LISTEN")"
  line "Данные" "$DATA  (бэкап: vynel admin backup)"
  echo
  print_security_block
  echo
  pink "  Дальше: добавьте VPN-ноду"
  echo "  1. В панели: «Ноды» → «Добавить сервер» → название, страна, домен ноды (A-запись на IP нового сервера)."
  echo "  2. Панель покажет команду вида:"
  echo "       $(script_command) --mode node --token vyn1.…"
  echo "  3. Выполните её на новом сервере под root. Чеклист в панели отметит каждый шаг сам."
  echo "  4. «Пользователи» → «+ Пользователь» → скопировать ссылку подписки."
  echo
  print_common_commands
  echo
  print_web_block
  echo
  print_bot_block
}

# ================================================================== node
do_node() (
  detect_ip
  local joined=0
  [[ -f "$NODE_DATA/node.crt" ]] && joined=1
  if [[ $WIZARD -eq 1 && -z "$TOKEN" && $joined -eq 0 ]]; then
    preflight_ports
    echo
    green "VPN-нода для существующей панели"
    echo "  Токен выдаёт панель: «Ноды» → «Добавить сервер» (или «Новый токен» у ноды)."
    echo
    ask TOKEN "Токен (vyn1.…)" ""
    ask_security
  fi
  FIREWALL="${FIREWALL:-on}"
  TOKEN="$(printf '%s' "$TOKEN" | tr -d '[:space:]')"
  if [[ $joined -eq 0 ]]; then
    [[ "$TOKEN" == vyn1.* ]] || die "a join token from the panel is required (--token vyn1.…)"
  fi
  preflight_ports
  ensure_ntp
  ensure_packages "${BASE_PKGS[@]}"

  local stage was_active=0 was_enabled=0 stop_attempted=0 swapping=0 writing_unit=0 committed=0 new_join=0 f
  local files=(node.key ca.crt panel.json node.crt)
  mkdir -p -m 700 -- "$NODE_DATA"
  stage="$(mktemp -d -- "$NODE_DATA/.join.XXXXXX")"
  node_install_exit() {
    local rc=$? recovered=1
    drop_temp_swap || red "  could not remove temporary swap /swapfile-vynel"
    if [[ $rc -ne 0 && $committed -eq 0 ]]; then
      if [[ $writing_unit -eq 1 ]]; then
        systemctl stop vynel-node || recovered=0
        if [[ $was_enabled -eq 0 ]]; then systemctl disable vynel-node || recovered=0; fi
        if [[ -f "$stage/unit" ]]; then
          cp -p -- "$stage/unit" "$NODE_UNIT" || recovered=0
        else
          rm -f -- "$NODE_UNIT" || recovered=0
        fi
        systemctl daemon-reload || recovered=0
      fi
      if [[ $swapping -eq 1 ]]; then
        for f in "${files[@]}"; do
          if [[ -f "$stage/old/$f" ]]; then
            cp -p -- "$stage/old/$f" "$NODE_DATA/$f" || recovered=0
          else
            rm -f -- "$NODE_DATA/$f" || recovered=0
          fi
        done
      fi
      if [[ $VYNEL_CHANGED -eq 1 && -x "$VYNEL_BIN.prev" && $NODE_INSTALLED -eq 1 ]]; then
        install_vynel_binary "$VYNEL_BIN.prev" "$VYNEL_BIN" || recovered=0
      fi
      if [[ $was_active -eq 1 && $stop_attempted -eq 1 && $recovered -eq 1 ]]; then
        systemctl start vynel-node && wait_active vynel-node 30 || recovered=0
      fi
    fi
    if [[ $recovered -eq 0 ]]; then
      red "  could not restore the previous node setup; copies kept in $stage"
    elif [[ $rc -ne 0 && $committed -eq 0 && $new_join -eq 1 ]]; then
      red "  the panel has issued new credentials; recovery copies kept in $stage"
    else
      rm -rf -- "$stage"
    fi
    exit "$rc"
  }
  trap node_install_exit EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  if systemctl is-active --quiet vynel-node; then was_active=1; fi
  if systemctl is-enabled --quiet vynel-node; then was_enabled=1; fi
  if [[ -f "$NODE_UNIT" ]]; then cp -p -- "$NODE_UNIT" "$stage/unit"; fi

  install_vynel
  install_xray
  if [[ "$MODE" == node-manual ]]; then
    # Manual node: nginx, certificates, sysctl and the firewall are the admin's.
    info "manual node: nginx, certificates and the firewall are not set up"
  else
    install_nginx
  fi
  drop_temp_swap
  if [[ "$MODE" != node-manual ]]; then
    open_ports 80 443 443/udp
    stop_attempted=1
    check_ports
  fi

  if [[ -n "$TOKEN" ]]; then
    mkdir "$stage/old"
    for f in "${files[@]}"; do
      if [[ -e "$NODE_DATA/$f" ]]; then cp -p -- "$NODE_DATA/$f" "$stage/old/$f"; fi
    done
    info "joining the panel"
    detect_country
    vynel node join --data-dir "$stage/new" ${COUNTRY:+--country "$COUNTRY"} "$TOKEN" || die "не удалось подключить ноду к панели (см. причину выше)"
    new_join=1
    for f in "${files[@]}"; do [[ -s "$stage/new/$f" ]] || die "node registration did not return $f"; done
    local cert_pub key_pub
    cert_pub="$(openssl x509 -in "$stage/new/node.crt" -noout -pubkey)"
    key_pub="$(openssl pkey -in "$stage/new/node.key" -pubout)"
    [[ -n "$cert_pub" && "$cert_pub" == "$key_pub" ]] || die "node certificate does not match its key"
    openssl verify -CAfile "$stage/new/ca.crt" "$stage/new/node.crt" >/dev/null
  fi

  if [[ "$MODE" == node-manual && $was_active -eq 1 ]]; then
    stop_attempted=1
    systemctl stop vynel-node
  fi
  if [[ -n "$TOKEN" ]]; then
    cp -a -- "$stage/new" "$stage/activate"
    swapping=1
    for f in "${files[@]}"; do mv -fT -- "$stage/activate/$f" "$NODE_DATA/$f"; done
  fi
  local node_start
  node_start="$(date +%s)"
  writing_unit=1
  write_node_unit
  start_unit vynel-node
  info "starting the node"
  wait_active vynel-node 30 ready || die "vynel-node did not start: journalctl -u vynel-node -e"
  committed=1
  local node_log="" node_warn=""
  node_log="$(journalctl -u vynel-node --since "@$node_start" -n 25 -o cat --no-pager 2>/dev/null || true)"
  if [[ "$node_log" != *"connected to panel"* ]]; then
    node_warn="$(grep -E 'panel session ended|rejected this node|connection refused|tls:|x509:|context deadline exceeded|Unavailable' <<<"$node_log" | tail -1 || true)"
    if [[ -n "$node_warn" ]]; then
      red "  Предупреждение: нода запущена, но ещё не подключилась к панели:"
      echo "    $node_warn"
      red "  Проверьте доступность порта шлюза панели (9443) и логи: journalctl -u vynel-node -e"
    fi
  fi
  if [[ "$MODE" != node-manual ]]; then
    apply_firewall
    apply_ssh
  fi

  echo
  pink "══════════════════════════  vynel установлен: нода  ══════════════════════════"
  echo
  line "Версия" "$(vynel version 2>/dev/null | awk '{print $2}')"
  line "Сервер" "$PUBLIC_IP"
  line "Служба" "запущена"
  line "Данные" "$NODE_DATA"
  echo
  print_security_block
  echo
  if [[ "$MODE" == node-manual ]]; then
    echo "  Ручная нода: панель управляет только конфигом Xray. nginx, сертификаты, sysctl"
    echo "  и файрвол настраиваются вручную — панель их не трогает."
  else
    echo "  Нода получает настройки от панели сама: домен, ключи Reality, пользователей."
    echo "  Проверьте в панели: «Ноды» — через минуту состояние «работает»."
  fi
  echo
  line "  интерактивное меню" "vynel"
  line "  логи" "journalctl -u vynel-node -f"
  line "  перезапуск" "systemctl restart vynel-node"
  line "  панель переехала" "vynel node set-panel НОВЫЙ_IP:9443"
  line "  ещё один IP" "vynel net add-ip 203.0.113.12"
  line "  обновить" "vynel update"
  echo
)

# ================================================================== update
# wait_active UNIT SECONDS [ready]: the unit is active and stays up (a crash loop would flip it back).
wait_active() {
  local start=$SECONDS deadline=$((SECONDS + $2)) before after socket pid
  while (( SECONDS < deadline )); do
    sleep 1
    if [[ "$(systemctl is-active "$1" 2>/dev/null)" == active ]] && (( SECONDS - start >= 4 )); then
      before="$(systemctl show -p MainPID --value "$1")" || continue
      sleep 2
      after="$(systemctl show -p MainPID --value "$1")" || continue
      [[ "$before" =~ ^[1-9][0-9]*$ && "$before" == "$after" && "$(systemctl is-active "$1" 2>/dev/null)" == active ]] || continue
      # Rollback may start a version that predates the readiness socket.
      [[ -n "${3:-}" ]] || return 0
      case "$1:$3" in
        vynel:ready) socket="$DATA/vynel.ready.sock" ;;
        vynel-node:ready) socket="$NODE_DATA/vynel-node.ready.sock" ;;
        *) return 1 ;;
      esac
      pid="$(curl --noproxy '*' -fsS --max-time 1 --unix-socket "$socket" http://localhost/ 2>/dev/null)" || continue
      [[ "$pid" == "$after" ]] && return 0
    fi
  done
  return 1
}

# backup_before_update: the panel's database and CA before anything changes
# (/var/lib/vynel/backups, the bot keeps its nightly ones there too).
backup_before_update() {
  [[ $PANEL_INSTALLED -eq 1 ]] || return 0
  info "создание бэкапа перед обновлением"
  local dir="$DATA/backups"
  mkdir -p "$dir"
  UPDATE_BACKUP="$dir/pre-update-$(date +%Y%m%d-%H%M%S)-$$.tar.gz"
  "$VYNEL_BIN" admin --data-dir "$DATA" backup --out "$UPDATE_BACKUP" ||
    die "could not back up the panel before the update"
}

# update_unit_cgroup [FILE]: true when FILE lists vynel-update.service.
update_unit_cgroup() {
  local f="${1:-/proc/self/cgroup}"
  [[ -r "$f" ]] && grep -qE '(^|:|/)vynel-update\.service($|/)' "$f"
}

# has_ancestor_pid TARGET: true when this installer (or any ancestor above PID 1) has PID TARGET.
has_ancestor_pid() {
  local target="$1" pid="${BASHPID:-$$}" ppid
  [[ "$target" =~ ^[1-9][0-9]*$ && "$target" -gt 1 ]] || return 1
  [[ "$target" == "$PPID" ]] && return 0
  while [[ "$pid" =~ ^[1-9][0-9]*$ && "$pid" -gt 1 ]]; do
    [[ "$pid" == "$target" ]] && return 0
    ppid="$(awk '$1=="PPid:" {print $2; exit}' "/proc/$pid/status" 2>/dev/null || true)"
    [[ -n "$ppid" && "$ppid" != "$pid" ]] || break
    pid="$ppid"
  done
  return 1
}

do_update() (
  local lock_file="$INSTALL_ENV.lock"
  mkdir -p "$(dirname "$lock_file")"
  if [[ "$lock_file" -ef /proc/self/fd/3 ]]; then
    flock -n 3 || die "an update is already running"
  else
    (umask 077; : >>"$lock_file")
    exec 3<>"$lock_file"
    flock -n 3 || die "an update is already running"
    # Older workers start this script without passing the lock on fd 3.
    # Allow taking the lock only when this process runs inside the active vynel-update unit.
    if systemctl is-active --quiet vynel-update && ! update_unit_cgroup; then
      local worker_pid
      worker_pid="$(systemctl show -p MainPID --value vynel-update)" || die "cannot identify the active vynel-update process"
      has_ancestor_pid "$worker_pid" || die "an update is already running"
    fi
  fi
  load_update_source
  configure_release
  echo "  installed: $(installed_text) · $(vynel version 2>/dev/null || echo '?')"
  if [[ $WIZARD -eq 1 ]]; then
    ask_yes "Обновить vynel, Xray и nginx? Данные сохранятся" y || die "отменено"
  fi
  local stage xray_stage="" db_stage="" UPDATE_BACKUP="" switched=0 xray_switched=0 units_changed=0
  local restarting=0 db_maybe_changed=0 committed=0 u uf
  local units=() stopped=() db_files=(panel.db panel.db-wal panel.db-shm panel.db-journal) f failed_data
  stage="$(mktemp -d -- "$(dirname "$VYNEL_BIN")/.vynel-update.XXXXXX")"
  update_exit() {
    local rc=$? recovered=1
    drop_temp_swap || red "  could not remove temporary swap /swapfile-vynel"
    if [[ $rc -ne 0 && $committed -eq 0 ]]; then
      if [[ $restarting -eq 1 ]]; then
        red "  rolling back the update"
        for u in "${units[@]}"; do systemctl stop "$u" || recovered=0; done
      fi
      if [[ $switched -eq 1 ]]; then
        mv -fT -- "$stage/previous" "$VYNEL_BIN" || recovered=0
      fi
      if [[ $xray_switched -eq 1 ]]; then
        if [[ ! -d "$xray_stage/new" && ( -e "$XRAY_DIR" || -L "$XRAY_DIR" ) ]]; then
          mv -T -- "$XRAY_DIR" "$xray_stage/failed" || recovered=0
        fi
        if [[ -e "$xray_stage/previous" || -L "$xray_stage/previous" ]]; then
          mv -T -- "$xray_stage/previous" "$XRAY_DIR" || recovered=0
        fi
        if [[ -e "$stage/xray-link.previous" || -L "$stage/xray-link.previous" ]]; then
          mv -fT -- "$stage/xray-link.previous" "$XRAY_LINK" || recovered=0
        elif [[ ! -L "$stage/xray-link" ]]; then
          rm -f -- "$XRAY_LINK" || recovered=0
        fi
      fi
      if [[ $units_changed -eq 1 ]]; then
        for uf in "$PANEL_UNIT" "$NODE_UNIT"; do
          if [[ -f "$stage/${uf##*/}" ]]; then cp -p -- "$stage/${uf##*/}" "$uf" || recovered=0; fi
        done
        systemctl daemon-reload || recovered=0
      fi
      if [[ $db_maybe_changed -eq 1 && $recovered -eq 1 ]]; then
        if failed_data="$(mktemp -d -- "$DATA/.before-update.XXXXXX")"; then
          for f in "${db_files[@]}"; do
            if [[ -e "$DATA/$f" ]]; then mv -T -- "$DATA/$f" "$failed_data/$f" || { recovered=0; break; }; fi
            if [[ -e "$db_stage/before/$f" ]]; then
              mv -T -- "$db_stage/before/$f" "$DATA/$f" || { recovered=0; break; }
            fi
          done
          red "  database from the failed start kept in $failed_data"
        else
          recovered=0
        fi
      fi
      if [[ $recovered -eq 1 ]]; then
        for u in "${stopped[@]}"; do
          systemctl start "$u" && wait_active "$u" 30 || recovered=0
        done
      fi
    fi
    if [[ $recovered -eq 1 ]]; then
      rm -rf -- "$stage"
      if [[ -n "$xray_stage" ]]; then rm -rf -- "$xray_stage"; fi
      if [[ -n "$db_stage" ]]; then rm -rf -- "$db_stage"; fi
    else
      red "  rollback incomplete; recovery copies kept in $stage $xray_stage $db_stage $UPDATE_BACKUP"
    fi
    exit "$rc"
  }
  trap update_exit EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  ensure_ntp
  ensure_packages "${BASE_PKGS[@]}"
  VYNEL_TARGET="$stage/new"
  install_vynel
  # nginx replaces Caddy: the new agent switches as soon as it runs; Caddy's binary and
  # certificates stay for a rollback to the previous vynel.
  if [[ $PANEL_INSTALLED -eq 1 || "$(installed_node_mode)" != node-manual ]]; then
    install_nginx
  fi
  if [[ $PANEL_WITH_NODE -eq 1 || $NODE_INSTALLED -eq 1 ]]; then
    mkdir -p -- "$(dirname "$XRAY_DIR")"
    xray_stage="$(mktemp -d -- "$(dirname "$XRAY_DIR")/.vynel-update.XXXXXX")"
    mkdir -- "$xray_stage/new"
    if [[ -d "$XRAY_DIR" ]]; then cp -a -- "$XRAY_DIR/." "$xray_stage/new/"; fi
    XRAY_DIR="$xray_stage/new" XRAY_LINK="$stage/xray-check" install_xray force
    if [[ -e "$XRAY_LINK" || -L "$XRAY_LINK" ]]; then cp -a -- "$XRAY_LINK" "$stage/xray-link.previous"; fi
    ln -s -- "$XRAY_DIR/xray" "$stage/xray-link"
  fi
  drop_temp_swap

  [[ $PANEL_INSTALLED -eq 1 ]] && units+=(vynel)
  [[ $NODE_INSTALLED -eq 1 ]] && units+=(vynel-node)
  for u in "${units[@]}"; do
    if systemctl is-active --quiet "$u"; then stopped+=("$u"); fi
    systemctl stop "$u"
  done
  backup_before_update
  if [[ $VYNEL_CHANGED -eq 1 ]]; then
    if [[ $PANEL_INSTALLED -eq 1 ]]; then
      # The durable backup can be encrypted; keep the rollback database beside the live one.
      db_stage="$(mktemp -d -- "$DATA/.update.XXXXXX")"
      mkdir -- "$db_stage/before" "$db_stage/probe"
      for f in "${db_files[@]}"; do
        if [[ -e "$DATA/$f" ]]; then cp -p -- "$DATA/$f" "$db_stage/before/$f"; fi
      done
      [[ -s "$db_stage/before/panel.db" ]] || die "could not snapshot the stopped panel database"
      cp -a -- "$db_stage/before/." "$db_stage/probe/"
      "$VYNEL_TARGET" admin --data-dir "$db_stage/probe" setting install.command >/dev/null ||
        die "the new version could not open a copy of the panel data"
      rm -rf -- "$db_stage/probe"
    fi
    cp -p -- "$VYNEL_BIN" "$stage/previous"
    switched=1
    install_vynel_binary "$VYNEL_TARGET" "$VYNEL_BIN" || die "could not switch to the new vynel binary"
  fi
  if [[ -n "$xray_stage" ]]; then
    xray_switched=1
    if [[ -e "$XRAY_DIR" || -L "$XRAY_DIR" ]]; then
      mv -T -- "$XRAY_DIR" "$xray_stage/previous"
    fi
    mv -T -- "$xray_stage/new" "$XRAY_DIR"
    mv -fT -- "$stage/xray-link" "$XRAY_LINK"
  fi
  for uf in "$PANEL_UNIT" "$NODE_UNIT"; do
    if [[ -f "$uf" ]] && ! grep -q 'time-sync\.target' "$uf"; then
      cp -p -- "$uf" "$stage/${uf##*/}"
      units_changed=1
      sed -i -e 's/^After=network-online\.target$/After=network-online.target time-sync.target/' \
             -e 's/^Wants=network-online\.target$/Wants=network-online.target time-sync.target/' "$uf"
    fi
  done
  if [[ $units_changed -eq 1 ]]; then systemctl daemon-reload; fi

  restarting=1
  local readiness=()
  if [[ "$("$VYNEL_BIN" version --readiness-protocol 2>/dev/null || true)" == 1 ]]; then
    readiness=(ready)
  fi
  for u in "${units[@]}"; do
    info "starting $u"
    if [[ "$u" == vynel && $switched -eq 1 ]]; then db_maybe_changed=1; fi
    if ! systemctl start "$u" || ! wait_active "$u" 30 "${readiness[@]}"; then
      journalctl -u "$u" -n 15 --no-pager 2>/dev/null | sed 's/^/    /' || true
      die "$u did not start: journalctl -u $u -n 50"
    fi
    green "  ✓ $u active"
  done
  if [[ -z "$LOCAL_BIN" || ! -f "$INSTALL_ENV" ]]; then save_install_env; fi
  committed=1
  if [[ $PANEL_INSTALLED -eq 1 && -z "$LOCAL_BIN" ]] &&
     ! admin setting install.command "$(script_command)" >/dev/null; then
    red "  vynel updated, but could not refresh the installer command for new nodes"
  fi
  echo
  pink "══════════════════════════  vynel обновлён  ══════════════════════════"
  echo
  line "Версия" "$(vynel version 2>/dev/null | awk '{print $2}')"
  line "Xray" "$(xray version 2>/dev/null | head -1 | awk '{print $2}' || echo —)"
  line "nginx" "$(nginx -v 2>&1 | sed 's|^nginx version: nginx/||' || echo —)"
  if [[ $PANEL_INSTALLED -eq 1 ]]; then
    line "Панель" "$(systemctl is-active vynel 2>/dev/null || true)"
    WEB_URL="$(admin web 2>/dev/null | awk '$1=="url" {print $2}' || true)"
    line "Адрес панели" "$WEB_URL"
  fi
  [[ $NODE_INSTALLED -eq 1 ]] && line "Нода" "$(systemctl is-active vynel-node 2>/dev/null || true)"
  apply_firewall
  apply_ssh
  echo
  print_security_block
  echo
)

# ================================================================== harden
do_harden() {
  detect_ip
  echo "  installed: $(installed_text) · $(vynel version 2>/dev/null || echo '?')"
  if [[ $WIZARD -eq 1 ]]; then
    ask_security
    if [[ "$(ssh_ports)" != 22 && -z "$SSH_PORT" ]]; then
      local cur
      cur="$(ssh_ports)"
      if [[ "$cur" == *" "* ]] && ask_yes "SSH слушает несколько портов ($cur). Оставить один?" y; then
        ask SSH_PORT "Какой оставить" "${cur##* }"
      fi
    fi
  fi
  [[ -n "$FIREWALL$SSH_KEYS_ONLY$SSH_PORT" ]] || FIREWALL=on
  # --ssh-port with the current second port: just close the others.
  if [[ -n "$SSH_PORT" && "$SSH_PORT" != random && " $(ssh_ports) " == *" $SSH_PORT "* ]]; then
    info "SSH: keeping only port $SSH_PORT"
    write_sshd "$SSH_PORT" && SSH_NOTE="порт $SSH_PORT"
    SSH_PORT=""
  fi
  disable_sctp_autoload
  apply_firewall
  apply_ssh
  echo
  pink "══════════════════════════  сервер защищён  ══════════════════════════"
  echo
  print_security_block
  echo
  line "  что открыто" "vynel firewall status"
  line "  открыть порт" "vynel firewall allow 8080"
  line "  белый список" "vynel firewall trust IP"
  line "  снять блокировку" "vynel firewall unblock IP"
  line "  выключить" "vynel firewall off"
  echo
}

# ================================================================== the form
SETUP_DIR=""
cleanup_setup_dir() {
  cleanup_migrate_tmp
  drop_temp_swap || red "  could not remove temporary swap /swapfile-vynel"
  if [[ -n "$SETUP_DIR" ]]; then
    rm -rf "$SETUP_DIR"
  fi
}
trap cleanup_setup_dir EXIT

# valid_shell_out FILE: checks that FILE is non-empty and holds only single-quoted VAR='...' lines
# produced by internal/setup Answers.Shell.
valid_shell_out() {
  local q="'"
  [[ -s "$1" ]] && ! grep -qvE "^[A-Z][A-Z0-9_]*=(${q}[^${q}]*${q})(\\\\${q}(${q}[^${q}]*${q}))*$" "$1"
}

# setup_binary: a vynel that has the form — --binary when given, else this release's binary
# (reusing /usr/local/bin/vynel when its checksum already matches, or falling back to it offline).
setup_binary() {
  if [[ -n "$LOCAL_BIN" ]]; then
    [[ -f "$LOCAL_BIN" ]] || die "--binary: no such file: $LOCAL_BIN"
    chmod 755 "$LOCAL_BIN" 2>/dev/null || true
    if "$LOCAL_BIN" setup-tui --help >/dev/null 2>&1; then
      SETUP_BIN="$LOCAL_BIN"
      return 0
    fi
    return 1
  fi
  local dir want have
  dir="$(mktemp -d /tmp/vynel-setup.XXXXXX)"
  SETUP_DIR="$dir"
  if release_sums "$dir"; then
    want="$(awk -v f="vynel-linux-$GOARCH" '$2 == f {print $1}' "$dir/SHA256SUMS")"
    have="$(sha256sum /usr/local/bin/vynel 2>/dev/null | awk '{print $1}' || true)"
    if [[ -n "$want" && "$have" == "$want" ]] && /usr/local/bin/vynel setup-tui --help >/dev/null 2>&1; then
      rm -rf "$dir"
      SETUP_DIR=""
      SETUP_BIN=/usr/local/bin/vynel
      return 0
    fi
    info "downloading vynel for the setup form"
    if release_binary "$dir" && "$dir/vynel" setup-tui --help >/dev/null 2>&1; then
      SETUP_BIN="$dir/vynel"
      return 0
    fi
  fi
  rm -rf "$dir"
  SETUP_DIR=""
  if [[ -x /usr/local/bin/vynel ]] && /usr/local/bin/vynel setup-tui --help >/dev/null 2>&1; then
    SETUP_BIN=/usr/local/bin/vynel
    return 0
  fi
  return 1
}

# run_tui: the form; its answers become the flags of an unattended run.
run_tui() {
  setup_binary || return 1
  detect_ip
  detect_country
  local installed="" version="" out rc=0 gateway="$GATEWAY_LISTEN"
  [[ $PANEL_WITH_NODE -eq 1 ]] && installed=aio
  [[ $PANEL_WITH_NODE -eq 0 && $PANEL_INSTALLED -eq 1 ]] && installed=panel
  [[ $NODE_INSTALLED -eq 1 ]] && installed="$(installed_node_mode)"
  [[ -n "$installed" ]] && version="$(vynel version 2>/dev/null || true)"
  out="$(mktemp)"
  clear_screen
  "$SETUP_BIN" setup-tui --out "$out" --installed "$installed" --version "$version" \
    --public-ip "$PUBLIC_IP" --country "$COUNTRY" --domain "$DOMAIN" --email "$EMAIL" --token "$TOKEN" \
    --restore "$RESTORE" --migrate-from "$MIGRATE_FROM" --state "$STATE_FILE" </dev/tty >/dev/tty 2>/dev/tty || rc=$?
  if [[ $rc -eq 2 ]]; then rm -f "$out"; die "отменено"; fi
  if [[ $rc -eq 3 ]]; then rm -f "$out"; return 1; fi
  if [[ $rc -ne 0 ]]; then rm -f "$out"; exit "$rc"; fi
  if ! valid_shell_out "$out"; then
    rm -f "$out"
    die "setup form returned invalid configuration"
  fi
  # shellcheck disable=SC1090
  source "$out"
  rm -f "$out"
  [[ $GATEWAY_SET -eq 1 ]] && GATEWAY_LISTEN="$gateway"
  [[ -n "${BACKUP_PASSWORD:-}" ]] && export VYNEL_BACKUP_PASSWORD="$BACKUP_PASSWORD"
  TUI=1 ASSUME_YES=1 WIZARD=0
  [[ -z "$SUB_DOMAIN" ]] && SUB_DOMAIN="$DOMAIN"
  [[ "$MANUAL" == 1 ]] && MODE=node-manual
  check_mode
}

if [[ "$MODE" == tui ]]; then
  if ! run_tui; then
    red "  the setup form is not available here, using plain questions"
    MODE=""
    bash_menu
    check_mode
  fi
fi

if [[ "$MODE" == restore ]]; then
  if [[ -n "$MIGRATE_FROM" ]]; then
    if [[ $WIZARD -eq 1 ]]; then
      preflight_system
      ask_security
      WIZARD=0
    fi
    detect_ip
    pull_migration
    inspect_backup
    ask_restore_domains
    check_mode
    green "  Снимок прочитан: режим $MODE, домен ${DOMAIN:-—}, подписки ${SUB_DOMAIN:-$DOMAIN}"
  else
    if [[ $WIZARD -eq 1 && -z "$RESTORE" ]]; then
      preflight_system
      echo
      green "Восстановление и переезд из бэкапа (1 в 1)"
      ask RESTORE "Путь к файлу бэкапа (.tar.gz или .age)" ""
      [[ -n "$RESTORE" ]] || die "путь к файлу бэкапа не указан"
      ask_security
      WIZARD=0
    fi
    detect_ip
    inspect_backup
    check_mode
    green "  Бэкап прочитан: режим $MODE, домен ${DOMAIN:-—}, подписки ${SUB_DOMAIN:-$DOMAIN}"
  fi
elif [[ -n "$MIGRATE_FROM" ]]; then
  detect_ip
  pull_migration
  inspect_backup
  ask_restore_domains
elif [[ -n "$RESTORE" ]]; then
  inspect_backup
fi

case "$MODE" in
  uninstall) do_uninstall ;;
  aio) do_aio ;;
  panel) do_panel ;;
  node) do_node ;;
  node-manual) do_node ;;
  update) do_update ;;
  harden) do_harden ;;
esac
# A local trial binary keeps any saved channel.
if [[ "$MODE" == aio || "$MODE" == panel || "$MODE" == node || "$MODE" == node-manual ]]; then
  if [[ -z "$LOCAL_BIN" || ! -f "$INSTALL_ENV" ]]; then save_install_env; fi
fi
rm -f "$STATE_FILE"
