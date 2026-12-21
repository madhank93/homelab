#!/usr/bin/env bash
#
# One-time setup of the labs-runner VM (stack labs-runner) as a self-hosted
# GitHub Actions runner labelled kvm for learning-labs. Run as root on the VM;
# `just labs-runner-register` copies it over and runs it. Prompts for the
# registration token, so the token never lands in git, argv or shell history.
# Re-running is safe: packages and the user are idempotent, and an already
# configured runner is left alone.

set -euo pipefail

RUNNER_VERSION=2.338.2
RUNNER_SHA256=baebf204307bac6193480852732f0aba2ae97b6c5597c244f4d5558390147c40
REPO_URL=https://github.com/madhank93/learning-labs
home=/home/runner
dir=$home/actions-runner

[[ $EUID -eq 0 ]] || { echo "run as root" >&2; exit 1; }

# Same packages learning-labs' test-vm bootstrap needs; ZFS builds via dkms from contrib.
sed -i 's/^Components: main$/Components: main contrib/' /etc/apt/sources.list.d/debian.sources
apt-get update
DEBIAN_FRONTEND=noninteractive apt-get install -y \
  curl git jq docker.io docker-buildx docker-compose \
  linux-headers-amd64 zfs-dkms zfsutils-linux
modprobe zfs
[[ -e /dev/kvm ]] || { echo "/dev/kvm missing: VM needs CPU type host" >&2; exit 1; }

# VM tests run the bootstrap as root, so the runner user gets passwordless sudo.
id runner >/dev/null 2>&1 || useradd -m -s /bin/bash runner
usermod -aG docker,kvm runner
echo 'runner ALL=(ALL) NOPASSWD:ALL' >/etc/sudoers.d/runner
chmod 0440 /etc/sudoers.d/runner

if [[ -f $dir/.runner ]]; then
  echo "runner already configured in $dir"
  exit 0
fi

tarball=actions-runner-linux-x64-$RUNNER_VERSION.tar.gz
install -d -o runner -g runner "$dir"
curl -fsSL -o "/tmp/$tarball" \
  "https://github.com/actions/runner/releases/download/v$RUNNER_VERSION/$tarball"
echo "$RUNNER_SHA256  /tmp/$tarball" | sha256sum -c -
tar -xzf "/tmp/$tarball" -C "$dir"
rm "/tmp/$tarball"
chown -R runner:runner "$dir"
"$dir/bin/installdependencies.sh"

read -rsp "Registration token (learning-labs → Settings → Actions → Runners → New): " token
echo
# The token is single-use and expires within an hour, so it is not kept anywhere.
runuser -u runner -- "$dir/config.sh" --unattended --url "$REPO_URL" \
  --name "$(hostname)" --labels kvm --replace --token "$token"
unset token

cd "$dir"
./svc.sh install runner
./svc.sh start
./svc.sh status
