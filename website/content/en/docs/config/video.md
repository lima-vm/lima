---
title: Video
weight: 85
---

Lima runs Linux VMs without a display device by default (`video.display: "none"` and `ssh.forwardX11: false`).
To enable a graphical display or run GUI applications inside a Lima instance, set `video.display: "default"`.

## Enabling the default display

Set `video.display: "default"` in your instance configuration:

{{< tabpane text=true >}}
{{% tab header="CLI" %}}
```bash
limactl start --set '.video.display="default"'
```
{{% /tab %}}
{{% tab header="YAML" %}}
```yaml
video:
  display: "default"
```
{{% /tab %}}
{{< /tabpane >}}

`video.display: "default"` suffices for most use cases:

- **QEMU (`vmType: "qemu"`)**: Picks the first available native display backend (`gtk`, `sdl`, or `cocoa`). You can also set `video.display` to `"gtk"`, `"sdl"`, or `"cocoa"` explicitly.
- **Virtualization.framework (`vmType: "vz"`, macOS)**: Enables the VZ graphical display (equivalent to `video.display: "vz"`). Since Lima 2.4, `video.display: "headless"` attaches the display device without opening a window (see [macOS guests]({{< ref "/docs/usage/guests/macos#running-without-the-display-window" >}})).

## VNC display (experimental)

For a networked QEMU display without opening a native window, use `video.display: "vnc"` (requires `vmType: "qemu"`).
Lima also includes [`template:experimental/vnc`](https://github.com/lima-vm/lima/blob/master/templates/experimental/vnc.yaml), which installs `xorg` + `openbox` and starts a VNC server, or you can enable VNC on any QEMU instance:

```yaml
vmType: "qemu"
video:
  display: "vnc"
```

After starting the instance, Lima writes the display address and generated password into the instance directory (`${LIMA_HOME:-~/.lima}/<INSTANCE>/`):

- `vncdisplay`: e.g. `127.0.0.1:0` (port `5900`)
- `vncpassword`: 8-character password (mode `0600`)

Connect with any VNC viewer or noVNC to `127.0.0.1:5900` using the password from `vncpassword`.

## SSH X11 forwarding

If you only want to forward individual X11 application windows over SSH without enabling a VM display, set `ssh.forwardX11: true` in your instance configuration.
If an application fails with `X11 connection rejected because of wrong authentication` or BadAccess/BadWindow errors, also enable `ssh.forwardX11Trusted: true`:

{{< tabpane text=true >}}
{{% tab header="CLI" %}}
```bash
limactl start --set '.ssh.forwardX11=true | .ssh.forwardX11Trusted=true'
```
{{% /tab %}}
{{% tab header="YAML" %}}
```yaml
ssh:
  forwardX11: true
  forwardX11Trusted: true
```
{{% /tab %}}
{{< /tabpane >}}

### Requirements

1. **Host X11 server**: Ensure `$DISPLAY` is set on the host before running `limactl start` or `limactl shell` (for example, X11/XWayland on Linux, or [XQuartz](https://www.xquartz.org/) on macOS).
2. **Guest `xauth` and `sshd`**: The guest must have `xauth` installed and `X11Forwarding yes` enabled in `/etc/ssh/sshd_config`. If `limactl shell` prints `X11 forwarding request failed` and `DISPLAY` is empty, install `xauth` and enable `X11Forwarding yes`:
   - Debian / Ubuntu:
     ```bash
     sudo apt-get update && sudo apt-get install -y xauth
     ```
   - Alpine:
     ```bash
     sudo apk add xauth
     sudo sed -i 's/^#*X11Forwarding.*/X11Forwarding yes/' /etc/ssh/sshd_config
     sudo rc-service sshd restart
     ```
3. **Verify inside the guest**:
   ```bash
   echo "$DISPLAY"
   # e.g. localhost:10.0
   ```
