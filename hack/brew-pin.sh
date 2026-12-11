#!/bin/bash

# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

# This script pins Homebrew itself to the specified version, and the
# homebrew/core tap to the specified commit, so that `brew install` uses the
# formulae (and the bottles) of that commit.
#
# Homebrew no longer publishes bottles for Intel macOS, so `brew install`
# builds everything from source on Intel macOS (https://github.com/lima-vm/lima/issues/5999).
# Pinning homebrew/core to a commit from before the bottles were dropped lets
# the CI keep pouring the old bottles.
# Homebrew itself is pinned too, as a newer version of Homebrew may stop
# accepting the old formulae.
#
# When $GITHUB_ENV is set, the environment variables needed for using the
# pinned versions are propagated to the subsequent steps of the GitHub Actions job.
# Otherwise they have to be set manually:
#
#   export HOMEBREW_NO_INSTALL_FROM_API=1 HOMEBREW_NO_AUTO_UPDATE=1

set -eu -o pipefail

if [[ $# -ne 2 ]]; then
	echo "Usage: $0 BREW_VERSION CORE_COMMIT" >&2
	exit 1
fi
BREW_VERSION=$1
CORE_COMMIT=$2

ENVS=(
	# Use the local homebrew/core tap rather than the JSON API
	HOMEBREW_NO_INSTALL_FROM_API=1
	# Do not let `brew` move itself and the tap to the latest versions
	HOMEBREW_NO_AUTO_UPDATE=1
)
export "${ENVS[@]}"

BREW_REPO="$(brew --repository)"
git -C "$BREW_REPO" fetch -q https://github.com/Homebrew/brew "refs/tags/${BREW_VERSION}:refs/tags/${BREW_VERSION}"
git -C "$BREW_REPO" checkout -q "refs/tags/${BREW_VERSION}"
brew --version

TAP_DIR="${BREW_REPO}/Library/Taps/homebrew/homebrew-core"
rm -rf "$TAP_DIR"
mkdir -p "$TAP_DIR"
git -C "$TAP_DIR" init -q
git -C "$TAP_DIR" remote add origin https://github.com/Homebrew/homebrew-core
git -C "$TAP_DIR" fetch -q --depth=1 origin "$CORE_COMMIT"
git -C "$TAP_DIR" checkout -q -B master FETCH_HEAD
git -C "$TAP_DIR" log -1 --format='Pinned homebrew/core to %H (%cd)'

if [[ -n ${GITHUB_ENV:-} ]]; then
	printf '%s\n' "${ENVS[@]}" >>"$GITHUB_ENV"
fi
