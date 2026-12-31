#!/bin/bash
# このホストを GitHub Actions の反映先にする。sudo と gh（リポジトリの管理者でログイン済み）が使えるユーザーで実行する。
#   deploy/actions/install.sh <myvoip-dev|myvoip-prod> <ブランチ> <反映先のディレクトリ>
# 反映先は .env と secrets/ を用意した clone。実行したユーザーが docker を使って反映する。
set -euo pipefail
[ $# = 3 ] || { sed -n '2,4p' "$0"; exit 2; }
LABEL=$1 BRANCH=$2 DIR=$(realpath "$3")
REPO=nemnet-lab/MyVoIP-Server
VERSION=2.339.1
SHA256=54f810059f43463d2caf9d57fec2fc04fab8f57fd207c6d77be57ff7f07ba11f
RUNNER=/opt/actions-runner
HERE=$(cd "$(dirname "$0")" && pwd)
[ "$(uname -m)" = x86_64 ] || { echo "x86_64 専用です"; exit 1; }
[ -d "$DIR/.git" ] && [ -e "$DIR/.env" ] || { echo "$DIR に clone と .env が必要です"; exit 1; }
id -nG "$USER" | grep -qw docker || { echo "$USER を docker グループに入れてください"; exit 1; }

id gha-runner >/dev/null 2>&1 || sudo useradd -r -d "$RUNNER" -s /usr/sbin/nologin gha-runner
sudo install -d -o gha-runner -g gha-runner -m 750 "$RUNNER"
sudo install -d -o "$USER" -g "$(id -gn "$USER")" -m 755 /var/lib/myvoip-deploy
sudo install -d -o gha-runner -g gha-runner -m 755 /var/lib/myvoip-deploy/request
sudo install -m 755 "$HERE/myvoip-deploy" /usr/local/sbin/myvoip-deploy

sudo tee /etc/systemd/system/myvoip-deploy.service >/dev/null <<U
[Unit]
Description=MyVoIP-Server deploy ($BRANCH)
After=docker.service
[Service]
Type=oneshot
User=$USER
SupplementaryGroups=docker
Environment=DEPLOY_BRANCH=$BRANCH "DEPLOY_DIR=$DIR"
ExecStart=/usr/local/sbin/myvoip-deploy
TimeoutStartSec=80min
U
# runner に許すのは、この反映処理の起動だけ
echo 'gha-runner ALL=(root) NOPASSWD: /usr/bin/systemctl start myvoip-deploy.service' | sudo tee /etc/sudoers.d/myvoip-deploy.new >/dev/null
sudo chmod 440 /etc/sudoers.d/myvoip-deploy.new
sudo visudo -cf /etc/sudoers.d/myvoip-deploy.new >/dev/null
sudo mv /etc/sudoers.d/myvoip-deploy.new /etc/sudoers.d/myvoip-deploy

if ! sudo test -e "$RUNNER/.runner"; then
  tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
  curl -fsSL -o "$tmp/r.tgz" "https://github.com/actions/runner/releases/download/v$VERSION/actions-runner-linux-x64-$VERSION.tar.gz"
  echo "$SHA256  $tmp/r.tgz" | sha256sum -c - >/dev/null
  sudo runuser -u gha-runner -- tar xz -C "$RUNNER" < "$tmp/r.tgz"
  sudo "$RUNNER/bin/installdependencies.sh" >/dev/null
  # 登録トークンはコマンドラインに出さず、標準入力で渡す（1時間で失効する）
  gh api -X POST "repos/$REPO/actions/runners/registration-token" --jq .token |
    sudo runuser -u gha-runner -- bash -c 'cd "$1"; read -r ACTIONS_RUNNER_INPUT_TOKEN; export ACTIONS_RUNNER_INPUT_TOKEN; ./config.sh --unattended --replace --url "$2" --name "$3" --labels "$3"' _ "$RUNNER" "https://github.com/$REPO" "$LABEL"
  sudo runuser -u gha-runner -- cp "$RUNNER/bin/runsvc.sh" "$RUNNER/runsvc.sh"
fi

# LAN・Tailnet・ホスト自身への通信を止める（名前解決だけ通す）
DNS=$(awk '$1=="nameserver"{print $2}' /etc/resolv.conf | sort -u | paste -sd' ')
sudo tee /etc/systemd/system/myvoip-runner.service >/dev/null <<U
[Unit]
Description=GitHub Actions runner ($LABEL)
After=network-online.target
Wants=network-online.target
[Service]
User=gha-runner
WorkingDirectory=$RUNNER
ExecStart=$RUNNER/runsvc.sh
KillMode=process
KillSignal=SIGTERM
TimeoutStopSec=5min
Restart=always
RestartSec=10
ProtectHome=yes
PrivateTmp=yes
IPAddressAllow=$DNS
IPAddressDeny=localhost link-local 10.0.0.0/8 172.16.0.0/12 192.168.0.0/16 100.64.0.0/10 fc00::/7
[Install]
WantedBy=multi-user.target
U
sudo systemctl daemon-reload
sudo systemctl enable --quiet myvoip-runner.service
sudo systemctl restart myvoip-runner.service
echo "完了: $LABEL（$BRANCH → $DIR）"
