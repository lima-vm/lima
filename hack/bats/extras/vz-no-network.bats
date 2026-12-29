# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

# Tests for `networkOpts.enabled: false` with vz.
#
# The tests share one instance and must run in order.
#
# Host requirements: macOS.

load "../helpers/load"

NAME=bats-vz-no-network
GUEST_PORT=17081
MESSAGE=no-network-ok

local_setup_file() {
    [[ $(uname) == "Darwin" ]] || skip "requires macOS host"

    limactl unprotect "$NAME" || :
    limactl delete --force "$NAME" || :
    # LIMACTL_CREATE_ARGS is a list of arguments, so it must not be quoted.
    # shellcheck disable=SC2086
    limactl start --yes --name "$NAME" ${LIMACTL_CREATE_ARGS:-} --vm-type=vz \
        --network-none template:default 3>&- 4>&-
}

local_teardown_file() {
    delete_instance "$NAME"
    limactl delete --force "$NAME-nw" || :
}

bats::on_failure() {
    if [[ -d ${LIMA_HOME}/${NAME} ]]; then
        tail -n 100 "${LIMA_HOME}/${NAME}"/*.log || :
    fi
}

@test "the guest only has the loopback interface" {
    # limactl may log warnings to stderr, so only compare stdout.
    run_e -0 limactl shell "$NAME" -- ls /sys/class/net
    assert_output "lo"
}

@test "the boot scripts succeed" {
    run -0 limactl shell "$NAME" -- sudo grep "LIMA .*| Exiting with code" /var/log/cloud-init-output.log
    assert_output --partial "Exiting with code 0"
}

@test "the boot does not wait for the network" {
    run_e -0 limactl shell "$NAME" -- systemctl show --property=ActiveState --value systemd-networkd-wait-online.service
    assert_output "inactive"
}

@test "port forwarding works" {
    limactl shell "$NAME" -- sudo systemd-run --unit=no-network-test \
        python3 -c "import socket
s = socket.create_server(('127.0.0.1', $GUEST_PORT))
while True:
    c, _ = s.accept()
    c.sendall(b'$MESSAGE')
    c.close()"
    for _ in {1..30}; do
        run nc -w 5 127.0.0.1 "$GUEST_PORT" </dev/null
        [[ $output == "$MESSAGE" ]] && break
        sleep 1
    done
    assert_output "$MESSAGE"
}

@test "networking comes back after setting enabled to true" {
    limactl stop "$NAME"
    limactl edit --tty=false --network-none=false "$NAME"
    limactl start "$NAME" 3>&- 4>&-
    run -0 limactl shell "$NAME" -- ip -4 addr show dev eth0
    assert_output --partial "192.168.5.15"
}

@test "networking goes away after setting enabled to false" {
    limactl stop "$NAME"
    limactl edit --tty=false --network-none "$NAME"
    limactl start "$NAME" 3>&- 4>&-
    run_e -0 limactl shell "$NAME" -- ls /sys/class/net
    assert_output "lo"
}

@test "enabled false is rejected with networks" {
    run -1 limactl start --tty=false --name "$NAME-nw" --vm-type=vz --network=vzNAT \
        --set '.networkOpts.enabled = false' template:default 3>&- 4>&-
    # The backticks are part of the message.
    # shellcheck disable=SC2016
    assert_output --partial 'field `networks` must be empty when field `networkOpts.enabled` is false'
}
