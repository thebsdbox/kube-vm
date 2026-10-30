# Provision guest files & SSH

Add files to fresh CoW overlays, authorize an existing SSH account, or provision offline.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Provision files when starting a VM

`start` accepts the same file, directory, ownership, and permission options as
`provision-disk`. The CLI reads files on the **client**, sends their contents to
the daemon, and the daemon creates and syncs a private overlay before boot:

```sh
./bin/kube-vmctl start --detach --kernel ./bzImage \
  --base-disk ubuntu.ext4 \
  --directory /root/.ssh \
  --file ./authorized_keys=/root/.ssh/authorized_keys \
  --owner-uid 0 --owner-gid 0 \
  --file-mode 0600 --directory-mode 0700
```

Select a managed `--base-disk` or supply a single `--cow-block BASE=NEW_OVERLAY`.
The overlay must not already exist; existing guest files are never replaced.
Provisioning is not supported with snapshot restores. If provisioning or VM
setup fails before the start request succeeds, the newly provisioned overlay is
removed. After a successful start request, the overlay remains persistent even
if the guest later stops or fails.

The web launch form also supports adding files from your browser and directory
entries with guest paths, permissions, and UID/GID. Select a base disk or supply
the CoW base/new overlay fields. Provisioning contents are one-shot: they are
not saved in templates or recent configurations and must be supplied again for
another launch. Start requests allow up to 128 entries and 4 MiB of file contents.
Use a trusted connection to the web API (HTTPS when accessed remotely);
base64 transport encoding is not encryption.

For API clients, include a `provision` array in the start payload. Each entry
accepts `path`, base64-encoded `data`, octal string `mode`, numeric `uid`/`gid`,
and boolean `directory`. File/directory permissions default to `0600`/`0700`
and ownership defaults to `0:0`. The API never interprets entry paths as host
source files.

All ext4 safeguards and plaintext-overlay warnings below also apply to startup
provisioning.

### Automatic SSH access

Opt in at launch to authorize the VM's generated SSH key for an **existing
guest account**:

```sh
./bin/kube-vmctl start --detach --nat --kernel ./bzImage --base-disk ubuntu.ext4 \
  --ssh-access --ssh-user ubuntu
./bin/kube-vmctl ssh <vm-uid>
```

Alternatively, select the account by its home directory with
`--ssh-access --ssh-home /home/ubuntu`. If neither target is supplied, the CLI
asks for a guest username or absolute home directory on the terminal; scripts
must supply one explicitly. These are guest account details, not host users.
The web launch form has the same unchecked SSH-access opt-in and target fields.

The account's UID, GID, and home are resolved from the image's `/etc/passwd`.
Only the **public key** is installed in the CoW layer's
`HOME/.ssh/authorized_keys`; existing authorized keys are retained. The home and
`.ssh` directories are owned by that account with mode `0700`, and
`authorized_keys` has mode `0600`. The private key stays in the daemon's existing
per-VM key storage and is selected automatically by `ssh <vm-uid>`, along with
the provisioned username. `ssh --user` and `--identity-file` override those
defaults. You can also retrieve the key explicitly using `ssh-key <vm-uid>`.
Direct IP connections continue using the normal local SSH credentials.

This does not create guest accounts, install/start an SSH server, unlock
accounts, or change SSH server policy; prepare those in the base image.
Use a fresh CoW overlay and a normal boot, not a snapshot restore. Unsafe
symlinks, hard-linked authorization files, conflicting file entries, and
unsupported ext4 metadata are rejected. The SSH opt-in is one-shot and is not
saved in templates or recent configurations. VM-managed keys are not restored
from checkpoints; retain an explicit identity for later use if needed.

### Offline disk provisioning

Copy local configuration or credentials into a **new** copy-on-write overlay
without mounting the guest filesystem or contacting the daemon:

```sh
./bin/kube-vmctl provision-disk \
  --base ./base.ext4 --overlay ./vm1.overlay \
  --directory /root/.ssh \
  --file ./authorized_keys=/root/.ssh/authorized_keys \
  --owner-uid 0 --owner-gid 0 \
  --file-mode 0600 --directory-mode 0700

./bin/kube-vmctl start --detach --kernel ./bzImage --initrd ./initrd.cpio.gz \
  --cow-block ./base.ext4=./vm1.overlay
```

Repeat `--file HOST=GUEST` and `--directory GUEST` as needed; at least one entry
is required. Host sources must be regular files without symlink traversal.
Directories are applied before files; existing guest files are never replaced.
Injection is create-only: choose new guest file paths. Explicit directories may
already exist and receive the requested permissions and ownership.
Guest paths must be absolute and canonical, cannot be `/`, cannot contain `.`
or `..` components, and must not traverse symlinks.
Missing parent directories are created with mode `0700` and
the supplied ownership; existing parent permissions are preserved unless
explicitly requested with `--directory`. Modes are octal permission strings
(defaults: files `0600`, directories `0700`); ownership defaults to UID/GID `0`.
On success, the command prints only the overlay path.

Use only **trusted, clean, unmounted raw ext4 bases**, with no partition table.
Only the supported ext4 feature allowlist is accepted; unsupported filesystem
features are rejected rather than modified. Adding entries directly to indexed
(htree), immutable, append-only, preallocated, or sparse directories is not
supported. Modifying directories with extended attributes (including ACLs and
SELinux labels) is rejected to avoid losing metadata.
Allocations are limited to already-initialized block-group bitmaps; provisioning
fails safely if it needs an uninitialized group.
The base is opened read-only and remains unchanged. The overlay must not already
exist and is created with host mode `0600`. Its host parent directory must
already exist; the command does not create host directories.
Never provision or edit disks used by
a running VM; this is not a live-editing tool.

**Security warning:** overlays are plaintext, append-only storage, not encrypted
secret stores. Credentials and previous versions of written data can remain
recoverable in the overlay even after guest deletion or replacement. Protect
both images and overlays, and dispose of sensitive overlays securely.

Start-time flags accepted by `kube-vmctl`:

- `-uid` fixed VM UID (optional)
- `-firmware`
- `-kernel`
- `-initrd`
- `-iso`
- `-cmdline`
- `-mem`
- `-cpu`
- `-tap`
- `-nat` (Linux only, mutually exclusive with `-tap`)
- `-vhost-net` (requires `-tap`; currently rejected)
- `-block` (repeatable, supports `:ro`)
- `--cow-block BASE=OVERLAY` (repeatable; adds a writable `cow:` block device)
- `-detach`

Environment:

- `KUBEVM_SOCKET`: default socket path for `kube-vmctl`

SSH:

- `kube-vmctl ssh <uid-or-ip>` resolves a VM UID via `examine` and uses the guest NAT IP
- use `-l/--user` to select the SSH username and `-p/--port` to override port `22`
- use `--insecure-ignore-host-key` or `KUBEVM_SSH_IGNORE_HOST_KEY=1` to skip SSH host key verification entirely
- if no remote command is provided, `kube-vmctl ssh` opens an interactive shell with a PTY when run from a terminal
- pass a remote command after `--` to run commands or pipe a script over standard input
- SSH auth tries agent and local keys first, then falls back to `KUBEVM_SSH_PASSWORD` or an interactive `/dev/tty` password prompt
- unknown host keys are confirmed on first connect and written to `~/.ssh/known_hosts`; set `KUBEVM_SSH_ACCEPT_NEW_HOSTS=1` for non-interactive acceptance
