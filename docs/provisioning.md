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
Relaunching a UID with provisioning or SSH access starts from a fresh overlay
in the existing `<uid>/` directory (`NAME.provision-N` when `NAME` is taken).
Earlier overlays are kept, not reused or deleted; `delete` the stopped VM first
to discard its previous overlay.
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
unsupported ext4 metadata are rejected. Saved configurations, templates, and
recent configurations retain the SSH opt-in and guest username/home settings,
but never generated keys. Loading or starting one restores those settings, and
each launch provisions its own VM's public key. Configurations without an SSH
opt-in remain disabled. VM-managed keys are not restored
from checkpoints; retain an explicit identity for later use if needed.

## Reusable workspace automations

Open **Workspace → Automation** to save an ordered provisioning workflow.
Add node groups, select a configuration promoted to a **template**, set the
number of VMs and SSH username, and add ordered shell commands. Move groups
or commands to change execution order. **Save and run** persists the definition
before launching; **Save automation** stores it without running. Export/import
JSON to transfer definitions.

Every node gets a fresh private CoW overlay and a generated SSH identity
authorized for the selected existing account. Templates must use `base_disk`,
not explicit `block` paths or snapshots. The image needs a working SSH server
and suitable SSH policy. Template overrides can set boot resources and
networking; provisioning files, SSH identities and overlay paths cannot be
overridden. Explicit block paths are rejected rather than shared across nodes.
An empty `block` field (including the empty string saved by the web UI) is
allowed and removed before launch; `base_disk` supplies each node's private
overlay.

Nodes and groups run **sequentially**: start one node, wait for SSH, execute all
its commands successfully, then start the next. The first control plane can
capture a join command or token; additional control planes finish before worker
provisioning starts. Each command opens a separate remote shell (working
directories and shell variables do not carry over). Combine related shell
operations in a single command. A nonzero exit status, missing output, SSH
failure, output-limit error or timeout stops the workflow; later VMs are not
created. Add explicit application-readiness commands when SSH availability
alone is insufficient. Default SSH readiness/command timeouts are 300/600
seconds; configurable maxima are 3600/86400 seconds.

Capture a command's stdout using a name such as `join`, then reference it with
`{{control.join}}`, where `control` is the group name. Outputs from a group with
multiple nodes refer to its last completed node. References to future or
unknown outputs are rejected. `ip` and `uid` are reserved group outputs.
Built-in command variables are `{{run.id}}`, `{{vm.uid}}`, `{{vm.index}}`
(1-based within the group), `{{vm.mac}}` (a unique locally administered MAC),
and `{{vm.ip}}`. Boot overrides support earlier group outputs and the built-ins
except `vm.ip`, which is discovered after boot. Substitution is literal,
single-pass shell text: quote appropriately and do not interpolate untrusted
output into commands.

NAT addresses are discovered from the daemon. For TAP guests, set the group's
**Guest IP override**, optionally using `{{vm.index}}`. The host must be able
to reach SSH and cluster nodes must reach each other; automation does not
configure host bridges, routing, DHCP or firewalls. Template-configured MACs
and TAP names are replaced with unique per-node identities by default; switch
selection is retained. Attach automatically created TAPs to your host bridge
as needed, or override `nics` with explicitly prepared per-node TAP names and
`mac: "{{vm.mac}}"`. Explicit network overrides are used as supplied, so they
must not duplicate active MACs or TAPs. For example, group-specific TAP overrides
`{"nics":[{"tap":"cp{{vm.index}}","mac":"{{vm.mac}}","switch":true}]}`
need the switch integration enabled. These names must also be unique across
active runs; change prefixes before rerunning, or use automatic identities.
For multi-NIC templates, set MAC variables on the intended NIC rather than a
top-level MAC. Assign unique hostnames or application node names as well.
A template's [guest configuration](running.md#guest-configuration-over-vsock)
does this for you: multi-VM steps get `HOSTNAME-N` per node index and
interfaces matched by MAC follow the per-node MACs. Override `guest_config` in
the step with `{{vm.index}}` values for per-node static addresses, and set the
step **Guest IP override** when the NAT interface leaves DHCP.

The **K3s cluster example** creates the initial embedded-etcd control plane,
joins two additional servers, then three agents. It assumes Linux with curl,
a supported init system, root SSH access and inter-node connectivity.
Review and adapt the templates, network, host-key trust, resource sizes and
commands before running. Downloads require guest internet access; production
workflows should pin installer/binary versions.

SSH uses only the new VM's daemon-held private key, not the host's SSH agent,
passwords or arbitrary local keys. Supply a `SHA256:...` host-key fingerprint
or explicitly enable **Trust first SSH host key** (TOFU) for each group.
TOFU pins the first observed fingerprint for the connection and records it in
the run log; a supplied fingerprint is always enforced. First-use trust can
be intercepted on an untrusted network.

Definitions, definition snapshots, node UIDs, command output, captured variables
and run status are atomically stored in `automations.json` alongside the
daemon's `saved-configs.json` (under `VMDir` when configured). The file is
owner-only (`0600`), but **not encrypted**; commands and captured join tokens
can contain secrets. Protect the daemon directory, web token and backups.
Automation endpoints require a configured web token, even on localhost.
There is one active automation at a time per daemon, with at most 64 nodes
and 128 commands per group. Stdout and stderr are each limited to 64 KiB per
command. Run history remains after deleting a saved definition.

Cancellation closes the SSH connection and stops further provisioning; it
does not guarantee that a detached remote command stops, undo remote changes,
or shut down created VMs. Failed/cancelled VMs and overlays remain available
for inspection and manual cleanup. After daemon restart, active runs become
`interrupted` and commands are never replayed automatically. Running a saved
automation again creates a new set of VMs, not a resume operation.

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
