---
title: Use cases
menu: {main: {weight: 10}}
weight: 7
---

Lima launches Linux virtual machines with automatic file sharing and port forwarding.
You can use them to run containers and Kubernetes, to sandbox AI agents, to try other operating systems,
and to run Linux tools on macOS, Linux, and Windows hosts.

{{% alert title="Haven't installed Lima yet?" color=success %}}
See [Installation]({{< ref "/docs/installation" >}}).
{{% /alert %}}

## Port forwarding and file sharing

A port opened in the VM, for example by a container, can be reached from `localhost` on the host.
Your home directory is shared with the VM, so commands in the VM can read your files.

{{< asciinema cast="casts/port-forward-mount.cast" title="Port forwarding and file sharing" >}}

#### Try it yourself

```bash
limactl start
# Port forwarding: a port opened in the VM is reachable from the host's localhost
lima nerdctl run -d --name nginx -p 127.0.0.1:8080:80 nginx:alpine
curl -s http://localhost:8080 | grep title
# File sharing: the host's home directory is mounted in the VM
echo "Hello from the host" > ~/hello.txt
lima cat ~/hello.txt
```

{{% alert title="Tip" color=success %}}
Both features are enabled by default, and you can turn them off.
To start an instance without file sharing, run `limactl start --mount-none`.
To turn off port forwarding, see [Disabling port forwarding]({{< ref "/docs/config/port#disabling-port-forwarding" >}}).
{{% /alert %}}

See also [Port Forwarding]({{< ref "/docs/config/port" >}}) and [Filesystem mounts]({{< ref "/docs/config/mount" >}}).

## Sandboxing AI agents

Running an AI agent, such as Claude Code or Codex, in a VM keeps it away from the rest of your host files.
`limactl shell --sync` copies the project directory into a VM without host mounts, and copies the
agent's changes back only after you review and accept them.

| ⚡ Requirement | Lima >= 2.1, rsync (host and VM) |
|----------------|----------------------------------|

{{< asciinema cast="casts/ai-sandbox.cast" title="Sandboxing AI agents" >}}

In the recording, `agent` is a small stand-in script that edits `hello.py`. Use your own AI agent instead.

#### Try it yourself

```bash
limactl start --name=sandbox --mount-none template:default
cd ~/my-project
limactl shell --sync . sandbox <AGENT COMMAND>
```

Run `limactl shell --sync . sandbox` without a command to get a shell in the copy of the project instead.
When the command or the shell exits, Lima shows how many files changed and asks whether to copy the changes back.
Select `View the changed contents` to see the diff first.

#### Mounting only the project directory

A simpler option is to mount only the project directory into the VM, writable.
The agent's changes then appear on the host right away, without a review (requires Lima >= 2.0):

```bash
cd ~/my-project
limactl start --name=agent --mount-only .:w template:default
limactl shell agent <AGENT COMMAND>
```

Drop `:w` to mount the directory read-only.

See also [AI agents]({{< ref "/docs/examples/ai" >}}).

## GPU acceleration

With the [krunkit]({{< ref "/docs/config/vmtype/krunkit" >}}) VM type, the VM can use the host GPU
on Apple Silicon Macs, for example to run AI models with `llama.cpp`.

| ⚡ Requirement | Lima >= 2.0, macOS >= 14, Apple Silicon |
|----------------|-----------------------------------------|

{{< asciinema cast="casts/krunkit-gpu.cast" title="GPU acceleration" >}}

#### Try it yourself

Run these commands in a directory under your home directory, so that the VM can see the `models` directory:

```bash
brew install krunkit
limactl start --name=gpu --vm-type=krunkit
mkdir -p models
curl -LO --output-dir models 'https://huggingface.co/unsloth/Qwen3.5-2B-GGUF/resolve/main/Qwen3.5-2B-Q8_0.gguf'
limactl shell gpu nerdctl run --rm -ti --device /dev/dri -v "$(pwd)/models:/models" ghcr.io/unsuman/fedora-vgpu-llama
```

Then, in the container, check that the GPU is visible, and run a model:

```bash
vulkaninfo --summary
llama-cli -m /models/Qwen3.5-2B-Q8_0.gguf -b 512 -ngl 99 -p "Introduce yourself"
```

See also [GPU acceleration]({{< ref "/docs/config/gpu" >}}).

## Managing instances from a TUI

`limactl menu` lists your instances, and lets you create, start, stop, inspect, and open a shell in them.

| ⚡ Requirement | Lima >= 2.3 |
|----------------|-------------|

{{< asciinema cast="casts/menu.cast" title="limactl menu" >}}

#### Try it yourself

```bash
limactl menu
```

Use `↓` and `↑` to select an instance, `i` to show its info, `c` to open the form for creating
an instance, `s` to open a shell in it, and `q` to quit. Press `F1` to show all the keys, for example
`S` to start or stop the selected instance.

`limactl menu` is [experimental]({{< ref "/docs/releases/experimental" >}}).

## Kubernetes with `kubectl` on the host

Lima can run a Kubernetes cluster in a VM, and you can use `kubectl` on the host to manage it.

{{< asciinema cast="casts/kubernetes.cast" title="Kubernetes" >}}

#### Try it yourself

```bash
limactl start template:k8s
export KUBECONFIG=$(limactl list k8s --format '{{.Dir}}/copied-from-guest/kubeconfig.yaml')
kubectl get nodes
kubectl create deployment nginx --image nginx:alpine --replicas=3
kubectl get pods -w
```

Press `Ctrl+C` to stop watching the pods.
Without `kubectl` on the host, use `kubectl.lima` instead, which is installed with Lima and runs `kubectl` in the VM.

Other distributions, such as k3s and k0s, and multi-node clusters are covered in [Kubernetes]({{< ref "/docs/examples/containers/kubernetes" >}}).

## More use cases

### Other Linux distributions

The default instance runs Ubuntu. Templates for many other distributions are built in,
such as Fedora, Debian, Alpine, Arch Linux, AlmaLinux, Rocky Linux, and openSUSE.

```bash
limactl start --list-templates
limactl start template:fedora
limactl shell fedora
```

See also [Templates]({{< ref "/docs/templates" >}}).

### Docker, Podman, and Apptainer

Besides containerd (`nerdctl`), Lima has templates for other container engines.

{{< tabpane text=true >}}
{{% tab header="Docker" %}}
```bash
limactl start template:docker
export DOCKER_HOST=$(limactl list docker --format 'unix://{{.Dir}}/sock/docker.sock')
docker run -d --name nginx -p 127.0.0.1:8080:80 nginx:alpine
```
{{% /tab %}}
{{% tab header="Podman" %}}
```bash
limactl start template:podman
limactl shell podman podman run -d --name nginx -p 127.0.0.1:8080:80 docker.io/library/nginx:alpine
```
{{% /tab %}}
{{% tab header="Apptainer" %}}
```bash
limactl start template:apptainer
limactl shell apptainer apptainer run -u -B $HOME:$HOME docker://alpine
```
{{% /tab %}}
{{< /tabpane >}}

These examples use rootless mode. For rootful mode, use the `-rootful` templates, such as `template:docker-rootful`.
The Docker example needs the `docker` CLI on the host.

See also [Containers]({{< ref "/docs/examples/containers" >}}).

### Intel containers on ARM hosts

Run `amd64` (Intel) containers on an ARM host, such as an Apple Silicon Mac.
Rosetta is much faster than QEMU, but needs a VZ instance on macOS.

{{< tabpane text=true >}}
{{% tab header="Rosetta" %}}
| ⚡ Requirement | Lima >= 0.17, macOS >= 13, Apple Silicon |
|----------------|------------------------------------------|

```bash
limactl start --name=rosetta --vm-type=vz --rosetta template:default
limactl shell rosetta nerdctl run --platform=amd64 --rm alpine uname -m
```
{{% /tab %}}
{{% tab header="QEMU" %}}
```bash
lima sudo systemctl start containerd
lima sudo nerdctl run --privileged --rm tonistiigi/binfmt:qemu-v10.0.4-56@sha256:30cc9a4d03765acac9be2ed0afc23af1ad018aed2c28ea4be8c2eb9afe03fbd1 --install all
lima nerdctl run --platform=amd64 --rm alpine uname -m
```
{{% /tab %}}
{{< /tabpane >}}

See also [Multi-arch]({{< ref "/docs/config/multi-arch" >}}).

### Faster Intel VMs on Apple Silicon (experimental)

When you need a whole x86_64 VM rather than x86_64 containers, for example to test a distribution or
a kernel module for Intel machines, QEMU normally emulates every instruction, which is very slow.
[lima-hybrid-hypervisor](https://github.com/lima-vm/lima-hybrid-hypervisor) runs the translated code inside a
Hypervisor.framework VM instead, which makes x86_64 VMs several times faster: for example, compiling C code
is about 9 times faster, and booting about 2 times faster.

| ⚡ Requirement | QEMU (patched), macOS >= 15, ARM |
|----------------|-------------------------------------------------------------------------|

{{% alert title="Warning" color=warning %}}
Experimental. This uses a QEMU patched outside upstream QEMU, which is not part of a Lima release.
The VM gets an older CPU model (`Nehalem`) without AVX.
{{% /alert %}}

Set up:
```bash
brew install glib pixman libslirp ninja pkgconf lima-additional-guestagents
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

The instance needs a new name such as `x86_64`, because the architecture of an existing instance can't be changed.

See also [Hybrid Hypervisor]({{< ref "/docs/config/multi-arch#hybrid-hypervisor" >}}), and the
[README of lima-hybrid-hypervisor](https://github.com/lima-vm/lima-hybrid-hypervisor) for the benchmark results and the limitations.

### Multi-node Kubernetes

Connect several VMs with the [`lima:user-v2`]({{< ref "/docs/config/network/user-v2" >}}) network
to make a multi-node cluster. For example, with k3s:

| ⚡ Requirement | Lima >= 2.1 |
|----------------|-------------|

```bash
limactl start --name=k3s --network=lima:user-v2 template:k3s
limactl start --name=k3s-1 --network=lima:user-v2 template:k3s \
  --param url="https://lima-k3s.internal:6443" \
  --param token="$(limactl shell k3s sudo cat /var/lib/rancher/k3s/server/node-token)"
kubectl.lima get nodes
```

See also [Kubernetes » Multi-node]({{< ref "/docs/examples/containers/kubernetes#multi-node" >}}), which also covers kubeadm.

### AI agents outside Lima (MCP)

An AI agent running on the host can use the Lima MCP server to read and write files and run commands in a VM,
instead of on the host. Register this command as an MCP server in your AI agent (requires Lima >= 2.0):

```bash
limactl mcp serve default
```

See also [AI agents outside Lima (MCP)]({{< ref "/docs/config/ai/outside" >}}).

### Other guest operating systems

Lima can also run macOS, Windows, and FreeBSD guests (experimental).

{{< tabpane text=true >}}
{{% tab header="macOS" %}}
| ⚡ Requirement | Lima >= 2.1, macOS host (same or newer than the guest), ARM |
|----------------|-------------------------------------------------------------|

```bash
limactl start template:macos
```
{{% /tab %}}
{{% tab header="Windows" %}}
| ⚡ Requirement | Lima >= 2.2, QEMU, swtpm, Windows 11 ISO (downloaded manually) |
|----------------|----------------------------------------------------------------|

```bash
limactl start template:windows
```
{{% /tab %}}
{{% tab header="FreeBSD" %}}
| ⚡ Requirement | Lima >= 2.1, QEMU |
|----------------|-------------------|

```bash
limactl start template:freebsd-15
```
{{% /tab %}}
{{< /tabpane >}}

Each guest has more prerequisites; see [macOS]({{< ref "/docs/usage/guests/macos" >}}),
[Windows]({{< ref "/docs/usage/guests/windows" >}}), and [FreeBSD]({{< ref "/docs/usage/guests/freebsd" >}}).

### SSH and VS Code Remote-SSH

Connect to a Lima VM with plain `ssh`, or with any tool that uses SSH, such as the
Remote-SSH extension of Visual Studio Code. Add this line to `~/.ssh/config` once:

```
Include ~/.lima/*/ssh.config
```

Then connect to an instance as `lima-<INSTANCE>`:

```bash
ssh lima-default
```

In Visual Studio Code, select `lima-<INSTANCE>` in the Remote Explorer.

See also [SSH]({{< ref "/docs/usage/ssh" >}}) and [Visual Studio Code]({{< ref "/docs/examples/vscode" >}}).

### Snapshots and clones

Copy a stopped instance to try something risky on the copy:

```bash
limactl stop default
limactl clone default default-copy
limactl start default-copy
```

You can also save and restore snapshots of an instance's disk (experimental).
Snapshots need a QEMU or krunkit instance; on macOS, the default instance uses VZ, which doesn't support them.
The example below needs QEMU installed on the host.

```bash
limactl start --name=qemu --vm-type=qemu template:default
limactl stop qemu
limactl snapshot create qemu --tag before-upgrade
# Start the instance, try something risky, and stop it again. Then roll back:
limactl snapshot apply qemu --tag before-upgrade
```

See also [Snapshots]({{< ref "/docs/config/snapshots" >}}) and [`limactl clone`]({{< ref "/docs/reference/limactl_clone" >}}).

### GitHub Actions

Run other Linux distributions, with their own kernels, in GitHub Actions.

```yaml
steps:
- uses: lima-vm/lima-actions/setup@v1
- run: limactl start --name=default --cpus=1 --memory=1 template:fedora
- run: lima cat /etc/os-release
```

See also [GitHub Actions]({{< ref "/docs/examples/gha" >}}).
