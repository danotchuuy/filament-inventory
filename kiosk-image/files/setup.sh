#!/bin/bash
# Runs inside the image (under emulation) to install and configure the kiosk.
set -ex
export DEBIAN_FRONTEND=noninteractive LC_ALL=C

apt-get update -q
apt-get install -y -q --no-install-recommends cage wlr-randr chromium \
  fonts-dejavu-core fonts-noto-color-emoji curl iw rfkill
apt-get clean
rm -rf /var/lib/apt/lists/*

# The image's first user becomes "kiosk": no password, so no login except by SSH key.
usermod -l kiosk -d /home/kiosk -m -s /bin/bash pi
groupmod -n kiosk pi
passwd -l kiosk
usermod -aG video,render,input,audio,netdev kiosk
echo 'kiosk ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/010_kiosk-nopasswd
chmod 440 /etc/sudoers.d/010_kiosk-nopasswd

# No first-boot questions; settings come from kiosk.txt instead.
systemctl disable userconfig.service
touch /etc/cloud/cloud-init.disabled
systemctl disable ssh.service 2>/dev/null || true
systemctl set-default multi-user.target
systemctl enable kiosk-config.service
# Raspberry Pi OS Lite leaves the screen's login off until first-boot setup
# has run; the kiosk starts from it.
systemctl enable getty@tty1.service

echo filament-kiosk > /etc/hostname
sed -i 's/raspberrypi/filament-kiosk/g' /etc/hosts
grep -q filament-kiosk /etc/hosts || echo '127.0.1.1 filament-kiosk' >> /etc/hosts

mkdir -p /etc/systemd/system/getty@tty1.service.d
cat > /etc/systemd/system/getty@tty1.service.d/autologin.conf <<'X'
[Service]
ExecStart=
ExecStart=-/sbin/agetty --autologin kiosk --noclear %I $TERM
X
cat > /home/kiosk/.bash_profile <<'X'
[ -f ~/.bashrc ] && . ~/.bashrc
if [ "$(tty)" = /dev/tty1 ]; then exec /usr/local/bin/kiosk-session; fi
X
touch /home/kiosk/.hushlogin
chown kiosk:kiosk /home/kiosk/.bash_profile /home/kiosk/.hushlogin

cage -v
chromium --version
