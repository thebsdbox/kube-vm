# Running the shirudo kernel under kube-vm

[shirudo](https://github.com/shirudo-dev/shirudo) is an eBPF security platform
that ships a CI test kernel (Linux 7.4 bpf-next, `CONFIG_LSM="bpf"`, BTF, virtio
built in, plain x86 `bzImage`). kube-vm can boot it directly.

## Feasibility

| Piece | Result |
| --- | --- |
| shirudo CI kernel (`vmlinuz`) | **Works.** Boots in kube-vm; BPF LSM active, `/sys/kernel/btf/vmlinux` present. |
| Custom initramfs | **Works** (minimal busybox, built by the script). |
| shirudo's own dracut initrd (`shirudo-gen-initrd`) | **Not verified.** Needs a built shirudo binary, dracut, systemd, TPM, dm-verity runtime image and a signed UKI; kube-vm has no vTPM. |
| Building shirudo from source | **Not attempted here.** Needs clang/LLVM 23 (BPF target), OpenSSL ≥ 3.5, libelf, libcurl, tpm2-tss, LuaJIT and static archives (Ubuntu 24.04 has clang 18 and OpenSSL 3.0); the test host had ~100 MB free disk. See shirudo's `Documentation/start/quickstart.rst`. |

Quirks found:

- The kernel has **no `hvc0`** (no virtio console). Use `console=ttyS0` and
  `kube-vm -serial-console`.
- Under kube-vm, userspace writes to `ttyS0` stall after the first byte (the
  16450 TX interrupt is never raised). Kernel console output is polled, so the
  initramfs logs via `/dev/kmsg`. Interactive shells on the serial port are
  therefore not usable yet; use virtio-net/ssh in a real root filesystem instead.
- kube-vm refuses to run without a protected config: run `sudo kube-vm config init` once.

## Quick start

```sh
sudo apt-get install -y curl python3 cpio gzip dpkg
make                      # builds bin/kube-vm if needed
sudo ./bin/kube-vm config init
scripts/shirudo-kernel.sh fetch      # download, sha256-verify, extract kernel
scripts/shirudo-kernel.sh initrd     # build busybox initramfs
sudo -E scripts/shirudo-kernel.sh run
```

Expected output:

```
== kernel: Linux (none) 7.4-shirudo-ci-20261123 ... x86_64 GNU/Linux
== active LSMs: capability,bpf
== BTF: -r--r--r--    1 0  0  4014238 ... /sys/kernel/btf/vmlinux
== SHIRUDO_KERNEL_BOOT_OK
```

`scripts/shirudo-kernel.sh` (no argument) does all three steps. Tunables:
`WORK` (default `~/shirudo-vm`; needs ~40 MB during fetch), `MEM`, `CPUS`,
`CONSOLE`, `KUBE_VM_ARGS`, and `SHIRUDO_BIN` to embed a self-built, statically
linked `shirudo` binary at `/bin/shirudo` (the init runs `shirudo version`).

The kernel artifact is the one pinned by shirudo's `testing/vm/kernel-artifact.sh`
(run `45212180772`); update `RUN_ID`/`SHA256` in the script to change it.

## Going further

To boot a full shirudo target, build shirudo per its quickstart on a host with
enough disk, create a root disk image, and pass it with
`-block root.img -cmdline "console=ttyS0 root=/dev/vda lsm=bpf ..."`. The
initramfs from `shirudo-gen-initrd` additionally requires a TPM that kube-vm
does not provide.
