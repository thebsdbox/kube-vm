# Install & build

Prepare a Linux host, build or install binaries, and start both services.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Requirements

- Linux amd64 host
- `/dev/kvm` available
- Go 1.26+
- for TAP networking: permissions to create/use TAP interfaces
- for NAT networking: `ip` and `iptables` available on host
- for image building: a separately operated `kube-vm-builder` daemon with a
  supported, patched Docker Engine, `mkfs.ext4`, `e2fsck`, and loop mount
  permissions (normally run explicitly as root; never setuid or automatic sudo)

## Build

```sh
make build
```

This creates:

- `./bin/kube-vm`
- `./bin/kube-vmctl` (not setuid)

Builds do not require sudo or apply setuid permissions. To build and install all
three binaries (`kube-vm`, `kube-vmctl`, and `kube-vm-builder`):

```sh
sudo make install
```

Installation defaults to `/usr/local/bin` with mode `0755` for every binary.
Run privileged daemons explicitly with sudo or through systemd; the installed
binaries are never setuid. `make install` only installs binaries: it does not
generate configuration, install service units, or start/restart services.

Installation variables:

- `PREFIX` defaults to `/usr/local`; `BINDIR` defaults to `$(PREFIX)/bin`.
- `DESTDIR` optionally stages installation beneath a packaging root.
- `OUTDIR` selects the build output directory (default `bin`).
- `INSTALL` selects the installation utility (default `install`).

For example, `make install PREFIX="$HOME/.local"` installs without sudo, and
`make install DESTDIR=/tmp/kube-vm-package` stages the default installation under
`/tmp/kube-vm-package/usr/local/bin`.

## Make Targets

- `make build`: build daemon and client
- `make build-vm`: build `kube-vm`
- `make build-client`: build `kube-vmctl`
- `make build-builder`: install the separate `kube-vm-builder` binary (the version pinned in `go.mod`, fetched via the Go module proxy) to `bin/`
- `make install`: build and install all three binaries (requires write access to `BINDIR`)
- `make clean`: remove binaries
- `make demo`: start the demo screen session using installed binaries
- `make exit-demo`: stop demo screen session
- `make build-disk DOCKER_TAG=<image>`: create ext4 disk image from Docker image contents

`build-disk` variables:

- `DOCKER_TAG` required
- `DOCKERFILE` optional (if set, image is built first)
- `NO_CACHE` default `false` (set `true` to rebuild Dockerfile layers without cache)
- `DISK_IMG` default `kube-vm-disk.img`
- `DISK_DIR` default `disks` (a **client-local download directory**)
- `DISK_SIZE` default `2500M`
- `BUILDER_SOCKET` default `/run/kube-vm-builder/builder.sock`
- `MOUNT_DIR` / `--mount-dir` are now rejected: mounts belong to the builder,
  not to the client. No client-controlled host path is sent to the builder.

Example:

```sh
make build-disk DOCKER_TAG=my-rootfs DOCKERFILE=./Dockerfile DISK_IMG=guest.img
```

## Start the services

Install and start both services together:

```sh
sudo make install
sudo kube-vm config init
sudo install -m 0644 deploy/systemd/kube-vm.* deploy/systemd/kube-vm-builder.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now kube-vm.target
```

The units create private runtime directories and the generated builder's persistent
workspace. Use the generated paths when installing these units; for custom paths,
provision equally protected directories yourself. Each service also runs
independently (`systemctl start kube-vm-builder.service` or `kube-vm.service`);
stopping/restarting the VM does not stop/restart the builder. Stopping the target
stops both. Docker and host image tools must already be installed/running.
No privileged subprocess launcher is added to the VM. Changes require a service
restart. After installation, `make demo` launches the installed VM and builder
under screen using `/etc/kube-vm/config.json`, with no embedded password. Run
the demo as your normal user; its daemon windows invoke sudo. Provision the
configuration and its protected directories first, and stop the systemd services
before starting the demo so they do not compete for sockets/ports.

The demo does not build or install binaries automatically. It uses `BINDIR`
(default `/usr/local/bin`) and `CONFIG` (default `/etc/kube-vm/config.json`), so
custom installations can run with
`make demo PREFIX=/opt/kube-vm CONFIG=/etc/kube-vm/demo.json`.
The bundled systemd units still use
`/usr/local/bin`; update their `ExecStart` paths for custom installations.
A packaging `DESTDIR` is not a runtime prefix
and is rejected by the demo. Use `make exit-demo` to stop the screen session.
