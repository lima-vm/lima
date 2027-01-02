# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

# Tests for the guest agent of macOS guests.
# The port forwarding rules are tested by hack/bats/tests/port-forwarding.bats .
#
# This test is not run in CI, as the ARM version of macOS on GitHub Actions does not support nested virtualization.
#
# Creating the instance needs to download an IPSW (about 25 GB). To use an existing instance (it is not deleted):
#
#   LIMA_BATS_LIMA_HOME=$HOME/.lima LIMA_BATS_REUSE_INSTANCE=1 LIMA_BATS_MACOS_GUEST_NAME=macos \
#     ./hack/bats/lib/bats-core/bin/bats ./hack/bats/extras/macos-guest.bats
#
# The tests share one instance. The guest agent and the instance are restarted during the tests.
#
# Host requirements: macOS on Apple silicon, logged in to the desktop.

load "../helpers/load"

NAME=${LIMA_BATS_MACOS_GUEST_NAME:-bats-macos-guest}
TEMPLATE=${LIMA_BATS_MACOS_GUEST_TEMPLATE:-template:macos}

TIMEOUT=30 # seconds

local_setup_file() {
    [[ $(uname -sm) == "Darwin arm64" ]] || skip "requires macOS host on Apple silicon"

    if [[ -z ${LIMA_BATS_REUSE_INSTANCE:-} ]]; then
        limactl unprotect "$NAME" || :
        limactl delete --force "$NAME" || :
        # LIMACTL_CREATE_ARGS is a list of arguments, so it must not be quoted.
        # shellcheck disable=SC2086
        limactl create --yes --name "$NAME" ${LIMACTL_CREATE_ARGS:-} "$TEMPLATE" 3>&- 4>&-
    fi
    limactl start --yes --timeout 60m "$NAME" 3>&- 4>&-
    install_echo_server
}

# macOS has neither socat nor Python by default.
install_echo_server() {
    guest 'cat >/tmp/lima-bats-echo.pl' <<'PERL'
use IO::Socket::IP;
my ($addr, $port) = @ARGV;
$SIG{CHLD} = 'IGNORE';
my $s = IO::Socket::IP->new(LocalHost => $addr, LocalPort => $port, Proto => 'tcp',
    ReuseAddr => 1, Listen => 16) or die $@;
while (1) {
    my $c = $s->accept or next;
    if (!fork) {
        while (my $line = <$c>) { print $c "$addr $port $line"; $c->flush }
        exit;
    }
    close $c;
}
PERL
}

local_teardown_file() {
    delete_instance "$NAME"
}

local_teardown() {
    if [[ -z ${BATS_TEST_COMPLETED:-} && -z ${BATS_TEST_SKIPPED:-} ]]; then
        tail -n 50 "${LIMA_HOME}/${NAME}/ha.stderr.log" || :
        guest_sudo tail -n 50 /var/log/lima-guestagent.log || :
    fi
    guest 'pkill -f [l]ima-bats-echo.pl; true' </dev/null || :
}

guest() {
    limactl shell --workdir / "$NAME" sh -c "$1"
}

# sudo needs the password on macOS guests
guest_sudo() {
    guest "sudo -S -p '' $* <~/password"
}

guest_agent_pid() {
    guest 'pgrep -f "[l]ima-guestagent daemon"' </dev/null
}

start_echo_server() {
    guest "nohup perl /tmp/lima-bats-echo.pl $1 $2 >/tmp/lima-bats-echo.log 2>&1 </dev/null &" </dev/null
}

stop_echo_servers() {
    guest 'pkill -f [l]ima-bats-echo.pl' </dev/null
}

# Send a message to the port on the host, and print the response.
send() {
    local port=$1 msg=$2
    echo "$msg" | nc -w 1 127.0.0.1 "$port" 2>/dev/null || :
}

wait_until() {
    local deadline=$((SECONDS + TIMEOUT))
    until "$@"; do
        if ((SECONDS >= deadline)); then
            echo "timed out: $*" >&2
            return 1
        fi
        sleep 0.2
    done
}

is_forwarded() {
    [[ $(send "$2" hello) == "$1 $2 hello" ]]
}

is_closed() {
    ! nc -z -w 1 127.0.0.1 "$1" 2>/dev/null
}

assert_tcp_forwarded_and_closed() {
    local addr=$1 port=$2
    is_closed "$port" || fail "port $port is already used on the host"
    start_echo_server "$addr" "$port"
    wait_until is_forwarded "$addr" "$port"
    stop_echo_servers
    wait_until is_closed "$port"
}

@test 'Guest agent is running' {
    run -0 guest_agent_pid
    assert_output --regexp '^[0-9]+$'
}

@test 'Synchronize the time' {
    run -0 guest 'date -v-10M +%m%d%H%M%Y.%S' </dev/null
    guest_sudo date "$output"
    is_synchronized() {
        local drift=$(($(date +%s) - $(guest 'date +%s' </dev/null)))
        ((${drift#-} < 5))
    }
    run ! is_synchronized
    wait_until is_synchronized
}

@test 'Recover from a crash of the guest agent' {
    start_echo_server 127.0.0.1 28107
    wait_until is_forwarded 127.0.0.1 28107
    pid=$(guest_agent_pid)
    guest_sudo kill -9 "$pid"
    is_restarted() {
        local new
        new=$(guest_agent_pid) && [[ $new != "$pid" ]]
    }
    wait_until is_restarted
    wait_until is_forwarded 127.0.0.1 28107
}

# The guest agent does not exit immediately when a connection is open. The host agent used to wait forever for the
# response from Virtualization.framework when it reconnected at that time.
@test 'Recover from an update of the guest agent with an open connection' {
    start_echo_server 127.0.0.1 28108
    wait_until is_forwarded 127.0.0.1 28108
    for _ in {1..3}; do
        sleep 60 | nc 127.0.0.1 28108 >/dev/null 3>&- 4>&- &
        sleep 1
        pid=$(guest_agent_pid)
        guest_sudo /usr/local/bin/lima-guestagent install-launchd --vsock-port 2222 --guestagent-updated
        assert [ "$(guest_agent_pid)" != "$pid" ]
        wait_until is_forwarded 127.0.0.1 28108
    done
}

@test 'Forward ports after restarting the instance' {
    limactl stop "$NAME"
    limactl start --yes "$NAME" 3>&- 4>&-
    run -0 guest_agent_pid
    install_echo_server # /tmp is cleared on boot
    assert_tcp_forwarded_and_closed 127.0.0.1 28109
}
