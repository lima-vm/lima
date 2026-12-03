---
title: Breaking changes
weight: 20
---

## v2.4.0
- `net.ipv4.ip_unprivileged_port_start` in the guest was changed from `0` to `23`, so only root can bind ports 1-22,
  including the SSH port. Rootless containers can no longer publish these ports; to get the old behavior back, set
  `net.ipv4.ip_unprivileged_port_start: 0` under `sysctls` in `lima.yaml`.
  Guests without systemd, such as Alpine, had the value of the distro (`1024`); to keep it, set the key to `null`.
  This also applies to existing instances, from their next start.
- Lima now sets `fs.inotify.max_user_instances` to `512` and `fs.inotify.max_user_watches` to `524288` in the guest, and
  replaces local changes to `/etc/sysctl.d/99-lima.conf` on every start, except in plain mode. This also applies to
  existing instances. The file takes precedence over files that sort before it, such as `99-inotify.conf`, even when
  they set higher limits. Move such settings to `sysctls` in `lima.yaml`.
- The `param` values in `$LIMA_HOME/_config/default.yaml` and `$LIMA_HOME/_config/override.yaml` are now
  visible to `{{.Param.Key}}` in all templated settings, consistently with `$PARAM_Key` in provisioning scripts.
  A value in `override.yaml` replaces the one in the instance's `lima.yaml`. This also affects existing instances
  on the next start. Previously, only `message` used these values; the other settings (e.g. `mounts`, `provision`)
  only saw the `param` values of the instance's own `lima.yaml`.

## v2.3.0
- The experimental `_LIMA_WINDOWS_EXTRA_PATH` environment variable was removed. It prepended directories to
  `limactl.exe`'s own PATH on Windows hosts, leaving the calling shell's PATH untouched. Put them on `PATH`
  instead.
- The `SnapshotManager.ListSnapshots()` method now returns structured snapshot metadata instead of raw text.
  `ApplySnapshot()` and `DeleteSnapshot()` now identify snapshots by ID instead of tag. External drivers must
  update their snapshot implementations and regenerate their protobuf bindings.
- The SSH host key of the guest is now verified. Lima pins the host key (`ssh-ed25519` when the guest has one) that the guest presents
  on the first boot in `~/.lima/<instance>/ssh.known_hosts`, and verifies the key on the later boots.
  The guest must keep its host key across reboots; for cloud-init, Lima writes `ssh_deletekeys: false` into
  `/etc/cloud/cloud.cfg.d/99_lima_ssh_keep_host_keys.cfg` in the guest.
  For an instance created with an older version of Lima, the key is pinned on the first boot with this version.
  See also [SSH]({{< ref "/docs/usage/ssh" >}}).

## v2.2.0
- The default [`socket_vmnet` group]({{< ref "/docs/config/network/managed/macos" >}}) in `networks.yaml` was changed from `everyone` to
  `admin`. A non-admin user must set `group` to a group they belong to (e.g. `staff`).
- The default VM driver on Windows hosts was changed from `wsl2` to `qemu`,
  as `wsl2` is not compatible with most templates.
- External driver transport was reworked:
  - The `Driver.FillConfig()` method was removed; its logic was merged into `Driver.Configure()`,
    which now returns `(*ConfiguredDriver, error)`.
  - The external driver gRPC server socket moved from the OS temp directory (`/tmp/lima-driver-<name>-<pid>.sock`)
    to the instance directory (`~/.lima/<instance>/lima-driver-<name>.sock`).
  - External driver authors must update their drivers to match the new `driver.Driver` interface.

## [v2.0.0](https://github.com/lima-vm/lima/releases/tag/v2.0.0)
- `/tmp/lima` is no longer mounted by default.
- SSH port is no longer hard-coded to 60022 for the "default" instance.
- Port forwarding with `sudo nerdctl run -p` no longer works with nerdctl prior to v2.1.6.
- The default of `guestIPMustBeZero` was changed from `false` to `true` when `guestIP` is `0.0.0.0`.

## [v1.1.0](https://github.com/lima-vm/lima/releases/tag/v1.1.0)
- The `lima-additional-guestagent` package was split from the main `lima` package.

## [v1.0.0](https://github.com/lima-vm/lima/releases/tag/v1.0.0)
- The default [VM type]({{< ref "/docs/config/vmtype" >}}) was changed from `qemu` to `vz` on macOS hosts with the support for `vz`.
- The default [mount type]({{< ref "/docs/config/mount" >}}) was changed from `reverse-sshfs` to `virtiofs` for `vz`, `9p` for `qemu`.
- `socket_vmnet` binary has to be strictly owned by root.
- The default value of `ssh.loadDotSSHPubKeys` was changed from `true` to `false`.
- Several templates were removed or renamed.

## [v0.22.0](https://github.com/lima-vm/lima/releases/tag/v0.22.0)
- Support for `vde_vmnet` was dropped in favor of `socket_vmnet`.

## [v0.3.0](https://github.com/lima-vm/lima/releases/tag/v0.3.0)
- `limactl start` no longer starts a VM in the foreground.

See also <https://github.com/lima-vm/lima/releases>.
