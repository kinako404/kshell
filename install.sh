#!/usr/bin/env bash
# kshell 一键安装脚本 / one-click installer
#
#   curl -fsSL https://raw.githubusercontent.com/kinako404/kshell/main/install.sh | sudo bash
#
#   sudo bash install.sh [install] [docker|systemd]   安装或升级（默认），不写方式就会问 / install or upgrade
#   sudo bash install.sh upgrade                      只升级，配置不变 / upgrade, keep the settings
#   sudo bash install.sh passwd                       改登录密码 / change the login password
#   sudo bash install.sh unlock|reset-2fa|reset-access 本机恢复 / local recovery
#   sudo bash install.sh uninstall [--purge]          卸载，--purge 连数据一起删 / remove (--purge also deletes data)
#
# 无人值守 / non-interactive:
#   KSHELL_MODE=docker|systemd  KSHELL_ADDR=127.0.0.1:8096  KSHELL_PASSWORD=...  KSHELL_VERSION=v0.1.0
#   KSHELL_TRUST_PROXY=10.0.0.1,cloudflare  反向代理不在本机、或前面有 Cloudflare 时用 / proxy on another host, Cloudflare
#   KSHELL_USER=kshell   systemd 方式用哪个用户运行 / the user the systemd service runs as

set -euo pipefail

REPO="${KSHELL_REPO:-kinako404/kshell}"
IMAGE="${KSHELL_IMAGE:-ghcr.io/$REPO}"
NAME="kshell"
BIN_DIR="/opt/kshell"
BIN="$BIN_DIR/kshell"
ENV_FILE="/etc/kshell/kshell.env"
DATA_DIR="/var/lib/kshell"
UNIT="/etc/systemd/system/$NAME.service"
DEFAULT_ADDR="127.0.0.1:8096"

if [ -t 1 ]; then
  C_OK=$'\033[32m' C_WARN=$'\033[33m' C_ERR=$'\033[31m' C_DIM=$'\033[2m' C_END=$'\033[0m'
else
  C_OK='' C_WARN='' C_ERR='' C_DIM='' C_END=''
fi
info() { printf '%s==>%s %s\n' "$C_OK" "$C_END" "$*"; }
warn() { printf '%s[!]%s %s\n' "$C_WARN" "$C_END" "$*" >&2; }
die()  { printf '%s[x]%s %s\n' "$C_ERR" "$C_END" "$*" >&2; exit 1; }

# 脚本可能是通过管道交给 bash 的，所以从终端读输入
have_tty() { [ -r /dev/tty ] && [ -w /dev/tty ] && (: < /dev/tty) 2>/dev/null; }
ask() {        # ask "提示" 默认值
  local reply=""
  have_tty || { printf '%s' "$2"; return; }
  printf '%s' "$1" > /dev/tty
  IFS= read -r reply < /dev/tty || true
  printf '%s' "${reply:-$2}"
}
ask_secret() { # 输入不显示在屏幕上
  local reply=""
  have_tty || return 0
  printf '%s' "$1" > /dev/tty
  IFS= read -rs reply < /dev/tty || true
  printf '\n' > /dev/tty
  printf '%s' "$reply"
}

need_root() { [ "$(id -u)" -eq 0 ] || die "请用 root 运行 / please run as root (sudo)"; }

check_system() {
  [ "$(uname -s)" = "Linux" ] || die "只支持 Linux / Linux only"
  case "$(uname -m)" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) die "不支持的架构 / unsupported architecture: $(uname -m)" ;;
  esac
  command -v curl >/dev/null 2>&1 || die "需要 curl / curl is required"
}

has_systemd() { command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; }
has_docker() { command -v docker >/dev/null 2>&1; }

env_get() { if [ -f "$ENV_FILE" ]; then sed -n "s/^$1=//p" "$ENV_FILE" | tail -n1; fi; }

# load_settings：环境变量优先，其次是上次安装时的设置
load_settings() {
  MODE="${1:-${KSHELL_MODE:-$(env_get KSHELL_MODE)}}"
  ADDR="${KSHELL_ADDR:-$(env_get KSHELL_ADDR)}"
  TRUST_PROXY="${KSHELL_TRUST_PROXY:-$(env_get KSHELL_TRUST_PROXY)}"
  case "$TRUST_PROXY" in *[!0-9A-Za-z.:/,]*) die "KSHELL_TRUST_PROXY 用逗号隔开，不要有空格 / comma separated, no spaces: $TRUST_PROXY" ;; esac
  RUN_USER="${KSHELL_USER:-$(env_get KSHELL_USER)}"
  RUN_USER="${RUN_USER:-kshell}"
}

choose_mode() {
  if [ -z "$MODE" ]; then
    local def=1 pick
    has_systemd || def=2
    pick="$(ask "安装方式 / install with:
  1) systemd   直接装在系统里 / native service
  2) docker    容器，自带 omp / container with omp built in
选择 / choose [$def]: " "$def")"
    case "$pick" in
      1|systemd|systemctl) MODE=systemd ;;
      2|docker) MODE=docker ;;
      *) die "没有这个选项 / no such option: $pick" ;;
    esac
  fi
  case "$MODE" in
    docker) ;;
    systemd|systemctl) MODE=systemd ;;
    *) die "KSHELL_MODE 只能是 docker 或 systemd / must be docker or systemd: $MODE" ;;
  esac
}

check_mode() {
  if [ "$MODE" = systemd ]; then
    has_systemd || die "这台机器没有 systemd，改用 docker 方式 / systemd is not available, use docker"
    command -v sha256sum >/dev/null 2>&1 || die "需要 sha256sum (coreutils)"
    command -v runuser >/dev/null 2>&1 || die "需要 runuser (util-linux)"
    if [ "$RUN_USER" != kshell ]; then
      id "$RUN_USER" >/dev/null 2>&1 || die "没有这个用户 / no such user: $RUN_USER"
    fi
    return
  fi
  if ! has_docker; then
    case "$(ask '没有找到 docker，用官方脚本 get.docker.com 安装？/ docker not found, install it from get.docker.com? [y/N]: ' n)" in
      y|Y|yes) curl -fsSL https://get.docker.com | sh ;;
      *) die "先装好 docker 再运行 / install docker first" ;;
    esac
  fi
  docker info >/dev/null 2>&1 || die "docker 没在运行 / the docker daemon is not running"
}

image_ref() { printf '%s:%s' "$IMAGE" "${KSHELL_VERSION:-latest}"; }

fetch_image() {
  [ -n "${KSHELL_SKIP_PULL:-}" ] && return
  info "下载镜像 / pulling $(image_ref)"
  docker pull "$(image_ref)" || die "下载镜像失败 / docker pull failed"
}

# 下载程序，和发布页的 SHA256SUMS 核对后再装
fetch_binary() {
  local url tmp file="kshell-linux-$ARCH"
  if [ -n "${KSHELL_VERSION:-}" ]; then
    url="https://github.com/$REPO/releases/download/$KSHELL_VERSION"
  else
    url="https://github.com/$REPO/releases/latest/download"
  fi
  tmp="$(mktemp -d)"
  info "下载 / downloading $file ($url)"
  if ! curl -fL --retry 3 --progress-bar -o "$tmp/$file" "$url/$file" \
    || ! curl -fsSL --retry 3 -o "$tmp/SHA256SUMS" "$url/SHA256SUMS"; then
    rm -rf "$tmp"; die "下载失败 / download failed: $url"
  fi
  if ! (cd "$tmp" && grep " $file\$" SHA256SUMS | sha256sum -c --status); then
    rm -rf "$tmp"; die "SHA-256 校验失败 / checksum mismatch"
  fi
  install -d -m 755 "$BIN_DIR"
  install -m 755 "$tmp/$file" "$BIN.new"
  mv -f "$BIN.new" "$BIN"
  rm -rf "$tmp"
}

fetch() { if [ "$MODE" = docker ]; then fetch_image; else fetch_binary; fi; }

# 换安装方式时数据目录是同一个，只改归属
prepare_data() {
  local owner=root
  if [ "$MODE" = systemd ]; then
    owner="$RUN_USER"
    if ! id "$owner" >/dev/null 2>&1; then
      useradd --system --user-group --home-dir "$DATA_DIR" --shell /usr/sbin/nologin "$owner"
      info "已创建系统用户 / created system user: $owner"
    fi
  fi
  install -d -m 700 "$DATA_DIR"
  chown -R "$owner:$(id -gn "$owner")" "$DATA_DIR"
}

# cli 运行 kshell 的子命令，用的是正式的数据目录
cli() {
  if [ "$MODE" = docker ]; then
    docker run --rm -i -v "$DATA_DIR:/data" "$(image_ref)" "$@"
  else
    runuser -u "$RUN_USER" -- "$BIN" -data "$DATA_DIR" "$@"
  fi
}

write_env() {
  install -d -m 755 "$(dirname "$ENV_FILE")"
  cat > "$ENV_FILE" <<EOF
# kshell 的安装设置，改完运行 install.sh upgrade 生效
# kshell settings, run install.sh upgrade after editing
KSHELL_MODE=$MODE
KSHELL_ADDR=$ADDR
KSHELL_TRUST_PROXY=$TRUST_PROXY
KSHELL_USER=$RUN_USER
EOF
}

write_unit() {
  cat > "$UNIT" <<EOF
[Unit]
Description=kshell - self-hosted web SSH client
Documentation=https://github.com/$REPO
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=$RUN_USER
WorkingDirectory=$DATA_DIR
ExecStart=$BIN -addr $ADDR -data $DATA_DIR${TRUST_PROXY:+ -trust-proxy $TRUST_PROXY}
Restart=on-failure
RestartSec=5
TimeoutStopSec=15
UMask=0077
NoNewPrivileges=true
EOF
  # 用现成的用户运行时，omp 要读写他的家目录，不能锁
  if [ "$RUN_USER" = kshell ]; then
    cat >> "$UNIT" <<EOF
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
ReadWritePaths=$DATA_DIR
EOF
  fi
  cat >> "$UNIT" <<EOF

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
}

remove_service() {
  [ -f "$UNIT" ] || return 0
  systemctl disable --now "$NAME" >/dev/null 2>&1 || true
  rm -f "$UNIT"
  systemctl daemon-reload
  rm -rf "$BIN_DIR"
}
remove_container() {
  has_docker || return 0
  docker rm -f "$NAME" >/dev/null 2>&1 || true
}

start() {
  if [ "$MODE" = systemd ]; then
    write_unit
    systemctl enable "$NAME" >/dev/null 2>&1
    systemctl restart "$NAME"
    return
  fi
  remove_container
  # 用宿主机网络：端口转发开的端口、内网地址都和直接装在系统里一样
  docker run -d --name "$NAME" --restart unless-stopped --network host \
    --cap-drop ALL --cap-add NET_BIND_SERVICE --security-opt no-new-privileges \
    --log-opt max-size=10m --log-opt max-file=3 \
    -v "$DATA_DIR:/data" -v /etc/localtime:/etc/localtime:ro \
    "$(image_ref)" -addr "$ADDR" ${TRUST_PROXY:+-trust-proxy "$TRUST_PROXY"} >/dev/null
}

logs_cmd() { if [ "$MODE" = docker ]; then echo "docker logs -f $NAME"; else echo "journalctl -u $NAME -f"; fi; }
show_logs() { if [ "$MODE" = docker ]; then docker logs --tail 30 "$NAME"; else journalctl -u "$NAME" -n 30 --no-pager; fi; }
running() {
  if [ "$MODE" = docker ]; then
    [ "$(docker inspect -f '{{.State.Status}} {{.RestartCount}}' "$NAME" 2>/dev/null)" = "running 0" ]
  else
    systemctl is-active --quiet "$NAME"
  fi
}

wait_up() {
  local host="${ADDR%:*}" port="${ADDR##*:}" _
  case "$host" in ''|0.0.0.0|'[::]') host=127.0.0.1 ;; esac
  for _ in $(seq 1 20); do
    sleep 1
    if curl -fsS -m 3 --noproxy '*' "http://$host:$port/api/session" 2>/dev/null | grep -q password_set && running; then
      return 0
    fi
  done
  show_logs >&2 || true
  die "kshell 没起来，看上面的日志 / kshell did not start, see the log above"
}

set_password() {
  local pw="${KSHELL_PASSWORD:-}" again
  if [ -z "$pw" ] && have_tty; then
    pw="$(ask_secret '设置登录密码（至少 8 位，直接回车随机生成）/ login password (8+ chars, Enter = random): ')"
    if [ -n "$pw" ]; then
      again="$(ask_secret '再输一次 / again: ')"
      [ "$pw" = "$again" ] || die "两次输入不一样 / passwords do not match"
    fi
  fi
  if [ -z "$pw" ]; then
    # 每一段都读完输入，pipefail 下不会因为 SIGPIPE 退出
    pw="$(head -c 48 /dev/urandom | base64 | LC_ALL=C tr -dc 'A-Za-z0-9' | cut -c1-16)"
    GENERATED_PW="$pw"
  fi
  [ "${#pw}" -ge 8 ] || die "密码至少 8 位 / password must be at least 8 characters"
  printf '%s\n%s\n' "$pw" "$pw" | cli passwd >/dev/null 2>&1 || die "设置密码失败 / failed to set the password"
}

public_url() {
  local host="${ADDR%:*}" port="${ADDR##*:}" ip
  case "$host" in ''|0.0.0.0|'[::]')
    ip="$(curl -fsS -m 5 https://api.ipify.org 2>/dev/null || hostname -I 2>/dev/null | awk '{print $1}')"
    host="${ip:-<server-ip>}" ;;
  esac
  printf 'http://%s:%s' "$host" "$port"
}

line() { printf '   %s%s:%s %s\n' "$C_DIM" "$1" "$C_END" "$2"; }

cmd_install() {
  need_root; check_system
  load_settings "${1:-}"
  choose_mode; check_mode
  [ -n "$ADDR" ] || ADDR="$(ask "监听地址 / listen address [$DEFAULT_ADDR]: " "$DEFAULT_ADDR")"
  case "$ADDR" in *:*[0-9]) ;; *) die "监听地址要写成 地址:端口 / listen address must be host:port: $ADDR" ;; esac

  fetch
  if [ "$MODE" = docker ]; then remove_service; else remove_container; fi
  prepare_data
  write_env
  if [ -n "${KSHELL_PASSWORD:-}" ] || ! cli password-set </dev/null >/dev/null 2>&1; then
    set_password
  fi
  start
  wait_up

  echo
  info "kshell 已运行 / is running ($MODE, $(cli version </dev/null))"
  line "地址 / url" "$(public_url)"
  if [ -n "${GENERATED_PW:-}" ]; then
    line "密码 / password" "$GENERATED_PW   ${C_WARN}(请记下来 / write it down)$C_END"
  fi
  line "数据 / data" "$DATA_DIR"
  line "日志 / logs" "$(logs_cmd)"
  if [ "$MODE" = docker ]; then line "omp" "docker exec -it $NAME omp"; fi
  case "$ADDR" in
    127.*|localhost:*|'[::1]:'*) ;;
    *) warn "现在是 http，密码明文传输；放在公网请加 HTTPS 反代，见 README / plain http: put an HTTPS reverse proxy in front on public networks" ;;
  esac
}

cmd_upgrade() {
  need_root; check_system; load_settings ""
  [ -n "$MODE" ] && [ -n "$ADDR" ] || die "还没安装，先运行 install / not installed yet, run install first"
  cmd_install "$MODE"
}

cmd_passwd() {
  need_root; load_settings ""
  [ -n "$MODE" ] || die "还没安装 / not installed"
  set_password
  if [ -n "${GENERATED_PW:-}" ]; then info "新密码 / new password: $GENERATED_PW"; fi
  info "密码已修改，之前的登录都已失效 / password changed, all sessions signed out"
}

cmd_uninstall() {
  need_root
  remove_service
  remove_container
  if [ "${1:-}" = "--purge" ]; then
    rm -rf "$DATA_DIR" "$(dirname "$ENV_FILE")"
    if id kshell >/dev/null 2>&1; then userdel kshell >/dev/null 2>&1 || true; fi
    info "已卸载，数据也已删除 / uninstalled, data removed"
  else
    info "已卸载；数据还在 $DATA_DIR（加 --purge 一起删）/ uninstalled; data kept (use --purge to delete)"
  fi
}

main() {
  local cmd="${1:-install}"
  shift || true
  case "$cmd" in
    install) cmd_install "${1:-}" ;;
    docker|systemd|systemctl) cmd_install "$cmd" ;;
    upgrade|update) cmd_upgrade ;;
    passwd|password) cmd_passwd ;;
    unlock|reset-access|reset-2fa)
      need_root; load_settings ""
      [ -n "$MODE" ] || die "还没安装 / not installed"
      cli "$cmd" ;;
    uninstall|remove) cmd_uninstall "${1:-}" ;;
    -h|--help|help) sed -n '2,15p' "$0" 2>/dev/null || true ;;
    *) die "不认识的命令 / unknown command: $cmd (install [docker|systemd] | upgrade | passwd | unlock | reset-access | reset-2fa | uninstall [--purge])" ;;
  esac
}

main "$@"
