#!/bin/sh

# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

set -eux

# Not in `write_files` of user-data, because WSL2 and alpine-iso do not process it
mkdir -p /etc/sysctl.d
cat "${LIMA_CIDATA_MNT}/sysctl.conf" >/etc/sysctl.d/99-lima.conf

if [ "$(readlink -f "$(command -v sysctl)")" = /bin/busybox ]; then
	# No support for --system and the "-" prefix. Unknown keys are ignored.
	sed -i 's/^-//' /etc/sysctl.d/99-lima.conf
	rc-service sysctl restart
else
	sysctl --system
fi
