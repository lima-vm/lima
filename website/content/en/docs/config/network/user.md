---
title: Default user-mode network
weight: 30

---

By default Lima only enables the user-mode networking aka "slirp".

The subnet is hard-coded to `192.168.5.0/24`.
Use [`user-v2`]({{< ref "/docs/config/network/user-v2" >}}) network to customize the subnet.

## Guest IP (192.168.5.15)

The guest IP address is set to `192.168.5.15`.

This IP address is not accessible from the host by design.

Use [vzNAT]({{< ref "/docs/config/network/vznat" >}}) or [managed networks]({{< ref "/docs/config/network/managed" >}}) to allow accessing the guest IP from the host and other guests.

## Host IP (192.168.5.2)

The loopback addresses of the host is `192.168.5.2` and is accessible from the guest as `host.lima.internal`.

This includes services that listen only on the host's `127.0.0.1`. To block this, for example for a guest that runs untrusted code, set `networkOpts.hostLoopback: false` (available since Lima v2.3) in `lima.yaml`:

```yaml
networkOpts:
  hostLoopback: false
```

DNS, outbound connections to other hosts and `limactl shell` keep working. Connections to `host.lima.internal` are refused instead.
A host service that listens on all interfaces is still reachable through the host's LAN address.
A proxy on the host's loopback (for example `http_proxy=http://127.0.0.1:3128`), whether it comes from the host's network settings, `env`, or `propagateProxyEnv`, becomes unreachable from the guest.

`networkOpts.hostLoopback: false` is only supported with `vmType: vz`, and not with a [`user-v2`]({{< ref "/docs/config/network/user-v2" >}}) network.

## DNS (192.168.5.3)

If `hostResolver.enabled` in `lima.yaml` is true, then the hostagent is going to run a DNS server over tcp and udp - each on a separate randomly selected free port. This server does a local lookup using the native host resolver, so it will deal correctly with VPN configurations and split-DNS setups, as well as mDNS, local `/etc/hosts` etc. For this the hostagent has to be compiled with `CGO_ENABLED=1` as default Go resolver is [broken](https://github.com/golang/go/issues/12524).

These tcp and udp ports are then forwarded via iptables rules to `192.168.5.3:53`, overriding the DNS provided by QEMU via slirp.

Currently following request types are supported:

- A
- AAAA
- CNAME
- TXT
- NS
- MX
- SRV

For all other queries hostagent will redirect the query to the nameservers specified in `/etc/resolv.conf` (or, if that fails - to `8.8.8.8` and `1.1.1.1`).

DNS over tcp is rarely used. It is usually only used either when user explicitly requires it, or when request+response can't fit into a single UDP packet (most likely in case of DNSSEC), or in the case of certain management operations such as domain transfers. Neither DNSSEC nor management operations are currently supported by a hostagent, but on the off chance that the response may contain an unusually long list of records - hostagent will also listen for the tcp traffic.

During initial cloud-init bootstrap, `iptables` may not yet be installed. In that case the repo server is determined using the slirp DNS. After `iptables` has been installed, the forwarding rule is applied, switching over to the hostagent DNS.

If `hostResolver.enabled` is false, then DNS servers can be configured manually in `lima.yaml` via the `dns` setting. If that list is empty, then Lima will either use the slirp DNS (on Linux), or the nameservers from the first host interface in service order that has an assigned IPv4 address (on macOS).

### Custom hostnames

Use `hostResolver.hosts` to map names to IP addresses or other hostnames. Mapping values support
the same host template variables as mount locations: `{{.Name}}`, `{{.Dir}}`, `{{.Home}}`, `{{.UID}}`,
`{{.User}}`, `{{.Param.Key}}`, `{{.GlobalTempDir}}`, and `{{.TempDir}}`.

```yaml
hostResolver:
  hosts:
    server.internal: "lima-{{ .Name }}.internal"
    static.internal: 192.0.2.1
```

For an instance named `server1`, `server.internal` resolves through `lima-server1.internal`.
Static hostnames and IP addresses remain unchanged. Values are expanded after merging default,
instance, and override configurations, with override entries taking precedence over instance entries,
and instance entries over defaults.

As with other templated fields, template parse or execution errors produce a warning and leave the
original value unchanged. Unknown variables render as `<no value>`.

### Search domains

For `vmType: vz`, `vmType: krunkit`, and [`user-v2`]({{< ref "/docs/config/network/user-v2" >}}) networks, Lima passes the host's DNS search domains from `/etc/resolv.conf` to the guest via DHCP. On `vmType: qemu`, by default, Lima does not pass search domains on QEMU's slirp network.

Lima includes the domains in their original order, up to the search list limits of macOS `resolver(5)`: six domains and 256 characters in total.
Exceeding these limits can make the DHCP reply too large for the guest to process, preventing it from obtaining an IP address.
On Windows, Lima does not pass any search domains.
