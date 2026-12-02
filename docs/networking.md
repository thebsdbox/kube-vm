# Network VMs

Configure TAP, NAT, multiple interfaces, DHCP and guest connectivity.

[Guide index](../README.md) · [Install & build](install.md) · [Configure the services](configuration.md) · [Build & sign images](images.md) · [Run & control VMs](running.md) · [Provision guest files & SSH](provisioning.md) · [Pause & checkpoint](lifecycle.md) · [Storage & boot options](storage.md) · [Network VMs](networking.md) · [Web UI & API](web-api.md)

## Networking (TAP)

Attach virtio-net backed by TAP:

```sh
./bin/kube-vmctl start -kernel ./bzImage -initrd ./initrd.cpio.gz -tap tap0
```

If TAP does not exist, kube-vm attempts to create it via `/dev/net/tun`.

The web UI's **Network interfaces** section can add or remove NIC rows before
launch. Each row chooses NAT or TAP from a dropdown. TAP names default to
`<VM UID>-<interface number>` (shortened with a hash if needed to fit Linux's
15-character limit), and can be overridden with a custom name. vhost-net
remains unavailable. The VM start API and saved configurations accept a `nics` array:

```json
{"nics":[{"nat":true},{"tap":"tap1"}]}
```

Optionally set a guest MAC on each interface (or click **Generate** beside
the MAC field in the web UI), for example
`{"nics":[{"nat":true,"mac":"02:00:00:00:00:01"}]}`. For the single-NIC
command-line path, use `--mac 02:00:00:00:00:01` with `--nat` or `--tap`
(`kube-vm` also accepts `-mac` with `-nat` or `-tap`). The API's legacy
single-NIC payload accepts top-level `mac` alongside `nat` or `tap`.
MACs must be unique unicast Ethernet addresses. With no MAC specified,
virtio-net does not advertise a MAC and the guest kernel selects one.
The host TAP interface's MAC is separate from the guest MAC.

To opt a TAP NIC into kube-vm-switch forwarding, configure the VM daemon's
`kube_vm.switch_socket` (or `kube-vm -switch-socket`) to point to the separate
switch daemon's Unix socket, usually `/run/kube-vm-switch/control.sock`.
Supply a guest MAC and select **Add to kube-vm-switch before boot** on that TAP
row in the web UI, or run:

```sh
kube-vmctl start --tap tap0 --mac 02:00:00:00:00:01 --switch --detach
```

The start API accepts `{"nics":[{"tap":"tap0","mac":"02:00:00:00:00:01","switch":true}]}`
(or legacy top-level `tap`, `mac`, and `switch`). Switch selection requires a
TAP and guest MAC, not NAT. The VM daemon brings the TAP up, registers each
selected NIC as `<VM UID>.eth<index>` before running the guest, and fails
startup if any registration fails. It unregisters after the VM stops; the
switch also retires registrations when TAP links disappear. Failed removals
are reported and can be retried by stopping the VM again. Switch registrations are in-memory: after a switch
restart, stop and restart affected VMs to register again. The VM daemon needs
access to the switch socket; the CLI and browser do not. The web action
requires a configured VM web token. The checkbox remains visible but disabled
when the socket or web token is not configured; the launch form explains how
to enable it. Restart the VM daemon after changing its configuration.

Each active row becomes a separate virtio-MMIO NIC in the guest. The existing
`-nat`/`-tap` flags and top-level API fields still configure a single NIC when
`nics` is omitted. This is boot-time configuration, not device hotplug. Guest
images must configure each additional interface (for example via DHCP or
static addressing). VM details expose the interfaces in `network_interfaces`;
`nics` in VM details remains the per-interface traffic counters.

`-vhost-net` is accepted by both `kube-vm` and `kube-vmctl`, but current builds reject it at runtime because kernel vhost queue wiring has not been implemented yet.

## Networking (NAT)

Enable Linux host-side NAT with automatic TAP creation:

```sh
./bin/kube-vmctl start -kernel ./bzImage -initrd ./initrd.cpio.gz -nat
```

NAT mode configures:

- per-VM TAP interface
- host IPv4 forwarding
- `iptables` forwarding and masquerade rules

Notes:

- `-nat` and `-tap` are mutually exclusive.
- NAT mode runs a DHCP service per NAT interface and hands out one lease on each.
- Each NAT interface gets a /30 in `10.249.0.0/16` derived from the VM's network
  identity. If that subnet is already used on the host (for example by another
  VM with a colliding identity, concurrent direct boots, or a restored
  checkpoint whose original is still running), the next free /30 is used.
- Additional NAT interfaces use distinct UID-derived subnets. The top-level
  `nat_guest_ip` reports the first NAT interface; `network_interfaces` includes
  each NAT interface's address and gateway.
- Guest IP hint and gateway are exposed in VM stats (`nat_guest_ip`, `nat_gateway`, `nat_subnet`).

### Diagnosing missing leases and stale firewall rules

If a guest repeatedly sends DHCP DISCOVER but the daemon never logs a request
at `-log-level debug`, check `sudo iptables -vnxL INPUT --line-numbers` for a
matching DROP **before** the DHCP allow. A stale FORWARD drop on the same TAP
can also block traffic after the lease. Rules match TAP *names*, not kernel
interface identities. NAT now creates a fresh `kvn…` name on each attachment
instead of reusing `tap0`, `tap1`, etc. Use the actual TAP from VM stats when
tracing packets. Plain `-tap` attachments still use the configured name.

On normal stop, kube-vm deletes its rules and closes the TAP fd. If it is
killed before cleanup, the kernel releases the private TAP but iptables rules
can survive. With VM starts/stops quiesced, run `sudo python3 scripts/prune-nat-rules.py`
to preview exact deletions. Add `--apply` after review. This only selects
IPv4/IPv6 rules tagged by kube-vm for private NAT interfaces no longer present.

Older releases did not tag their rules. On upgrade, inspect `sudo iptables-save`,
`sudo ip6tables-save` and `ip tuntap list`. Match old TAPs and `10.249.*` /30s
against VM logs and other workloads before deleting any rule by its exact
specification (`iptables [-t nat] -D CHAIN ...`). A down TAP or a matching
address alone is not proof of ownership. Don't flush shared firewall chains.
