---
title: Screencasts
weight: 4
---

Lima launches Linux virtual machines with automatic file sharing and port forwarding.
You can use them to run containers and Kubernetes, to sandbox AI agents, to try other operating systems,
and to run Linux tools on macOS, Linux, and Windows hosts.

Other use cases are documented in [Examples]({{< ref "/docs/examples" >}}).

{{% alert title="Haven't installed Lima yet?" color=success %}}
See [Installation]({{< ref "/docs/installation" >}}).
{{% /alert %}}

## Port forwarding and file sharing

A port opened in the VM, for example by a container, can be reached from `localhost` on the host.
Your home directory is shared with the VM, so commands in the VM can read your files.

{{< tabpane text=true persist=disabled >}}
{{< tab header="Recording" >}}
{{< asciinema cast="casts/port-forward-mount.cast" title="Port forwarding and file sharing" >}}
{{< /tab >}}
{{% tab header="Try it yourself" %}}
```bash
limactl start
# Port forwarding: a port opened in the VM is reachable from the host's localhost
lima nerdctl run -d --name nginx -p 127.0.0.1:8080:80 nginx:alpine
curl -s http://localhost:8080 | grep title
# File sharing: the host's home directory is mounted in the VM
echo "Hello from the host" > ~/hello.txt
lima cat ~/hello.txt
```
{{% /tab %}}
{{< /tabpane >}}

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

{{< tabpane text=true persist=disabled >}}
{{< tab header="Recording" >}}
{{< asciinema cast="casts/ai-sandbox.cast" title="Sandboxing AI agents" >}}
{{< /tab >}}
{{% tab header="Try it yourself" %}}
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
{{% /tab %}}
{{< /tabpane >}}

In the recording, `agent` is a small stand-in script that edits `hello.py`. Use your own AI agent instead.

See also [AI agents]({{< ref "/docs/examples/ai" >}}).

## GPU acceleration

With the [krunkit]({{< ref "/docs/config/vmtype/krunkit" >}}) VM type, the VM can use the host GPU
on Apple Silicon Macs, for example to run AI models with `llama.cpp`.

| ⚡ Requirement | Lima >= 2.0, macOS >= 14, Apple Silicon |
|----------------|-----------------------------------------|

{{< tabpane text=true persist=disabled >}}
{{< tab header="Recording" >}}
{{< asciinema cast="casts/krunkit-gpu.cast" title="GPU acceleration" >}}
{{< /tab >}}
{{% tab header="Try it yourself" %}}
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
{{% /tab %}}
{{< /tabpane >}}

See also [GPU acceleration]({{< ref "/docs/config/gpu" >}}).

## Managing instances from a TUI

`limactl menu` lists your instances, and lets you create, start, stop, inspect, and open a shell in them.

| ⚡ Requirement | Lima >= 2.3 |
|----------------|-------------|

{{< tabpane text=true persist=disabled >}}
{{< tab header="Recording" >}}
{{< asciinema cast="casts/menu.cast" title="limactl menu" >}}
{{< /tab >}}
{{% tab header="Try it yourself" %}}
```bash
limactl menu
```

Use `↓` and `↑` to select an instance, `i` to show its info, `c` to open the form for creating
an instance, `s` to open a shell in it, and `q` to quit. Press `F1` to show all the keys, for example
`S` to start or stop the selected instance.

Press `F9` to open the menu bar. Its View menu switches to the Disks view (Lima >= 2.4),
where you can create, resize, and delete disks.
{{% /tab %}}
{{< /tabpane >}}

`limactl menu` is [experimental]({{< ref "/docs/releases/experimental" >}}).

## Kubernetes with `kubectl` on the host

Lima can run a Kubernetes cluster in a VM, and you can use `kubectl` on the host to manage it.

{{< tabpane text=true persist=disabled >}}
{{< tab header="Recording" >}}
{{< asciinema cast="casts/kubernetes.cast" title="Kubernetes" >}}
{{< /tab >}}
{{% tab header="Try it yourself" %}}
```bash
limactl start template:k8s
export KUBECONFIG=$(limactl list k8s --format '{{.Dir}}/copied-from-guest/kubeconfig.yaml')
kubectl get nodes
kubectl create deployment nginx --image nginx:alpine --replicas=3
kubectl get pods -w
```

Press `Ctrl+C` to stop watching the pods.
Without `kubectl` on the host, use `kubectl.lima` instead, which is installed with Lima and runs `kubectl` in the VM.
{{% /tab %}}
{{< /tabpane >}}

Other distributions, such as k3s and k0s, and multi-node clusters are covered in [Kubernetes]({{< ref "/docs/examples/containers/kubernetes" >}}).
