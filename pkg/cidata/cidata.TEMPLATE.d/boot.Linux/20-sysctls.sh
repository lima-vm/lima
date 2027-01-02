#!/bin/sh

# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

set -eux

# Not in `write_files` of user-data, because WSL2 and alpine-iso do not process it
mkdir -p /etc/sysctl.d

# systemd-sysctl has already applied an unchanged file on this boot. Running `sysctl --system` again
# would reset the values that services have set since, e.g. kernel.core_pattern by apport.
if [ -e /etc/sysctl.d/99-lima.conf ] &&
	[ "$(cat "${LIMA_CIDATA_MNT}/sysctl.conf")" = "$(cat /etc/sysctl.d/99-lima.conf)" ] &&
	command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet systemd-sysctl.service; then
	exit 0
fi

cat "${LIMA_CIDATA_MNT}/sysctl.conf" >/etc/sysctl.d/99-lima.conf

if [ "$(basename "$(readlink -f "$(command -v sysctl)")")" = busybox ]; then
	# No support for --system and the "-" prefix. Unknown keys only log an error.
	sed -i 's/^-//' /etc/sysctl.d/99-lima.conf
	rc-service sysctl restart
else
	sysctl --system
fi
