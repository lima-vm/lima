# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

load "../helpers/load"

# Use a separate LIMA_HOME for this test that we can just wipe because it will never have running instances.
LOCAL_LIMA_HOME="${LIMA_HOME:?}/_bats_clone"

local_setup_file() {
    export LIMA_HOME="${LOCAL_LIMA_HOME:?}"
    rm -rf "${LIMA_HOME:?}"

    run -0 create_dummy_instance "orig" '.disk = "1M"'
    # A nested directory, like snapshots/<tag> of the krunkit disk snapshots.
    mkdir -p "${LIMA_HOME}/orig/snapshots/base"
    echo "v1" >"${LIMA_HOME}/orig/snapshots/base/disk"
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
    run -0 limactl rename copy renamed
    assert_file_exists "${LIMA_HOME}/renamed/snapshots/base/disk"
    assert_not_exists "${LIMA_HOME}/copy"
}
