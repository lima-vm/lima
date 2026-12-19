---
title: Usernet daemon plugins
weight: 4
---

> **Warning**
> Support for usernet daemon plugins is experimental

A usernet daemon plugin serves a [user-v2 network]({{< ref "/docs/config/network/user-v2" >}})
in place of `limactl usernet`, for example to send all guest traffic through a VPN.

## Plugin Discovery

A network with `daemon: <name>` in `networks.yaml` is served by the executable
`lima-usernet-<name>`, looked up in `<PREFIX>/libexec/lima` (and `<PREFIX>/lib/lima`
for Homebrew). `<name>` is a plain name, not a path.

Lima runs the plugin with your privileges, so like `paths.socketVMNet` it must
be a regular executable file that, together with every parent directory, is
owned by root and not writable by anyone else.

## Interface

Lima starts the plugin with the same flags as `limactl usernet`:

| Flag | Description |
|------|-------------|
| `-p` | PID file to write |
| `-e` | Unix socket serving the `limactl usernet` HTTP API |
| `--listen-qemu` | Unix socket for QEMU guests |
| `--listen` | Unix socket for file-descriptor based guests (VZ) |
| `--subnet` | Network address, such as `192.168.130.0/24` |
| `--leases` | Optional static DHCP leases |

The guest uses the `--subnet` address plus two (`192.168.130.2` above) as its
gateway and DNS server.
