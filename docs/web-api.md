# Web UI & API

Use the browser console, inspect metrics, and call authenticated VM endpoints.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Web Frontend and API

Enable web UI/API:

```sh
./bin/kube-vm -server -web-host 127.0.0.1 -web-port 9090
```

For remote access, configure a strong token and a certificate valid for the
remote hostname or IP in [Configure the services](configuration.md) before
binding to a non-loopback interface. Do not expose unauthenticated HTTP on a
public interface. The generated self-signed certificate covers localhost only.

Open:

```text
http://127.0.0.1:9090
# For a remote listener with TLS: https://<configured-host>:9090
```

Web features:

- dark dashboard by default (switch to light mode with the appearance control); the sidebar links to instances, utilization, console, guest web port, configurations, and connection settings
- expand **Workspace** → **Instances** for a live tree of VMs and their running, idle, paused, or stopped status. Selecting a VM opens its own workspace with compact vCPU, memory, and uptime details, always-visible lifecycle controls, read-only configuration, a terminal targeted to that VM, and VM-only statistics/history sources. Use **Open Console** to connect; switching VMs disconnects the previous terminal. **Back to all instances** returns to the fleet overview. **New instance** is also under **Workspace**.
- utilization history graphs use live samples collected in the browser every five seconds; choose a source, metric, and time window under **Statistics** → **Show History** (history is cleared on reload)
- start/stop VM
- **Workspace → Automation** edits and stores ordered template-based node groups, executes SSH provisioning, captures outputs for later groups, imports/exports JSON, and monitors/cancels runs. See [Reusable workspace automations](provisioning.md#reusable-workspace-automations).
- list VM state
- check **Automatically configure CoW disks** to generate per-VM overlays for custom base/local block images, or configure a base and overlay manually in the Start VM form; catalog Base disks already use automatic CoW
- daemon stats
- per-VM host metrics (`host_cpu_pct`, `host_cpu_sec`, `host_mem_bytes`)
- **Manage → Switch** displays live kube-vm-switch registrations as a full-width HTML/CSS 3D switch with a dark metal chassis, green front panel, status lights, and side vents. The view stays 360px tall with a compact port-details table underneath. Its 32 ports are grouped into four banks of eight; additional banks scroll inside the front panel rather than enlarging the chassis. Connected ports glow green, while cleanup-pending ports appear amber. Hover, keyboard-focus, or tap a port to see the VM UID/name, guest MAC, TAP interface, and cleanup status. Connect an existing running/paused VM's TAP NIC or disconnect a VM without stopping it. A configured switch socket and web token are required; NAT NICs cannot be connected. Configured guest MACs are filled automatically; for a guest-selected MAC, enter the actual address used inside the guest, never the host TAP MAC. Registration does not change the guest MAC. Unmatched registrations remain visible but cannot be modified through this daemon. Logical port numbers are display positions, not physical port IDs. The view refreshes every five seconds while open, and manual connections are tracked for removal on VM shutdown.
- Manual switch changes affect the live registration, not saved configurations or checkpoint launch metadata; those retain their recorded switch settings.
- web console attach/input/close
- browse an HTTP service on a running NAT VM via **Web port** (enter its TCP port); the isolated browser session expires after 15 minutes or on disconnect. The guest service must listen on its guest IP, not only localhost. Use HTTPS for the web UI when exposing it remotely. Dynamically constructed root-relative URLs and authentication cookies are not supported by the isolated proxy.

Auth accepted by API when `-web-token` is set:

- `Authorization: Bearer TOKEN_VALUE`
- `X-Auth-Token: <token>`
- query parameter `?token=<token>`

Prefer the `Authorization` header. Tokens in URLs can leak into logs and browser
history; use the query parameter only when required by a legacy client.

## Web API (Current)

### Terminal statistics dashboard

`kubevmctl stats` mirrors the web statistics explorer in the terminal: daemon
summary cards, an instance table, and live `asciigraph` line charts. It refreshes
every five seconds, retains up to 720 samples within a 15-minute window, and
restores the terminal on Ctrl+C. History starts when the command starts; it does
not invent past samples. Redirected output defaults to one snapshot.

Live terminal charts are paged to fit the terminal: press **n/p** to switch graph
pages, **s** to cycle fleet/VM/device sources, and **q** to quit. Wide terminals
use two chart columns. For the complete instance/device table, use `--once`.
The instance table fills the rows remaining below the graphs, automatically
expanding or shrinking when the terminal is resized. An overflow notice reports
instances that do not fit; redirected output and `--once` list every instance.
Instance states use the web UI's default dark-theme colours: running is green,
idle is light blue, paused is amber, and stopped is red. Terminal `list` output
uses the same colours; redirected output stays plain. Set `NO_COLOR` to disable
state colours.

- `kubevmctl stats guest` selects a VM by UID or unique prefix.
- `kubevmctl stats --sources` lists fleet, VM, disk and NIC source identifiers.
- `kubevmctl stats --source vm:guest:disk:0 --metric throughput,iops,latency`
  inspects a disk (device indices are zero-based).
- `kubevmctl stats --source vm:guest:nic:0 --metric network,packets`
  inspects a NIC; RX/TX and read/write remain separate chart series.
- `kubevmctl stats --metric cpu,memory --interval 2s --window 5m`
  selects metrics, refresh interval and visible history.
- `kubevmctl stats --once` prints one plain snapshot, including VM device details
  when a VM source is selected. Rates show **n/a** until a second sample arrives.
- `kubevmctl stats --watch --samples 10` produces ten timed frames even when
  redirected. `--width` and `--height` control graph dimensions.

Metric names: `cpu`, `memory`, `throughput`, `iops`, `latency`, `pending`,
`errors`, `network`, `packets`, `runtime`, `heap`, and `balloon`. Byte axes use
IEC units; I/O and network rates use counter deltas divided by elapsed seconds.
Average interval latency is weighted by completed I/O count. Counter resets,
restarts, disappearing devices and gaps over 20 seconds restart rate sampling.
Unavailable measurements remain gaps, rather than false zero activity.

The CLI uses the control socket's `stats` action, backed by the same daemon/VM
snapshots as the web API. Rebuild/restart the daemon as well as the CLI after
upgrading. Daemon RSS and runtime statistics are measured in the daemon process,
never in the CLI process.

### HTTP endpoints

- `GET /api/v1/vms`
- `POST /api/v1/vms/start`

  Set boolean `auto_cow: true` with `base_disk`, a local `block` image list, or
  `cow_base` without `cow_overlay` to have the daemon choose overlay paths.
  Read-only and explicitly configured CoW blocks are preserved. The option is
  reusable in saved configurations and cannot be combined with snapshots.
  See [Automatic per-VM CoW disks](storage.md#automatic-per-vm-cow-disks).
  - Optional `"activity_timeout":"5m"` automatically pauses continuously idle
    VMs; `"0"` (the default) disables automatic pause. See [Idle state and
    automatic pause](lifecycle.md#idle-state-and-automatic-pause).
  - Opt a TAP NIC into pre-run switch registration with
    `{"nics":[{"tap":"tap0","mac":"02:00:00:00:00:01","switch":true}]}`.
    Requires a configured switch socket and VM web token.
- `POST /api/v1/vms/stop?uid=<uid>`
- `DELETE /api/v1/vms/delete?uid=<uid>` permanently deletes a fully stopped VM
  and its referenced managed CoW overlays. The web UI provides a confirmed
  **Delete VM** action on stopped VMs. Uses the same API authentication as
  stop/start. Requires an exact UID; missing UID returns 400, an unsupported
  service returns 501, and lifecycle/storage conflicts return 409. Base images,
  external overlays, raw disks, snapshots, configurations and unrecognized
  files are preserved. Cleanup failures retain the VM entry for retry.
- `POST /api/v1/vms/activity-timeout` accepts
  `{"uid":"guest","activity_timeout":"5m","activity_disk_timeout":"15m","wake_on_network":true}` to replace the live idle policy, or
  `"activity_timeout":"0"` to disable it. `GET /api/v1/vms` includes each VM's
  `activity_timeout` and `activity_disk_timeout` duration strings,
  `wake_on_network` boolean, and may report `state:"idle"`. Both timers measure
  total idle duration; the disk timer must be `0` or greater than a nonzero
  pause timer. Omitted disk timeout and wake fields default to `0` and `true`.
  Launch payloads accept the same three settings.
- `GET /api/v1/stats`
- `GET /api/v1/automations` returns `{"ok":true,"automations":[...],"runs":[...]}` (including definition snapshots, node states, outputs and captured variables).
- `POST /api/v1/automations` creates/updates a definition. Omit `id` to create; supply its saved `id` to update. The request is a JSON object with `name` and ordered `steps`.
- `DELETE /api/v1/automations?id=<id>` deletes a definition, retaining run history and VMs.
- `POST /api/v1/automations/runs` with `{"id":"<automation-id>"}` starts an asynchronous run and returns HTTP 202 with `{"ok":true,"run":{...}}`. All referenced templates are resolved before creating VMs; concurrent runs are rejected.
- `DELETE /api/v1/automations/runs?id=<run-id>` requests cancellation of an active run. These endpoints require a configured web token and never allow anonymous access. Poll the collection endpoint for progress.
- `GET /api/v1/switch/ports` lists current switch registrations from the configured Unix socket, returning `{"ok":true,"ports":[...]}` with `id`, `interface`, `mac`, `ifindex`, and optional `cleanup_pending`.
- `POST /api/v1/switch/ports` connects an existing VM NIC; `DELETE /api/v1/switch/ports` disconnects it. Both accept `{"uid":"guest","nic_index":0}`, with a zero-based index into `network_interfaces`. The server derives the TAP from the VM. For POST, optional `guest_mac` must match its configured guest MAC, or supply the actual guest-selected MAC if none is configured. Removal matches the actual switch registration. These endpoints require a configured switch socket and web token. Errors, including socket failures and ownership conflicts, are returned explicitly.
- `POST /api/v1/console/open?uid=<uid>`
- `GET /api/v1/console/poll?id=<session_id>`
- `POST /api/v1/console/input?id=<session_id>`
- `POST /api/v1/console/close?id=<session_id>`
- `POST /api/v1/vms/port?uid=<uid>&port=<tcp_port>` creates a short-lived guest HTTP proxy URL; `DELETE /api/v1/vms/port?id=<session_id>` revokes it. The URL is a capability: treat it as private.

## Notes

Example automation definition (replace the template ID with one from
`GET /api/v1/configs/global` whose `source` is `template`):

```json
{
  "name": "Bootstrap then join workers",
  "steps": [
    {
      "name": "control",
      "template": "saved-kubernetes-template",
      "count": 1,
      "user": "root",
      "accept_new_host_key": true,
      "overrides": {"mem": 2048, "cpu": 2, "mac": "{{vm.mac}}"},
      "commands": [
        {"script": "kubeadm init"},
        {"script": "kubeadm token create --print-join-command", "capture": "join"}
      ]
    },
    {
      "name": "workers",
      "template": "saved-kubernetes-template",
      "count": 2,
      "user": "root",
      "accept_new_host_key": true,
      "commands": [{"script": "{{control.join}}"}]
    }
  ]
}
```

This example assumes Kubernetes prerequisites are already installed; configure
the network, container runtime and CNI for your environment. Each step also
accepts `host` (guest IP override), `port`, `host_key` (SHA256 fingerprint),
`ready_timeout_sec` and `command_timeout_sec`. Either a fingerprint or explicit
first-use trust is required. Definition bodies are limited to 1 MiB and reject
unknown fields; command scripts are limited to 64 KiB.

- shutdown paths are defensive and include panic recovery in API and VM close wrappers to avoid daemon crashes from stop requests.
- the firmware path is experimental and not a full PC BIOS/UEFI platform emulation.
- this project currently focuses on Linux amd64 hosts.

## Troubleshooting

- `kube-vmctl: vm: instance is not running`: check `kube-vmctl list` for valid UID.
- web API `unauthorized`: provide token matching `-web-token`.
- KVM open/compat errors: verify host virtualization support and `/dev/kvm` access.
- TAP failures: verify privileges and host network policy.
