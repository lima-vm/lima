# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

load "../helpers/load"

# Use a separate LIMA_HOME for this test that we can just wipe because it will never have running instances.
LOCAL_LIMA_HOME="${LIMA_HOME:?}/_bats_clone"

local_setup_file() {
    export LIMA_HOME="${LOCAL_LIMA_HOME:?}"
    rm -rf "${LIMA_HOME:?}"

    # One instance for each test, so that each test can run on its own.
    for name in orig torename; do
        run -0 create_dummy_instance "$name" '.disk = "1M"'
        # A nested directory, like snapshots/<tag> of the krunkit disk snapshots.
        mkdir -p "${LIMA_HOME}/${name}/snapshots/base"
        echo "v1" >"${LIMA_HOME}/${name}/snapshots/base/disk"
    done
}

local_setup() {
    export LIMA_HOME="${LOCAL_LIMA_HOME:?}"
}

local_teardown_file() {
    rm -rf "${LOCAL_LIMA_HOME:?}"
}

@test 'clone copies nested directories' {
    run -0 limactl clone --tty=false orig copy
    assert_file_exists "${LIMA_HOME}/copy/snapshots/base/disk"
}

@test 'rename moves nested directories' {
    run -0 limactl rename torename renamed
    assert_file_exists "${LIMA_HOME}/renamed/snapshots/base/disk"
    assert_not_exists "${LIMA_HOME}/torename"
}
