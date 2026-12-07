---
title: Managed networks (macOS)
weight: 10
aliases:
  - /docs/config/network/vmnet/
---

| ⚡ Requirement    | macOS |
|-------------------|-------|

VMNet assigns a "real" IP address that is reachable from the host.

On Linux hosts, the same `shared`, `host` and `bridged` networks are provided by
[lima-privileged-net]({{< ref "/docs/config/network/managed/linux" >}}) instead.

For [VZ]({{< ref "/docs/config/vmtype#vz" >}}) instances, the [vzNAT]({{< ref "/docs/config/network/vznat" >}})
network is easier to set up, as it needs neither `socket_vmnet` nor the `sudoers` file.

To connect to a `socket_vmnet` daemon that is not controlled by Lima, see
[Unmanaged networks]({{< ref "/docs/config/network/unmanaged" >}}).

## socket_vmnet
### Managed (192.168.105.0/24)

[`socket_vmnet`](https://github.com/lima-vm/socket_vmnet) can be used for adding another guest IP that is accessible from the host and other guests,
without depending on vz.
It must be installed according to the instruction provided on https://github.com/lima-vm/socket_vmnet.

Note that installation using Homebrew is not secure and not recommended by the Lima project.
Homebrew installation will only work with Lima if password-less `sudo` is enabled for the current user.
The `limactl sudoers` command requires that `socket_vmnet` is installed into a secure path only
writable by `root` and will reject `socket_vmnet` installed by Homebrew into a user-writable location.

```bash
# Install socket_vmnet as root from source to /opt/socket_vmnet
# using instructions on https://github.com/lima-vm/socket_vmnet
# This assumes that Xcode Command Line Tools are already installed
git clone https://github.com/lima-vm/socket_vmnet
cd socket_vmnet
# Change "v1.2.2" to the actual latest release in https://github.com/lima-vm/socket_vmnet/releases
git checkout v1.2.2
make
sudo make PREFIX=/opt/socket_vmnet install.bin

# Set up the sudoers file for launching socket_vmnet from Lima
limactl sudoers >etc_sudoers.d_lima
less etc_sudoers.d_lima  # verify that the file looks correct
sudo install -o root etc_sudoers.d_lima /etc/sudoers.d/lima
rm etc_sudoers.d_lima
```

> **Note**
>
> Lima before v0.12 used `vde_vmnet` for managing the networks.
> `vde_vmnet` is no longer supported.
>
> Lima v0.14.0 and later used to also accept `socket_vmnet` installations if they were
> owned by the `admin` user. Starting with v1.0.0 only `root` ownership is acceptable.

The networks are defined in `$LIMA_HOME/_config/networks.yaml`. If this file doesn't already exist, it will be created with these default
settings:

<details>
<summary>Default</summary>

<p>

```yaml
# Path to socket_vmnet executable. Because socket_vmnet is invoked via sudo it should be
# installed where only root can modify/replace it. This means also none of the
# parent directories should be writable by the user.
#
# The varRun directory also must not be writable by the user because it will
# include the socket_vmnet pid file. Those will be terminated via sudo, so replacing
# the pid file would allow killing of arbitrary privileged processes. varRun
# however MUST be writable by the daemon user.
#
# None of the paths segments may be symlinks, why it has to be /private/var
# instead of /var etc.
paths:
# socketVMNet requires Lima >= 0.12 .
  socketVMNet: /opt/socket_vmnet/bin/socket_vmnet
  varRun: /private/var/run/lima
  sudoers: /private/etc/sudoers.d/lima

# The group that is allowed to run socket_vmnet via sudo and to access the
# socket_vmnet socket (macOS only; ignored on other platforms). Non-admin users
# must set this to a group they belong to (e.g. "staff").
group: admin

networks:
  shared:
    mode: shared
    gateway: 192.168.105.1
    dhcpEnd: 192.168.105.254
    netmask: 255.255.255.0
  bridged:
    mode: bridged
    interface: en0
    # bridged mode doesn't have a gateway; dhcp is managed by outside network
  host:
    mode: host
    gateway: 192.168.106.1
    dhcpEnd: 192.168.106.254
    netmask: 255.255.255.0
```

</p>

</details>

Instances can then reference these networks:

{{< tabpane text=true >}}
{{% tab header="CLI" %}}
```bash
limactl start --network=lima:shared
```
{{% /tab %}}
{{% tab header="YAML" %}}
```yaml
networks:
  # Lima can manage the socket_vmnet daemon for networks defined in $LIMA_HOME/_config/networks.yaml automatically.
  # The socket_vmnet binary must be installed into a secure location only alterable by the "root" user.
  # - lima: shared
  #   # MAC address of the instance; lima will pick one based on the instance name,
  #   # so DHCP assigned ip addresses should remain constant over instance restarts.
  #   macAddress: ""
  #   # Interface name, defaults to "lima0", "lima1", etc.
  #   interface: ""
```
{{% /tab %}}
{{< /tabpane >}}

The network daemon is started automatically when the first instance referencing them is started,
and will stop automatically once the last instance has stopped. Daemon logs will be stored in the
`$LIMA_HOME/_networks` directory.

Since the commands to start and stop the `socket_vmnet` daemon requires root, the user either must
have password-less `sudo` enabled, or add the required commands to a `sudoers` file. This can
be done via:

```shell
limactl sudoers >etc_sudoers.d_lima
less etc_sudoers.d_lima  # verify that the file looks correct
sudo install -o root etc_sudoers.d_lima /etc/sudoers.d/lima
rm etc_sudoers.d_lima
```

The generated file allows only the exact `socket_vmnet` command lines for the
networks defined in `networks.yaml`. Re-run `limactl sudoers` and re-install the
file whenever `networks.yaml` changes, otherwise Lima reports that the `sudoers`
file is out of sync and refuses to start the networks.

The `sudoers` file grants the members of the `group` configured in `networks.yaml`
permission to run `socket_vmnet` as root. Since Lima v2.2, `group` defaults to
`admin` instead of `everyone`, so the permission is no longer granted to non-admin
and non-local accounts. A non-admin user must set `group` to a group they belong
to (e.g. `staff`).

{{% alert title="Note" color="warning" %}}
Existing installations keep whatever `group` is already written in
`$LIMA_HOME/_config/networks.yaml` (the file is never rewritten once it exists).
To narrow an existing `group: everyone`, edit the field, make sure every user of
the networks is a member of the new group, and regenerate the `sudoers` file with
the command above.
{{% /alert %}}

For `shared` and `host` networks, the IP address is automatically assigned by macOS's bootpd.
If the IP address is not assigned, try the following commands:
```bash
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --add /usr/libexec/bootpd
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --unblock /usr/libexec/bootpd
```

### Modes

The `mode` of a network in `networks.yaml` selects the vmnet.framework mode that
`socket_vmnet` is started with (`--vmnet-mode`). One `socket_vmnet` daemon runs
per network.

#### shared (192.168.105.0/24)

Guests reach the host, the other guests on the same network, and the outside
world through NAT provided by macOS. The host is the gateway (`192.168.105.1`),
and guests get an address up to `dhcpEnd` from macOS's `bootpd`. The guests are
reachable from the host, but not from other hosts on the LAN.

#### host (192.168.106.0/24)

Guests reach the host and the other guests on the same network, but the network
is not routed to the outside world.

An instance also has the default user-mode network, but with the default
`metric` it no longer provides outbound connectivity: the DHCP server of the
`host` network advertises the guest's own address as the gateway, and that
default route (metric 100) is preferred over the one of the user-mode network
(metric 200). Set a `metric` higher than 200 on the `host` network to keep
outbound connectivity, while the guest stays reachable from the host and from
the other guests on the same network:

```yaml
networks:
- lima: host
  metric: 300
```

#### bridged

Attaches the instance to the physical host interface named by `interface`, so
that it gets an address from the outside network's DHCP server rather than from
`bootpd`, and is reachable from the LAN. For that reason `gateway`, `dhcpEnd`
and `netmask` are ignored for a `bridged` network.

Unlike on Linux, `interface` names a physical interface rather than an existing
bridge; no bridge has to be created beforehand. `interface` has no default:
`en0` is only the value written into the generated `networks.yaml`, so it must
be set for every `bridged` network. Set it to the interface that is connected to
the LAN if that is not `en0` (see `networksetup -listallhardwareports`).
The `sudoers` file authorizes the exact interface, so regenerate and re-install
it with `limactl sudoers` after changing `interface`.

{{% alert title="Warning" color="warning" %}}
A bridged instance is exposed to every host on the LAN.
{{% /alert %}}
