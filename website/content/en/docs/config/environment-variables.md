---
title: Environment Variables
weight: 80
---

## Environment Variables

This page documents the environment variables used in Lima.

### `LIMA_HOME`

- **Description**: Specifies the Lima home directory.
- **Default**: `~/.lima`
- **Usage**:
  ```sh
  export LIMA_HOME=~/.lima-custom
  lima
  ```

### `LIMA_INSTANCE`

- **Description**: Specifies the name of the Lima instance to use.
- **Default**: `default`
- **Usage**:
  ```sh
  export LIMA_INSTANCE=my-instance
  lima uname -a
  ```

### `LIMA_SHELL`

- **Description**: Specifies the shell interpreter to use inside the Lima instance.
- **Default**: User's shell configured inside the instance
- **Usage**:
  ```sh
  export LIMA_SHELL=/bin/bash
  lima
  ```

### `LIMA_TEMPLATES_PATH`

- **Description**: Specifies the directories used to resolve `template:` URLs.
- **Default**: `$LIMA_HOME/_templates:/usr/local/share/lima/templates`
- **Usage**:
  ```sh
  export LIMA_TEMPLATES_PATH="$HOME/.config/lima/templates:/usr/local/share/lima/templates"
  limactl create --name my-vm template:my-distro
  ```

### `LIMA_WORKDIR`

- **Description**: Specifies the initial working directory inside the Lima instance.
- **Default**: Current directory from the host
- **Usage**:
  ```sh
  export LIMA_WORKDIR=/home/user/project
  lima
  ```

### `LIMA_SHELLENV_ALLOW`

- **Description**: Specifies a comma-separated list of environment variable patterns to exempt from the block list when propagating environment variables to the Lima instance with `--preserve-env`. Variables matching the allow list pass through even if they also match the block list. Variables that match neither list pass through as well. This feature only applies to Lima v2.0.0 or later.
- **Default**: unset (when using `--preserve-env`, all variables are propagated except those matching the block list patterns)
- **Usage**:
  ```sh
  # Pass FPATH and XAUTHORITY even though they are on the default block list
  export LIMA_SHELLENV_ALLOW="FPATH,XAUTHORITY,CUSTOM_*"
  limactl shell --preserve-env default

  # To propagate ONLY specific variables, block everything else first
  export LIMA_SHELLENV_BLOCK="*"
  export LIMA_SHELLENV_ALLOW="GITHUB_TOKEN,MY_*"
  limactl shell --preserve-env default

  # The same, for a single command (--allow-env and --block-env imply --preserve-env)
  limactl shell --block-env '*' --allow-env 'GITHUB_TOKEN,MY_*' default
  ```
- **Behavior**:
  - **Without `--preserve-env`, `--allow-env`, or `--block-env`**: No environment variables are propagated (regardless of this setting)
  - **With `--preserve-env` and `LIMA_SHELLENV_ALLOW` unset**: All variables are propagated except those in the block list
  - **With `--preserve-env` and `LIMA_SHELLENV_ALLOW` set**: Variables matching the allow list are propagated even if they also match the block list. Variables matching neither list are still propagated. Only variables that match the block list without a corresponding allow list match are blocked.
- **Note**: Patterns support `*` wildcards anywhere in the pattern (e.g., `CUSTOM_*` matches `CUSTOM_VAR`; `*TOKEN*` matches `GITHUB_TOKEN`).

### `LIMA_SHELLENV_BLOCK`

- **Description**: Specifies a comma-separated list of environment variable patterns to block when propagating environment variables to the Lima instance with `--preserve-env`. Can either replace the default block list or extend it by prefixing with `+`. This feature only applies to Lima v2.0.0 or later.
- **Default**: A predefined list of system and shell-specific variables that should not be propagated:
  - Shell variables: `BASH*`, `SHELL`, `SHLVL`, `ZSH*`, `ZDOTDIR`, `FPATH`
  - System paths: `PATH`, `PWD`, `OLDPWD`, `TMPDIR`
  - User/system info: `HOME`, `USER`, `LOGNAME`, `UID`, `GID`, `EUID`, `GROUP`, `HOSTNAME`
  - Display/terminal: `DISPLAY`, `TERM`, `TERMINFO`, `XAUTHORITY`, `XDG_*`
  - SSH/security: `SSH_*`
  - Dynamic linker: `DYLD_*`, `LD_*`
  - Internal variables: `_*` (variables starting with underscore)

  See [`GetDefaultBlockList()`](https://github.com/lima-vm/lima/blob/master/pkg/envutil/envutil.go) for the complete list.
- **Usage**:
  ```sh
  # Replace default block list entirely (not recommended)
  export LIMA_SHELLENV_BLOCK="SECRET_*,PRIVATE_*"

  # Extend default block list (recommended)
  export LIMA_SHELLENV_BLOCK="+SECRET_*,PRIVATE_*"
  limactl shell --preserve-env default

  # Extend the block list for a single command (implies --preserve-env)
  limactl shell --block-env 'SECRET_*,PRIVATE_*' default
  ```
- **Note**: Patterns support `*` wildcards anywhere in the pattern (e.g., `SSH_*` matches `SSH_AUTH_SOCK`; `*TOKEN*` matches `GITHUB_TOKEN`). Use the `+` prefix to add to the default block list rather than replacing it entirely. This variable takes effect only with `--preserve-env`, which `--allow-env` and `--block-env` imply.

### `LIMACTL`

- **Description**: Specifies the path to the `limactl` binary.
- **Default**: `limactl` in `$PATH`
- **Usage**:
  ```sh
  export LIMACTL=/usr/local/bin/limactl
  lima
  ```

### `LIMA_BTRFS_NOCOW`

- **Description**: Specifies to turn off copy-on-write (like `chattr +C`) for new instance directories, `limactl disk` directories and download cache directories on btrfs hosts.
  Set it to `false` to keep copy-on-write and the btrfs checksums, at the price of disk images that fragment as the guest writes to them.
  Set it for every `limactl` command, for example in your shell profile: the command that creates the instance, `limactl disk create`, and the first `limactl start` that downloads an image into the cache all read it.
  Setting it later does not change directories that already exist.
  `limactl clone` and `limactl rename` always keep the setting of the original instance.
  See the [FAQ]({{< ref "/docs/faq" >}}#copy-on-write-on-btrfs-hosts) for the trade-offs.
- **Default**: `true`
- **Usage**:
  ```sh
  export LIMA_BTRFS_NOCOW=false
  limactl start
  ```
- **Note**: This variable has no effect on other filesystems and other host OSes.

### `LIMA_SSH_OVER_VSOCK`
- **Description**: Specifies to use vsock for SSH connection instead of port forwarding.
- **Default**: `true` (since v2.0.0)
- **Usage**:
  ```sh
  export LIMA_SSH_OVER_VSOCK=true
  ```
- **Note**: This variable is effective only if the VM is VZ based and systemd is v256 or later (e.g. Ubuntu 24.10+).
- **Deprecated**: This variable is deprecated in favor of the YAML field `.ssh.overVsock` (since v2.0.2).

### `LIMA_SSH_PORT_FORWARDER`

- **Description**: Specifies to use the SSH port forwarder (slow) instead of gRPC (fast, previously unstable)
- **Default**: `false` (since v1.1.0)
- **Usage**:
  ```sh
  export LIMA_SSH_PORT_FORWARDER=false
  ```
- **The history of the default value**:
  | Version | Default value       |
  |---------|---------------------|
  | v0.1.0  | `true`, effectively |
  | v1.0.0  | `false`             |
  | v1.0.1  | `true`              |
  | v1.1.0  | `false`             |

### `LIMA_USERNET_RESOLVE_IP_ADDRESS_TIMEOUT`

- **Description**: Specifies the timeout in minutes for resolving the IP address in usernet.
- **Default**: 2 minutes
- **Usage**:
  ```sh
  export LIMA_USERNET_RESOLVE_IP_ADDRESS_TIMEOUT=5
  ```

### `QEMU_SYSTEM_AARCH64`

- **Description**: Path to the `qemu-system-aarch64` binary.
- **Default**: `qemu-system-aarch64` found in `$PATH`
- **Usage**:
  ```sh
  export QEMU_SYSTEM_AARCH64=/usr/local/bin/qemu-system-aarch64
  ```

### `QEMU_SYSTEM_ARM`

- **Description**: Path to the `qemu-system-arm` binary.
- **Default**: `qemu-system-arm` found in `$PATH`
- **Usage**:
  ```sh
  export QEMU_SYSTEM_ARM=/usr/local/bin/qemu-system-arm
  ```

### `QEMU_SYSTEM_PPC64`

- **Description**: Path to the `qemu-system-ppc64` binary.
- **Default**: `qemu-system-ppc64` found in `$PATH`
- **Usage**:
  ```sh
  export QEMU_SYSTEM_PPC64=/usr/local/bin/qemu-system-ppc64
  ```

### `QEMU_SYSTEM_RISCV64`

- **Description**: Path to the `qemu-system-riscv64` binary.
- **Default**: `qemu-system-riscv64` found in `$PATH`
- **Usage**:
  ```sh
  export QEMU_SYSTEM_RISCV64=/usr/local/bin/qemu-system-riscv64
  ```

### `QEMU_SYSTEM_S390X`

- **Description**: Path to the `qemu-system-s390x` binary.
- **Default**: `qemu-system-s390x` found in `$PATH`
- **Usage**:
  ```sh
  export QEMU_SYSTEM_S390X=/usr/local/bin/qemu-system-s390x
  ```

### `QEMU_SYSTEM_X86_64`

- **Description**: Path to the `qemu-system-x86_64` binary.
- **Default**: `qemu-system-x86_64` found in `$PATH`
- **Usage**:
  ```sh
  export QEMU_SYSTEM_X86_64=/usr/local/bin/qemu-system-x86_64
  ```

### `SSH`

- **Description**: Command to run in place of the `ssh` executable. The value is
  split into shell tokens, so it can include arguments as well as a path.
  `limactl copy` passes none of the `SSH` arguments to `scp`. It finds `scp`
  on `$PATH`, except on Windows, where it takes the `scp.exe` next to the
  selected `ssh.exe`. Tokenization reads `\` as an escape and splits on
  spaces, so a Windows path works only inside single quotes; unquoted,
  `C:\Program Files\Git\usr\bin\ssh.exe` arrives as `C:Program`.
- **Default**: unset. Lima then searches `$PATH`; on Windows it takes the first
  directory holding `ssh.exe`, `scp.exe`, and `ssh-keygen.exe` together, and
  falls back to `%SystemRoot%\System32\OpenSSH`.
- **Usage**:
  ```sh
  export SSH=/opt/homebrew/bin/ssh
  ```
  ```powershell
  $env:SSH = "'C:\Program Files\Git\usr\bin\ssh.exe'"
  ```
- **Note**: On Windows some paths still follow `PATH`, among them the guest
  mount point and `limactl shell`'s working directory, so point `SSH` at the
  install that comes first on `PATH`. `limactl guest-install` ignores this
  variable altogether.
