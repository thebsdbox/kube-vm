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
- expand **Workspace** → **Instances** for a live tree of VMs and their running, paused, or stopped status. Selecting a VM opens its own workspace with compact vCPU, memory, and uptime details, always-visible lifecycle controls, read-only configuration, a terminal targeted to that VM, and VM-only statistics/history sources. Use **Open Console** to connect; switching VMs disconnects the previous terminal. **Back to all instances** returns to the fleet overview. **New instance** is also under **Workspace**.
- utilization history graphs use live samples collected in the browser every five seconds; choose a source, metric, and time window under **Statistics** → **Show History** (history is cleared on reload)
- start/stop VM
- list VM state
- configure a copy-on-write base image and overlay file from the Start VM form
- daemon stats
- per-VM host metrics (`host_cpu_pct`, `host_cpu_sec`, `host_mem_bytes`)
- web console attach/input/close
- browse an HTTP service on a running NAT VM via **Web port** (enter its TCP port); the isolated browser session expires after 15 minutes or on disconnect. The guest service must listen on its guest IP, not only localhost. Use HTTPS for the web UI when exposing it remotely. Dynamically constructed root-relative URLs and authentication cookies are not supported by the isolated proxy.

Auth accepted by API when `-web-token` is set:

- `Authorization: Bearer TOKEN_VALUE`
- `X-Auth-Token: <token>`
- query parameter `?token=<token>`

Prefer the `Authorization` header. Tokens in URLs can leak into logs and browser
history; use the query parameter only when required by a legacy client.

## Web API (Current)

- `GET /api/v1/vms`
- `POST /api/v1/vms/start`
  - Opt a TAP NIC into pre-run switch registration with
    `{"nics":[{"tap":"tap0","mac":"02:00:00:00:00:01","switch":true}]}`.
    Requires a configured switch socket and VM web token.
- `POST /api/v1/vms/stop?uid=<uid>`
- `GET /api/v1/stats`
- `POST /api/v1/console/open?uid=<uid>`
- `GET /api/v1/console/poll?id=<session_id>`
- `POST /api/v1/console/input?id=<session_id>`
- `POST /api/v1/console/close?id=<session_id>`
- `POST /api/v1/vms/port?uid=<uid>&port=<tcp_port>` creates a short-lived guest HTTP proxy URL; `DELETE /api/v1/vms/port?id=<session_id>` revokes it. The URL is a capability: treat it as private.

## Notes

- shutdown paths are defensive and include panic recovery in API and VM close wrappers to avoid daemon crashes from stop requests.
- the firmware path is experimental and not a full PC BIOS/UEFI platform emulation.
- this project currently focuses on Linux amd64 hosts.

## Troubleshooting

- `kube-vmctl: vm: instance is not running`: check `kube-vmctl list` for valid UID.
- web API `unauthorized`: provide token matching `-web-token`.
- KVM open/compat errors: verify host virtualization support and `/dev/kvm` access.
- TAP failures: verify privileges and host network policy.
