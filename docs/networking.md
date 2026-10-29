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
- Additional NAT interfaces use distinct UID-derived subnets. The top-level
  `nat_guest_ip` reports the first NAT interface; `network_interfaces` includes
  each NAT interface's address and gateway.
- Guest IP hint and gateway are exposed in VM stats (`nat_guest_ip`, `nat_gateway`, `nat_subnet`).
