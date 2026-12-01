#!/bin/bash
# Boot the shirudo CI test kernel (bpf-next + BPF LSM) under kube-vm with a
# minimal busybox initramfs. See docs/shirudo.md.
#
#   scripts/shirudo-kernel.sh fetch   download + verify + extract kernel
#   scripts/shirudo-kernel.sh initrd  build the busybox initramfs
#   scripts/shirudo-kernel.sh run     boot it (default: fetch, initrd, run)
#
# Env: WORK (default ~/shirudo-vm), KUBE_VM (default ./bin/kube-vm),
#      SHIRUDO_BIN (optional binary copied into the initramfs as /bin/shirudo),
#      CONSOLE (kernel console arg, default console=ttyS0), MEM (MiB, default 1024), CPUS (default 2), KUBE_VM_ARGS (extra flags).
set -euo pipefail

RUN_ID=45212180772
ARTIFACT=kernel-packages-x86-64-ci
SHA256=f3e660ce7b1e0cea8d3d1c19d8f3a75097c8aa9cf1dbc10b7ad81abfa2134a9b
URL=https://github.com/shirudo-dev/shirudo/releases/download/test-kernel-$RUN_ID/$ARTIFACT.zip

ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=${WORK:-$HOME/shirudo-vm}
KUBE_VM=${KUBE_VM:-$ROOT/bin/kube-vm}
MEM=${MEM:-1024}
CPUS=${CPUS:-2}
mkdir -p "$WORK"

need() { command -v "$1" >/dev/null || { echo "missing $1: sudo apt-get install -y $2" >&2; exit 1; }; }

fetch() {
	need curl curl; need python3 python3; need dpkg-deb dpkg
	[ -s "$WORK/vmlinuz" ] && return 0
	curl -fsSL -o "$WORK/a.zip" "$URL"
	echo "$SHA256  $WORK/a.zip" | sha256sum --check --status
	rm -rf "$WORK/x" "$WORK/out"
	python3 -m zipfile -e "$WORK/a.zip" "$WORK/x"
	rm -f "$WORK/a.zip"
	dpkg-deb -x "$WORK"/x/*/linux-image-*.deb "$WORK/out"
	cp "$WORK"/out/boot/vmlinuz-* "$WORK/vmlinuz"
	cp "$WORK"/out/boot/config-* "$WORK/config"
	rm -rf "$WORK/x" "$WORK/out"
	echo "kernel: $WORK/vmlinuz"
}

initrd() {
	need cpio cpio; need gzip gzip
	local bb=/usr/bin/busybox
	if [ ! -x "$bb" ] || ! file -L "$bb" | grep -q static; then
		need apt-get apt
		(cd "$WORK" && apt-get download busybox-static >/dev/null && dpkg-deb -x busybox-static*.deb bb && rm -f busybox-static*.deb)
		bb=$WORK/bb/usr/bin/busybox
	fi
	local d=$WORK/initramfs
	rm -rf "$d"; mkdir -p "$d"/{bin,proc,sys,dev,etc}
	cp "$bb" "$d/bin/busybox"
	[ -z "${SHIRUDO_BIN:-}" ] || cp "$SHIRUDO_BIN" "$d/bin/shirudo"
	cat >"$d/init" <<'EOF'
#!/bin/busybox sh
/bin/busybox --install -s /bin
export PATH=/bin
mount -t devtmpfs dev /dev
# Userspace writes to ttyS0 stall under kube-vm (the UART never raises its
# TX interrupt); kernel console output is polled, so log through /dev/kmsg.
exec >/dev/kmsg 2>&1
mount -t proc proc /proc
mount -t sysfs sys /sys
mount -t bpf bpf /sys/fs/bpf 2>/dev/null
mount -t securityfs sec /sys/kernel/security 2>/dev/null
echo "== kernel: $(uname -a)"
echo "== active LSMs: $(cat /sys/kernel/security/lsm 2>&1)"
echo "== cmdline: $(cat /proc/cmdline)"
echo "== BTF: $(ls -l /sys/kernel/btf/vmlinux 2>&1)"
echo "== SHIRUDO_KERNEL_BOOT_OK"
[ -x /bin/shirudo ] && /bin/shirudo version
sleep 1
poweroff -f
EOF
	chmod +x "$d/init"
	(cd "$d" && find . | cpio -o -H newc --quiet | gzip -9) >"$WORK/initrd.gz"
	echo "initrd: $WORK/initrd.gz"
}

run() {
	[ -r /dev/kvm ] && [ -w /dev/kvm ] || echo "warning: /dev/kvm not accessible; kube-vm may need sudo" >&2
	# shellcheck disable=SC2086
	exec "$KUBE_VM" -kernel "$WORK/vmlinuz" -initrd "$WORK/initrd.gz" \
		-cmdline "${CONSOLE:-console=ttyS0} rdinit=/init lsm=bpf bpf.keyring_unsealed=1 dm_verity.keyring_unsealed=1 reboot=t" \
		-cpu "$CPUS" -mem "$MEM" -serial-console ${KUBE_VM_ARGS:-}
}

case "${1:-all}" in
fetch) fetch ;;
initrd) initrd ;;
run) run ;;
all) fetch; initrd; run ;;
*) sed -n 2,12p "$0"; exit 1 ;;
esac
