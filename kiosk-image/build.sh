#!/bin/bash
# Builds a Raspberry Pi 4 SD card image that boots straight into the kiosk page.
#
#   ./build.sh http://<server>:8080/kiosk.html [output.img.xz]
#
# Needs Linux with sudo, Docker (for ARM emulation), curl, xz, parted and
# e2fsprogs. Downloads Raspberry Pi OS Lite, so allow about 10 GB of disk.
set -euo pipefail

URL=${1:?usage: build.sh http://<server>:8080/kiosk.html [output.img.xz]}
OUT=$(realpath -m "${2:-filament-kiosk-pi4.img.xz}")
HERE=$(cd "$(dirname "$0")" && pwd)
WORK=${WORK:-$HERE/work}

BASE=2026-12-11-raspios-trixie-arm64-lite.img.xz
BASE_URL=https://downloads.raspberrypi.com/raspios_lite_arm64/images/raspios_lite_arm64-2026-12-11/$BASE
BASE_SHA=90ecad90745ae6eaaed5d3ae1641496ad076d77a9117a752ed98afbbd6ad92d4

mkdir -p "$WORK"
cd "$WORK"
[ -f "$BASE" ] || curl -fSL -o "$BASE" "$BASE_URL"
echo "$BASE_SHA  $BASE" | sha256sum -c -

IMG=$WORK/kiosk.img
MNT=$WORK/mnt
LOOP=
REGISTERED=
cleanup() {
  set +e
  for d in dev/pts dev proc sys boot/firmware ''; do
    mountpoint -q "$MNT/$d" && sudo umount "$MNT/$d"
  done
  [ -n "$LOOP" ] && sudo losetup -d "$LOOP"
  [ -n "$REGISTERED" ] && docker run --privileged --rm tonistiigi/binfmt --uninstall qemu-aarch64 >/dev/null
}
trap cleanup EXIT

xz -dc "$BASE" > "$IMG"
truncate -s +2G "$IMG"                      # room for the browser
sudo parted -s "$IMG" resizepart 2 100%
LOOP=$(sudo losetup -fP --show "$IMG")
sudo e2fsck -fy "${LOOP}p2" >/dev/null || true
sudo resize2fs "${LOOP}p2"
mkdir -p "$MNT"
sudo mount "${LOOP}p2" "$MNT"
sudo mount "${LOOP}p1" "$MNT/boot/firmware"

F=$HERE/files
sudo install -m 755 "$F/kiosk-config" "$MNT/usr/local/sbin/"
sudo install -m 755 "$F/kiosk-session" "$F/kiosk-browser" "$F/kiosk-screen" "$F/kiosk-cursor" "$MNT/usr/local/bin/"
sudo install -m 644 "$F/kiosk-config.service" "$MNT/etc/systemd/system/"
sed "s|@URL@|$URL|" "$F/kiosk.txt" | sudo tee "$MNT/boot/firmware/kiosk.txt" >/dev/null
sudo sed -i '1s/ rootwait/ rootwait quiet loglevel=3 vt.global_cursor_default=0/' "$MNT/boot/firmware/cmdline.txt"

# Run the setup inside the image, as ARM code under emulation.
if [ ! -e /proc/sys/fs/binfmt_misc/qemu-aarch64 ]; then
  docker run --privileged --rm tonistiigi/binfmt --install arm64 >/dev/null
  REGISTERED=1
fi
for d in dev dev/pts proc sys; do sudo mount --bind "/$d" "$MNT/$d"; done
sudo mv "$MNT/etc/resolv.conf" "$MNT/etc/resolv.conf.orig"
sudo cp /etc/resolv.conf "$MNT/etc/resolv.conf"
sudo install -m 755 "$F/setup.sh" "$MNT/root/setup.sh"
sudo chroot "$MNT" /root/setup.sh
sudo rm -f "$MNT/root/setup.sh" "$MNT/etc/resolv.conf"
sudo mv "$MNT/etc/resolv.conf.orig" "$MNT/etc/resolv.conf"
sudo fstrim "$MNT" || true

cleanup
LOOP=; REGISTERED=
trap - EXIT

xz -T0 -6 -c "$IMG" > "$OUT"
rm -f "$IMG"
echo "Wrote $OUT"
