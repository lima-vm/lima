# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

load "../helpers/load"

local_setup() {
    export LIMA_HOME="$BATS_TEST_TMPDIR"
}

@test 'root PersistentPreRunE runs before snapshot PersistentPreRun' {
    run_e -1 limactl --log-format=json --debug snapshot list nonexistent
    assert_stderr_line --partial '"level":"warning","msg":"`limactl snapshot` is experimental"'

    run_e -1 limactl --tty --yes snapshot list nonexistent
    assert_fatal 'cannot use both --tty and --yes flags at the same time'
    refute_stderr --partial 'is experimental'

    run_e -1 limactl --log-format=invalid snapshot list nonexistent
    assert_fatal 'unsupported log-format: `invalid`'
    refute_stderr --partial 'is experimental'
}

@test 'root PersistentPreRunE runs before tunnel PersistentPreRun' {
    run_e -1 limactl --log-format=json --debug tunnel nonexistent
    assert_stderr_line --partial '"level":"warning","msg":"`limactl tunnel` is experimental"'

    run_e -1 limactl --tty --yes tunnel nonexistent
    assert_fatal 'cannot use both --tty and --yes flags at the same time'
    refute_stderr --partial 'is experimental'

    run_e -1 limactl --log-format=invalid tunnel nonexistent
    assert_fatal 'unsupported log-format: `invalid`'
    refute_stderr --partial 'is experimental'
}

@test 'root PersistentPreRunE runs before template PersistentPreRun' {
    printf 'images:\n- location: /etc/profile\n' >"$BATS_TEST_TMPDIR/template.yaml"

    run_e -0 limactl --log-format=json --debug template validate "$BATS_TEST_TMPDIR/template.yaml"
    assert_stderr_line --partial '"level":"warning","msg":"`limactl template` is experimental"'

    run_e -1 limactl --tty --yes template validate "$BATS_TEST_TMPDIR/template.yaml"
    assert_fatal 'cannot use both --tty and --yes flags at the same time'
    refute_stderr --partial 'is experimental'

    run_e -1 limactl --log-format=invalid template validate "$BATS_TEST_TMPDIR/template.yaml"
    assert_fatal 'unsupported log-format: `invalid`'
    refute_stderr --partial 'is experimental'
}
