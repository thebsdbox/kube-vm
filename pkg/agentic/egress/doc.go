// Package egress enforces hostname-level egress policy for kube-vm NAT-mode
// VMs.
//
// Guest DNS (UDP/TCP 53), HTTPS (TCP 443) and HTTP (TCP 80) traffic is
// redirected with iptables DNAT to small proxies listening on the host side of
// the VM's TAP device. All other forwarded guest traffic, and guest traffic to
// other host services (web UI, sshd, ...), is dropped.
//
// Filtering is based solely on names: the DNS question name, the TLS
// ClientHello SNI and the HTTP Host header. Traffic is never decrypted. The
// proxies resolve the name themselves and connect only to safe public
// addresses, never to the address the guest targeted, which defeats DNS
// rebinding and SNI/IP mismatches. Known limitations:
//
//   - ECH and DoH/DoT to resolvers that are not allowlisted are denied by their
//     outer SNI; ClientHellos without SNI are always denied.
//   - QUIC (UDP 443) is dropped, so clients fall back to TCP.
//   - Domain fronting through a shared front-end of an allowlisted name, and
//     further requests on an approved keep-alive HTTP connection, are not
//     inspected.
//   - DNS queries for subdomains of allowlisted domains are forwarded, so data
//     exfiltration through DNS labels under those domains remains possible.
package egress
