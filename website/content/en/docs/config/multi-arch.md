---
title: Intel-on-ARM and ARM-on-Intel
weight: 20
---

Lima supports several modes for running Intel-on-ARM and ARM-on-Intel:
- [System emulation](#system-emulation): runs a whole VM of a foreign architecture. Slow, but compatible.
  - [Hybrid Hypervisor (experimental)](#hybrid-hypervisor): accelerates Intel VMs on ARM Mac.
- [User-mode emulation](#user-mode-emulation): runs containers (or binaries) of a foreign architecture in a native VM. Faster than system emulation, but less compatible.
  - [Rosetta](#rosetta): runs Intel containers (or binaries) in an ARM VM on ARM Mac. Faster than QEMU.

## [System emulation: Intel VM on ARM Host / ARM VM on Intel Host](#system-emulation) {#system-emulation}
<a id="slow-mode"></a>

This mode was previously called "Slow mode" in this documentation.

| ⚡ Requirement | QEMU, lima-additional-guestagents |
|---------------|-----------------------------------|

Lima can run a VM with a foreign architecture, using [QEMU]({{< ref "/docs/config/vmtype/qemu" >}}).

For [port forwarding]({{< ref "/docs/config/port" >}}), the [`lima-additional-guestagents`]({{< ref "/docs/installation" >}}) package has to be installed on the host.

An example configuration:
{{< tabpane text=true >}}
{{% tab header="CLI" %}}
```bash
limactl start --name=x86_64 --vm-type=qemu --arch=x86_64 --plain
```

See the YAML tab for the explanation of the corresponding CLI flags.
{{% /tab %}}
{{% tab header="YAML" %}}
```yaml
# Starting with Lima v2.0, `vmType` has to be expclitly set to "qemu" on non-Linux hosts.
vmType: "qemu"

# Supported architectures:
#   Non-experimental: aarch64, x86_64
#   Experimental:     armv7l, ppc64le, riscv64, s390x
#
# containerd is not automatically installed for the experimental architectures.
arch: "x86_64"

# A slow host may need `plain` to disable mounts, port forwards, and containerd, so as to avoid timeout.
plain: true

base:
- template:_images/ubuntu
```
{{% /tab %}}
{{< /tabpane >}}

Running a VM with a foreign architecture is extremely slow.
Consider using [User-mode emulation](#user-mode-emulation) or [Rosetta](#rosetta) whenever possible.

### [Hybrid Hypervisor: faster Intel VM on ARM Mac (experimental)](#hybrid-hypervisor) {#hybrid-hypervisor}

| ⚡ Requirement | QEMU (patched), macOS >= 15, ARM |
|---------------|----------------------------------|

> **Warning**
> Experimental. This uses a QEMU patched outside upstream, and it is not part of a Lima release.

[lima-hybrid-hypervisor](https://github.com/lima-vm/lima-hybrid-hypervisor) runs x86_64 VMs on Apple silicon
several times faster than QEMU's TCG emulator (e.g., about 9 times faster for compiling C code),
using [Hybrid Hypervisor](https://github.com/nfzerox/VirtualIntelMacOnAppleSilicon) as an accelerator for QEMU.
Hybrid Hypervisor translates x86_64 code to AArch64 like TCG, but runs the translated code inside a
Hypervisor.framework VM.

Set up:
```bash
brew install glib pixman libslirp ninja pkgconf
git clone https://github.com/lima-vm/lima-hybrid-hypervisor.git
cd lima-hybrid-hypervisor
./build.sh
./install.sh
```

Run:
```bash
export QEMU_SYSTEM_X86_64=/opt/lima-hybrid-hypervisor/bin/qemu-system-x86_64.hybrid
limactl start --name=x86_64 --vm-type=qemu --arch=x86_64
```

The wrapper `qemu-system-x86_64.hybrid` replaces the default CPU model `max` with `Nehalem`, as the engine does not
support AVX and several other CPU features.

See [the README of lima-hybrid-hypervisor](https://github.com/lima-vm/lima-hybrid-hypervisor) for the benchmark
results and the limitations.

## [User-mode emulation: Intel containers on ARM VM on ARM Host / ARM containers on Intel VM on Intel Host](#user-mode-emulation) {#user-mode-emulation}
<a id="fast-mode"></a>

This mode was previously called "Fast mode" in this documentation.

This mode uses QEMU User Mode Emulation.
QEMU User Mode Emulation is significantly faster than QEMU System Mode Emulation, but it often sacrifices compatibility.

### containerd

Set up:
```bash
lima sudo systemctl start containerd
lima sudo nerdctl run --privileged --rm tonistiigi/binfmt:qemu-v10.0.4-56@sha256:30cc9a4d03765acac9be2ed0afc23af1ad018aed2c28ea4be8c2eb9afe03fbd1 --install all
```

Run containers:
```console
$ lima nerdctl run --platform=amd64 --rm alpine uname -m
x86_64

$ lima nerdctl run --platform=arm64 --rm alpine uname -m
aarch64
```

Build and push container images:
```console
$ lima nerdctl build --platform=amd64,arm64 -t example.com/foo:latest .
$ lima nerdctl push --all-platforms example.com/foo:latest
```

See also https://github.com/containerd/nerdctl/blob/main/docs/multi-platform.md

### Docker and Podman

These examples run and build a `linux/amd64` container in a native ARM64 VM using QEMU.
On Apple silicon, leave [Rosetta](#rosetta) disabled for these examples.

For `tonistiigi/binfmt`, use a rootful template (`docker-rootful` or `podman-rootful`) so the privileged container can register `binfmt_misc` entries in the guest kernel:

For `docker-rootful`:
```bash
limactl start template:docker-rootful
limactl shell docker-rootful docker run --privileged --rm tonistiigi/binfmt:qemu-v10.0.4-56@sha256:30cc9a4d03765acac9be2ed0afc23af1ad018aed2c28ea4be8c2eb9afe03fbd1 --install all
limactl shell docker-rootful sh -c 'cat /proc/sys/fs/binfmt_misc/qemu-x86_64*'
```

For `podman-rootful`:
```bash
limactl start template:podman-rootful
limactl shell podman-rootful sudo podman run --privileged --rm tonistiigi/binfmt:qemu-v10.0.4-56@sha256:30cc9a4d03765acac9be2ed0afc23af1ad018aed2c28ea4be8c2eb9afe03fbd1 --install all
limactl shell podman-rootful sh -c 'cat /proc/sys/fs/binfmt_misc/qemu-x86_64*'
```

With the default rootless `docker` and `podman` templates, `tonistiigi/binfmt` cannot register kernel `binfmt_misc` handlers from a user namespace; install the guest distribution's QEMU `binfmt_misc` package instead:

For the `docker` template (Ubuntu):
```bash
limactl start template:docker
limactl shell docker sudo apt-get update
limactl shell docker sudo apt-get install -y qemu-user-binfmt
limactl shell docker sh -c 'cat /proc/sys/fs/binfmt_misc/qemu-x86_64*'
```

For the `podman` template (Fedora):
```bash
limactl start template:podman
limactl shell podman sudo dnf install -y qemu-user-static-x86
limactl shell podman sh -c 'cat /proc/sys/fs/binfmt_misc/qemu-x86_64*'
```

Check that the entry is `enabled`, names a QEMU interpreter, and includes `F` in `flags`.
The `F` flag lets the kernel use the statically linked interpreter from inside a container.

From a directory mounted in the guest, save this as `Dockerfile`:
```dockerfile
FROM docker.io/library/alpine:3.23
RUN test "$(uname -m)" = x86_64
```

In that directory, run the build for your template:
```bash
limactl shell docker-rootful docker build --platform linux/amd64 --no-cache -t lima-amd64-test .
limactl shell podman-rootful sudo podman build --platform linux/amd64 --no-cache -f Dockerfile -t lima-amd64-test .
limactl shell docker docker build --platform linux/amd64 --no-cache -t lima-amd64-test .
limactl shell podman podman build --platform linux/amd64 --no-cache -f Dockerfile -t lima-amd64-test .
```

The `RUN` step checks that the build can execute an x86-64 binary. If it fails with `exec format error`, recheck the guest's `binfmt_misc` entry.

### [Rosetta: Intel containers on ARM VM on ARM Host](#rosetta) {#rosetta}
<a id="fast-mode-2"></a>

This mode was previously called "Fast mode 2" in this documentation.

| ⚡ Requirement | Lima >= 0.14, macOS >= 13.0, ARM |
|-------------------|----------------------------------|

[Rosetta](https://developer.apple.com/documentation/virtualization/running_intel_binaries_in_linux_vms_with_rosetta) is known to be much faster than QEMU User Mode Emulation.
Rosetta is available for [VZ]({{< ref "/docs/config/vmtype#vz" >}}) instances on ARM hosts.

{{< tabpane text=true >}}
{{% tab header="CLI" %}}
```bash
limactl start --vm-type=vz --rosetta
```
{{% /tab %}}
{{% tab header="YAML" %}}
```yaml
vmType: "vz"
rosetta:
  # Enable Rosetta for Linux.
  # Hint: try `softwareupdate --install-rosetta` if Lima gets stuck at `Installing rosetta...`
  enabled: true
  # Register rosetta to /proc/sys/fs/binfmt_misc
  binfmt: true
```
{{% /tab %}}
{{< /tabpane >}}

#### [Enable Rosetta AOT Caching with CDI spec](#rosetta-aot-caching) {#rosetta-aot-caching}
| ⚡ Requirement | Lima >= 2.0, macOS >= 14.0, ARM |
|-------------------|----------------------------------|

Rosetta AOT Caching speeds up containers by saving translated binaries, so they don't need to be translated again.
Learn more: [WWDC2023 video](https://developer.apple.com/videos/play/wwdc2023/10007/?time=721)

**How to use Rosetta AOT Caching:**

- **Run a container:**
  Add `--device=lima-vm.io/rosetta=cached` to your `docker run` command:
  ```bash
  docker run --platform=linux/amd64 --device=lima-vm.io/rosetta=cached ...
  ```

- **Build an image:**
  Add `# syntax=docker/dockerfile:1-labs` at the top of your Dockerfile to enable the `--device` option.
  Use `--device=lima-vm.io/rosetta=cached` in your `RUN` command:
  ```Dockerfile
  # syntax=docker/dockerfile:1-labs
  FROM ...
  ...
  RUN --device=lima-vm.io/rosetta=cached <your amd64 command>
  ```

- **Check if caching works:**
  Look for cache files in the VM:
  ```bash
  limactl shell {{.Name}} ls -la /var/cache/rosettad
  docker run --platform linux/amd64 --device=lima-vm.io/rosetta=cached ubuntu echo hello
  limactl shell {{.Name}} ls -la /var/cache/rosettad
  # You should see *.aotcache files here
  ```

- **Check if Docker recognizes the CDI device:**
  Look for CDI info in the output of `docker info`:
  ```console
  docker info
  ...
  CDI spec directories:
    /etc/cdi
    /var/run/cdi
  Discovered Devices:
    cdi: lima-vm.io/rosetta=cached
  ```

- **Learn more about CDI:**
  [CDI spec documentation](https://github.com/cncf-tags/container-device-interface/blob/main/SPEC.md)
