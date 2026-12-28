#!/usr/bin/env bash
# 会真的安装、卸载 kshell，只在一次性的机器上运行
set -euo pipefail
cd "$(dirname "$0")/../.."
[ "${GITHUB_ACTIONS:-}" = true ] || { echo "只在 GitHub Actions 里运行" >&2; exit 1; }

step() { printf '\n######## %s\n' "$*"; }
export URL=http://127.0.0.1:8096

step "测试用的 SSH 服务器"
sudo useradd -m -s /bin/bash demo
echo 'demo:demo-pass-123' | sudo chpasswd
sudo mkdir -p /run/sshd
sudo /usr/sbin/sshd -p 2222 -o PasswordAuthentication=yes -o PidFile=/run/sshd-test.pid

step "systemd 安装（脚本从管道进来）"
sudo KSHELL_MODE=systemd KSHELL_ADDR=127.0.0.1:8096 KSHELL_PASSWORD=first-pass-1 bash < install.sh
systemctl is-active kshell
(cd / && curl -fsSL https://omp.sh/install | sudo -u kshell -H sh)
PASSWORD=first-pass-1 node .github/scripts/e2e.mjs security
PASSWORD=first-pass-1 node .github/scripts/e2e.mjs create

step "换成 docker，数据和密码保留"
sudo bash install.sh docker
! systemctl is-active kshell
docker ps
docker exec kshell omp --version
PASSWORD=first-pass-1 node .github/scripts/e2e.mjs check

step "改密码、升级"
sudo KSHELL_PASSWORD=second-pass-2 bash install.sh passwd
sudo bash install.sh upgrade
PASSWORD=second-pass-2 node .github/scripts/e2e.mjs check

step "换回 systemd"
sudo bash install.sh install systemd
[ -z "$(docker ps -aq -f name=kshell)" ]
PASSWORD=second-pass-2 node .github/scripts/e2e.mjs check

step "改用 root 运行，数据接着用"
sudo KSHELL_USER=root bash install.sh install systemd
[ "$(systemctl show -p User --value kshell)" = root ]
(cd / && curl -fsSL https://omp.sh/install | sudo -H sh)
PASSWORD=second-pass-2 node .github/scripts/e2e.mjs check

step "卸载"
sudo bash install.sh uninstall
sudo test -f /var/lib/kshell/kshell.db
sudo bash install.sh uninstall --purge
sudo test ! -e /var/lib/kshell

step "docker 全新安装，随机密码"
sudo KSHELL_ADDR=127.0.0.1:8096 bash install.sh docker | tee /tmp/out.txt
PASSWORD="$(sed -n 's/.*password: \([A-Za-z0-9]\{16\}\).*/\1/p' /tmp/out.txt)" node .github/scripts/e2e.mjs create
sudo bash install.sh uninstall --purge
[ -z "$(docker ps -aq -f name=kshell)" ]
echo "全部通过"
