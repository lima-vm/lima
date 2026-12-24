# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

load "../helpers/load"

NAME=bats-sysctls

local_setup() {
    limactl unprotect "$NAME" || :
    limactl delete --force "$NAME" || :
}

local_teardown() {
    limactl delete --force "$NAME" || :
}

assert_guest_sysctls() {
    run_e -0 limactl shell --workdir=/ "$NAME" cat \
        /proc/sys/fs/inotify/max_user_instances \
        /proc/sys/net/ipv4/ip_unprivileged_port_start \
        /proc/sys/fs/inotify/max_user_watches
    assert_line --index 0 512
    assert_line --index 1 23
    assert_line --index 2 "$1"
}

# Two builtin values and an override must be applied on the first boot, and again after an edit.
test_sysctls() {
    limactl start --yes --name "$NAME" --mount-none --containerd=none --cpus=2 --memory=2 \
        --set '.sysctls."-fs.inotify.max_user_watches" = 1048576' "$1" 3>&- 4>&-
    assert_guest_sysctls 1048576
    limactl stop "$NAME"
    limactl edit --tty=false --set '.sysctls."-fs.inotify.max_user_watches" = 786432' "$NAME"
    limactl start --yes "$NAME" 3>&- 4>&-
    assert_guest_sysctls 786432
}

@test 'sysctls are applied on every boot' {
    test_sysctls template:default
    # An unchanged file must not be applied again, because that resets the values set by services
    limactl stop "$NAME"
    limactl start --yes "$NAME" 3>&- 4>&-
    assert_guest_sysctls 786432
    run_e -0 limactl shell --workdir=/ "$NAME" cat /proc/sys/kernel/core_pattern
    assert_output --partial apport
}

# No systemd, and /etc/sysctl.d is not persistent when the sysctl service runs
@test 'sysctls are applied on every boot of alpine-iso' {
    test_sysctls template:alpine-iso
}
