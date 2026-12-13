#!/usr/bin/env bash
# One-time setup of a CI runner host (balto) for scripts/e2e-fresh/run.sh:
#
#   sudo bash scripts/e2e-fresh/setup-host.sh [runner-user]
#
# - installs Incus from Ubuntu's archive and initialises it (a bridge,
#   incusbr0, and a storage pool), so the test can launch clean Ubuntu
#   system containers without KVM;
# - lets the runner's user (default: runner) use Incus;
# - loads the wireguard kernel module at boot, so the test's mesh runs in
#   kernel mode like on a real server;
# - lets incusbr0 traffic through Docker's FORWARD policy (Docker on the
#   same host drops forwarded packets, which cuts the containers off the
#   internet), as a small systemd unit that re-applies after Docker restarts;
# - restarts the Actions runner so it picks up the new group, then checks a
#   container boots and reaches the internet.
# Safe to run again.
set -euo pipefail
RUNNER_USER="${1:-runner}"
[ "$(id -u)" = 0 ] || { echo "Run with sudo." >&2; exit 1; }
id "$RUNNER_USER" >/dev/null || { echo "No user $RUNNER_USER (pass the runner's user)." >&2; exit 1; }

echo "▸ Installing Incus"
if ! command -v incus >/dev/null; then
  apt-get update -qq
  DEBIAN_FRONTEND=noninteractive apt-get install -y -qq incus
fi
if ! incus network show incusbr0 >/dev/null 2>&1; then
  incus admin init --auto
fi
usermod -aG incus-admin "$RUNNER_USER"

echo "▸ Loading WireGuard"
modprobe wireguard
echo wireguard > /etc/modules-load.d/passify-e2e.conf

echo "▸ Letting incusbr0 through Docker's firewall"
cat > /usr/local/sbin/passify-e2e-forward <<'SH'
#!/bin/sh
# Accept forwarded traffic to and from Incus's bridge ahead of Docker's
# FORWARD drop policy (scripts/e2e-fresh/setup-host.sh).
iptables -N DOCKER-USER 2>/dev/null || true
iptables -C DOCKER-USER -i incusbr0 -j ACCEPT 2>/dev/null || iptables -I DOCKER-USER -i incusbr0 -j ACCEPT
iptables -C DOCKER-USER -o incusbr0 -j ACCEPT 2>/dev/null || iptables -I DOCKER-USER -o incusbr0 -j ACCEPT
SH
chmod 0755 /usr/local/sbin/passify-e2e-forward
cat > /etc/systemd/system/passify-e2e-forward.service <<'UNIT'
[Unit]
Description=Let Incus containers through Docker's FORWARD policy (Passify e2e)
After=docker.service incus.service
PartOf=docker.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/passify-e2e-forward

[Install]
WantedBy=multi-user.target docker.service
UNIT
systemctl daemon-reload
systemctl enable --now passify-e2e-forward.service >/dev/null
systemctl restart passify-e2e-forward.service

echo "▸ Restarting the Actions runner (new group)"
systemctl list-units --type=service --no-legend 'actions.runner.*' | awk '{print $1}' | while read -r u; do
  systemctl restart "$u" && echo "  restarted $u"
done

echo "▸ Checking a container boots and reaches the internet"
incus delete -f pfe-setup-check >/dev/null 2>&1 || true
incus launch images:ubuntu/24.04 pfe-setup-check -q -c security.nesting=true
ok=""
for _ in $(seq 1 60); do
  if incus exec pfe-setup-check -- curl -fsS -o /dev/null --max-time 5 https://api.github.com 2>/dev/null ||
     incus exec pfe-setup-check -- sh -c 'apt-get update -qq >/dev/null 2>&1'; then ok=1; break; fi
  sleep 2
done
incus delete -f pfe-setup-check >/dev/null
[ -n "$ok" ] || { echo "✗ The test container didn't reach the internet. Paste this output to Claude." >&2; exit 1; }
echo
echo "✓ Ready: $RUNNER_USER can run scripts/e2e-fresh/run.sh (Incus $(incus version | awk '/Server/{print $3}'))."
