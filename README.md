# kube-vm

kube-vm is a Linux/amd64 KVM virtual machine runner written in Go. It boots a
Linux kernel directly or uses experimental firmware boot, with a local runner,
a Unix-socket daemon, a CLI and an optional browser UI.

## Features

- **Fast, direct boot:** choose a kernel, initrd, CPU, memory and boot arguments.
- **VM lifecycle:** start, attach, pause in memory or on disk, save full
  checkpoints, and restore on compatible hosts. Cold-boot stopped machines
  with their existing disks; inventory survives daemon restarts and host reboots.
- **Memory encryption at rest:** `--memory-key-dir` defaults to
  `/var/lib/kube-vm/keys` for daemon-wide, fail-closed encryption of RAM spills
  and complete checkpoint state streams;
  manage retained keys with `kubevmctl memory-key` or **Manage → Memory encryption**.
  Explicit operation-only `--no-encryption` and separate web action checkboxes
  permit plaintext disk pause/save or plaintext snapshot input for ordinary VMs,
  never protected secret-injected VMs; automatic idle spills remain encrypted
  under the default policy, and restored VMs retain their future-write policy.
  Sibling guest disk images are **not encrypted**. See
  [policy, key backups, and limitations](docs/lifecycle.md#memory-encryption-at-rest).
- **Virtio devices:** console, raw or copy-on-write block storage, TAP/NAT
  networking, and optional guest Unix-socket forwarding over vsock.
- **Automatic CoW disks:** opt in with `kubevmctl start --auto-cow` or the web
  launch checkbox to keep custom base images unchanged without choosing overlay paths.
- **Growable CoW disks:** give a guest a disk larger than its base image with
  `--disk-size 10G`, or grow running and stopped VMs with
  `kubevmctl disk resize` or the web UI. See
  [Growing CoW disks](docs/storage.md#growing-cow-disks).
- **Image workflow:** build ext4 root disks from Docker images with a separate
  privileged builder; optionally sign and download artifacts.
- **Control and visibility:** use `kube-vmctl` or the authenticated web UI for
  launches, consoles, configurations, metrics and storage statistics.
- **Offline disk forensics:** compare CoW overlays with their original bases
  using `kube-vmctl disk inspect`, including file changes, hashes, metadata and
  retained block-write history; export reports as JSON.
- **Agentic VMs:** provision VMs with Copilot CLI, Claude Code, Codex, Gemini
  or OpenClaw, inject API keys from an encrypted vault, relay prompts, limit
  egress to allowed domains and audit every interaction. See
  [Agentic VMs](docs/agentic.md).
- **OpenShell integration (experimental):** a standalone
  [OpenShell compute driver](openshell-driver-kube-vm/README.md) uses kube-vm
  with the native OpenShell supervisor and guest sandbox runtime.

## Get started

Follow [Install & build](docs/install.md), then
[Configure the services](docs/configuration.md) for a managed deployment or
[Run & control VMs](docs/running.md) for a direct boot. A Linux/amd64 host with
`/dev/kvm` and Go 1.26+ is required for a source build.

## Guides

| Topic | What it covers |
| --- | --- |
| [Install & build](docs/install.md) | Prepare a Linux host, build or install binaries, and start both services. |
| [Configure the services](docs/configuration.md) | Bootstrap protected credentials, configure paths and TLS, and connect the VM and builder services. |
| [Build & sign images](docs/images.md) | Build ext4 disks from Docker images with the separate builder and manage signed artifacts. |
| [Run & control VMs](docs/running.md) | Boot directly, manage a daemon with kube-vmctl, attach consoles, and connect by SSH or vsock. |
| [Provision guest files & SSH](docs/provisioning.md) | Add files to fresh CoW overlays, authorize an existing SSH account, or provision offline. |
| [Pause & checkpoint](docs/lifecycle.md) | Pause RAM in place or on disk, save complete checkpoints, and restore on compatible hosts. |
| [Storage & boot options](docs/storage.md) | Inspect storage metrics, attach raw and CoW disks, and choose ISO or experimental firmware boot. |
| [Network VMs](docs/networking.md) | Configure TAP, NAT, multiple interfaces, DHCP and guest connectivity. |
| [Agentic VMs](docs/agentic.md) | Run coding agents in VMs with vaulted keys, prompt relay, egress allowlists and audit. |
| [Web UI & API](docs/web-api.md) | Use the browser console, inspect metrics, and call authenticated VM endpoints. |

Read the [illustrated web documentation](docs/web/index.html) for the same
how-to guides, architecture walkthroughs and use cases.
