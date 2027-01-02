---
title: VZ
weight: 2
---

| ⚡ Requirement | Lima >= 0.14, macOS >= 13.0 |
|-------------------|-----------------------------|

"vz" option makes use of native virtualization support provided by macOS Virtualization.Framework.

"vz" has been the default driver for macOS hosts since Lima v1.0.

An example configuration (no need to be specified manually):
{{< tabpane text=true >}}
{{% tab header="CLI" %}}
```bash
limactl start --vm-type=vz
```
{{% /tab %}}
{{% tab header="YAML" %}}
```yaml
vmType: "vz"

base:
- template:_images/ubuntu
- template:_default/mounts
```
{{% /tab %}}
{{< /tabpane >}}
### Caveats
- "vz" option is only supported on macOS 13 or above
- Virtualization.framework doesn't support running "intel guest on arm" and vice versa

### Known Issues
- "vz" doesn't support `legacyBIOS: true` option.
- When running lima using "vz", `${LIMA_HOME}/<INSTANCE>/serial.log` will not contain kernel boot logs
- On Intel Mac with macOS prior to 13.5, Linux kernel v6.2 (used by Ubuntu 23.04, Fedora 38, etc.) is known to be unbootable on vz.
  kernel v6.3 and later should boot, as long as it is booted via GRUB.
  https://github.com/lima-vm/lima/issues/1577#issuecomment-1565625668
  The issue is fixed in macOS 13.5.

### Memory reclaim

| ⚡ Requirement | Lima >= 2.4 (built with the macOS SDK >= 27), macOS >= 27.0, Linux guest |
|---------------|---------------------------------------------------------------------------|

Lima automatically returns the memory that the guest has used and does not need anymore to macOS, using a memory balloon.
No configuration is needed. The guest kernel needs the `virtio_balloon` driver.

- The memory is reclaimed when it was free for 30 seconds. The page cache of the guest is not reclaimed.
  25% of the memory (minimum: 256MiB) is left free for the guest, so nothing may be reclaimed from very small guests.
- The guest gets all the memory back in a few seconds when half of that is used.
- macOS discards the reclaimed memory when it needs memory for something else.
  Until then, the memory is still shown as the memory of the VM (e.g., in Activity Monitor).

To disable this:

```yaml
vmOpts:
  vz:
    memoryReclaim: false
```
