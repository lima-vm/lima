#!/bin/sh

# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

set -eux

INSTALL_IPTABLES=0
if [ "${LIMA_CIDATA_CONTAINERD_SYSTEM}" = 1 ] || [ "${LIMA_CIDATA_CONTAINERD_USER}" = 1 ]; then
	INSTALL_IPTABLES=1
fi
if [ "${LIMA_CIDATA_UDP_DNS_LOCAL_PORT}" -ne 0 ] || [ "${LIMA_CIDATA_TCP_DNS_LOCAL_PORT}" -ne 0 ]; then
	INSTALL_IPTABLES=1
fi

# Install minimum dependencies
# Run any user provided dependency scripts first
if [ -d "${LIMA_CIDATA_MNT}"/provision.dependency ]; then
	echo "Detected dependency provisioning scripts, running before default dependency installation"
	CODE=0
	for f in "${LIMA_CIDATA_MNT}"/provision.dependency/*; do
		if ! "$f"; then
			CODE=1
		fi
	done
	if [ $CODE != 0 ]; then
		exit "$CODE"
	fi
fi

# apt-get detected through the first bytes of apt-get binary to ensure we're
# matching to an actual binary and not a wrapper script. This case is an issue
# on OpenSuse which wraps its own package manager in to a script named apt-get
# to mimic certain options but doesn't offer full parameters compatibility
# See : https://github.com/lima-vm/lima/pull/1014
if [ "${LIMA_CIDATA_SKIP_DEFAULT_DEPENDENCY_RESOLUTION}" = 1 ]; then
	echo "LIMA_CIDATA_SKIP_DEFAULT_DEPENDENCY_RESOLUTION is set, skipping regular dependency installation"
	exit 0
fi

REMOUNT_VIRTIOFS=0
RELOAD_NETFILTER_MODULES=0
INSTALL_SYSTEMD_PAM=0

if head -c 4 "$(command -v apt-get)" | grep -qP '\x7fELF' >/dev/null 2>&1; then
	pkgs=""
	if [ "${LIMA_CIDATA_MOUNTTYPE}" = "reverse-sshfs" ]; then
		if [ "${LIMA_CIDATA_MOUNTS}" -gt 0 ] && ! command -v sshfs >/dev/null 2>&1; then
			pkgs="${pkgs} sshfs"
		fi
	fi
	if [ "${INSTALL_IPTABLES}" = 1 ] && [ ! -e /usr/sbin/iptables ]; then
		pkgs="${pkgs} iptables"
	fi
	if [ "${LIMA_CIDATA_CONTAINERD_USER}" = 1 ] && ! command -v newuidmap >/dev/null 2>&1; then
		pkgs="${pkgs} uidmap fuse3 dbus-user-session"
	fi
	if ! command -v rsync >/dev/null 2>&1; then
		pkgs="${pkgs} rsync"
	fi
	if [ -n "${pkgs}" ]; then
		DEBIAN_FRONTEND=noninteractive
		export DEBIAN_FRONTEND
		apt-get update
		# shellcheck disable=SC2086
		apt-get install -y --no-upgrade --no-install-recommends -q ${pkgs}
	fi
elif command -v dnf >/dev/null 2>&1; then
	pkgs=""
	extrapkgs=""
	dnf_install_flags="-y --setopt=install_weak_deps=False"
	if ! command -v tar >/dev/null 2>&1; then
		pkgs="${pkgs} tar"
	fi
	if [ "${LIMA_CIDATA_MOUNTTYPE}" = "reverse-sshfs" ]; then
		if [ "${LIMA_CIDATA_MOUNTS}" -gt 0 ] && ! command -v sshfs >/dev/null 2>&1; then
			# fuse-sshfs is not included in EL
			extrapkgs="${extrapkgs} fuse-sshfs"
		fi
	fi
	if [ "${INSTALL_IPTABLES}" = 1 ] && [ ! -e /usr/sbin/iptables ]; then
		pkgs="${pkgs} iptables"
	fi
	if [ "${LIMA_CIDATA_CONTAINERD_USER}" = 1 ]; then
		if ! command -v newuidmap >/dev/null 2>&1; then
			pkgs="${pkgs} shadow-utils"
		fi
		if ! command -v mount.fuse3 >/dev/null 2>&1; then
			pkgs="${pkgs} fuse3"
		fi
	fi
	if ! command -v rsync >/dev/null 2>&1; then
		pkgs="${pkgs} rsync"
	fi
	# Amazon Linux 2027 does not install pam_systemd.so by default, so user@.service fails with
	# "$XDG_RUNTIME_DIR is not set", and SSH sessions are not registered to systemd-logind.
	if command -v systemctl >/dev/null 2>&1 && ! ls /usr/lib*/security/pam_systemd.so >/dev/null 2>&1; then
		pkgs="${pkgs} systemd-pam"
		INSTALL_SYSTEMD_PAM=1
	fi
	# Rootless iptables-nft cannot autoload the comment match: https://github.com/lima-vm/lima/issues/5623
	if [ "${INSTALL_IPTABLES}" = 1 ] && command -v modprobe >/dev/null 2>&1; then
		if ! modprobe -n xt_comment >/dev/null 2>&1; then
			kernel_release="$(uname -r)"
			case "${kernel_release}" in
			*uek*)
				extrapkgs="${extrapkgs} kernel-uek-modules-${kernel_release}"
				RELOAD_NETFILTER_MODULES=1
				;;
			*)
				if dnf -q info "kernel-modules-extra-${kernel_release}" >/dev/null 2>&1; then
					pkgs="${pkgs} kernel-modules-extra-${kernel_release}"
					RELOAD_NETFILTER_MODULES=1
				else
					# Once the distro publishes its next minor release, the default repos
					# move to it and lose the packages for the image's kernel. The repos of
					# the image's own minor release still have them.
					# shellcheck source=/dev/null
					image_releasever="$(. /etc/os-release && echo "${VERSION_ID}")"
					# shellcheck disable=SC2086
					if dnf install ${dnf_install_flags} --releasever="${image_releasever}" "kernel-modules-extra-${kernel_release}"; then
						RELOAD_NETFILTER_MODULES=1
					else
						echo >&2 "WARNING: kernel-modules-extra-${kernel_release} not found; continuing without it"
					fi
				fi
				;;
			esac
		fi
	fi
	if [ -n "${pkgs}" ] || [ -n "${extrapkgs}" ]; then
		epel_install_flags=""
		if grep -q "Oracle Linux Server release 8" /etc/system-release; then
			# repo flag instead of enable repo to reduce metadata syncing on slow Oracle repos
			dnf_install_flags="${dnf_install_flags} --repo ol8_baseos_latest --repo ol8_codeready_builder"
		elif grep -q "release 8" /etc/system-release; then
			dnf_install_flags="${dnf_install_flags} --enablerepo powertools"
		elif grep -q "Oracle Linux Server release 9" /etc/system-release; then
			# shellcheck disable=SC2086
			dnf install ${dnf_install_flags} oracle-epel-release-el9
			dnf config-manager --disable ol9_developer_EPEL >/dev/null 2>&1
			epel_install_flags="${epel_install_flags} --enablerepo ol9_developer_EPEL"
		elif grep -q "Oracle Linux Server release 10" /etc/system-release; then
			oraclelinux_version="$(awk '{print $5}' /etc/system-release)"
			oraclelinux_version_major=$(echo "$oraclelinux_version" | cut -d. -f1)
			oraclelinux_version_minor=$(echo "$oraclelinux_version" | cut -d. -f2)
			oraclelinux_epel_repo="ol${oraclelinux_version_major}_u${oraclelinux_version_minor}_developer_EPEL"
			# shellcheck disable=SC2086
			dnf install ${dnf_install_flags} oracle-epel-release-el${oraclelinux_version_major}
			dnf config-manager --disable "$oraclelinux_epel_repo" >/dev/null 2>&1 || true
			epel_install_flags="${epel_install_flags} --enablerepo $oraclelinux_epel_repo"
		elif grep -q "^Amazon Linux release" /etc/system-release; then
			if [ -n "${extrapkgs}" ]; then
				# fuse-sshfs is provided by the SPAL (Supplementary Packages for Amazon Linux) repository
				# shellcheck disable=SC2086
				dnf install ${dnf_install_flags} spal-release
				dnf config-manager setopt amazonlinux-spal.enabled=0 >/dev/null 2>&1 || true
				epel_install_flags="${epel_install_flags} --enablerepo amazonlinux-spal"
			fi
		elif grep -q -E "release (9|10)" /etc/system-release; then
			# shellcheck disable=SC2086
			dnf install ${dnf_install_flags} epel-release
			# Disable the OpenH264 repository as well, by default
			dnf config-manager --disable epel\* >/dev/null 2>&1
			epel_install_flags="${epel_install_flags} --enablerepo epel"
		fi
		if grep -q "Oracle Linux Server" /etc/system-release && [ "${LIMA_CIDATA_MOUNTTYPE}" = "virtiofs" ]; then
			# The comment-match path may already have appended this package.
			uek_modules_pkg="kernel-uek-modules-$(uname -r)"
			if ! echo " ${extrapkgs} " | grep -F -q " ${uek_modules_pkg} "; then
				extrapkgs="${extrapkgs} ${uek_modules_pkg}"
			fi
			REMOUNT_VIRTIOFS=1
		fi
		case "${extrapkgs}" in
		*kernel-uek-modules-*)
			# Enable repositories like "ol9_UEKR7"
			for repo in $(dnf -q repolist | awk '/UEK/NR>1{print $1}'); do
				epel_install_flags="${epel_install_flags} --enablerepo ${repo}"
			done
			;;
		esac
		if [ -n "${pkgs}" ]; then
			# shellcheck disable=SC2086
			dnf install ${dnf_install_flags} ${pkgs}
		fi
		if [ "${INSTALL_SYSTEMD_PAM}" = 1 ]; then
			# user@.service was already started (and failed) by "loginctl enable-linger" in 20-rootless-base.sh
			systemctl restart "user@${LIMA_CIDATA_UID}.service"
			# The SSH sessions opened so far, including the ControlMaster of the host agent, lack XDG_RUNTIME_DIR.
			# Terminate them so that the host reconnects with a session registered to systemd-logind.
			# This has to be done before installing fuse-sshfs (extrapkgs), so that reverse-sshfs mounts are not terminated.
			pkill -u "${LIMA_CIDATA_UID}" -x 'sshd|sshd-session' || true
		fi
		if [ -n "${extrapkgs}" ]; then
			# shellcheck disable=SC2086
			dnf install ${dnf_install_flags} ${epel_install_flags} ${extrapkgs}
		fi
	fi
	if [ "${LIMA_CIDATA_CONTAINERD_USER}" = 1 ] && [ ! -e /usr/bin/fusermount ]; then
		# Workaround for https://github.com/containerd/stargz-snapshotter/issues/340
		ln -s fusermount3 /usr/bin/fusermount
	fi
elif command -v yum >/dev/null 2>&1; then
	echo "DEPRECATED: CentOS7 and others RHEL-like version 7 are unsupported and might be removed or stop to work in future lima releases"
	pkgs=""
	yum_install_flags="-y"
	if ! rpm -ql epel-release >/dev/null 2>&1; then
		yum install ${yum_install_flags} epel-release
	fi
	if ! command -v tar >/dev/null 2>&1; then
		pkgs="${pkgs} tar"
	fi
	if [ "${LIMA_CIDATA_MOUNTS}" -gt 0 ] && ! command -v sshfs >/dev/null 2>&1; then
		pkgs="${pkgs} fuse-sshfs"
	fi
	if [ "${INSTALL_IPTABLES}" = 1 ] && [ ! -e /usr/sbin/iptables ]; then
		pkgs="${pkgs} iptables"
	fi
	if [ "${LIMA_CIDATA_CONTAINERD_USER}" = 1 ]; then
		if ! command -v newuidmap >/dev/null 2>&1; then
			pkgs="${pkgs} shadow-utils"
		fi
		if ! command -v mount.fuse3 >/dev/null 2>&1; then
			pkgs="${pkgs} fuse3"
		fi
	fi
	if ! command -v rsync >/dev/null 2>&1; then
		pkgs="${pkgs} rsync"
	fi
	if [ -n "${pkgs}" ]; then
		# shellcheck disable=SC2086
		yum install ${yum_install_flags} ${pkgs}
		yum-config-manager --disable epel >/dev/null 2>&1
	fi
elif command -v pacman >/dev/null 2>&1; then
	pkgs=""
	if [ "${LIMA_CIDATA_MOUNTTYPE}" = "reverse-sshfs" ]; then
		if [ "${LIMA_CIDATA_MOUNTS}" -gt 0 ] && ! command -v sshfs >/dev/null 2>&1; then
			pkgs="${pkgs} sshfs"
		fi
	fi
	if ! command -v rsync >/dev/null 2>&1; then
		pkgs="${pkgs} rsync"
	fi
	# other dependencies are preinstalled on Arch Linux
	if [ -n "${pkgs}" ]; then
		# Arch supports only full upgrades. A package installed without one can
		# need a newer library than the image has, and then fails to start.
		# Upgrading the kernel would delete the running kernel's modules, so the
		# guest could not load another module until it reboots.
		# shellcheck disable=SC2086
		pacman -Syu --noconfirm --ignore linux ${pkgs}
	fi
elif command -v zypper >/dev/null 2>&1; then
	pkgs=""
	if [ "${LIMA_CIDATA_MOUNTTYPE}" = "reverse-sshfs" ]; then
		if [ "${LIMA_CIDATA_MOUNTS}" -gt 0 ] && ! command -v sshfs >/dev/null 2>&1; then
			pkgs="${pkgs} sshfs"
		fi
	fi
	if [ "${INSTALL_IPTABLES}" = 1 ] && [ ! -e /usr/sbin/iptables ]; then
		pkgs="${pkgs} iptables"
	fi
	if [ "${LIMA_CIDATA_CONTAINERD_USER}" = 1 ] && ! command -v mount.fuse3 >/dev/null 2>&1; then
		pkgs="${pkgs} fuse3"
	fi
	if ! command -v rsync >/dev/null 2>&1; then
		pkgs="${pkgs} rsync"
	fi
	if [ -n "${pkgs}" ]; then
		# shellcheck disable=SC2086
		zypper --non-interactive install -y --no-recommends ${pkgs}
	fi
elif command -v apk >/dev/null 2>&1; then
	pkgs=""
	if [ "${LIMA_CIDATA_MOUNTTYPE}" = "reverse-sshfs" ]; then
		if [ "${LIMA_CIDATA_MOUNTS}" -gt 0 ] && ! command -v sshfs >/dev/null 2>&1; then
			pkgs="${pkgs} sshfs"
		fi
	fi
	if [ "${INSTALL_IPTABLES}" = 1 ] && ! command -v iptables >/dev/null 2>&1; then
		pkgs="${pkgs} iptables"
	fi
	if ! command -v rsync >/dev/null 2>&1; then
		pkgs="${pkgs} rsync"
	fi
	if [ -n "${pkgs}" ]; then
		apk update
		# shellcheck disable=SC2086
		apk add ${pkgs}
	fi
fi

if [ "${REMOUNT_VIRTIOFS}" = 1 ]; then
	mount -t virtiofs -a
fi
if [ "${RELOAD_NETFILTER_MODULES}" = 1 ]; then
	# Load xt_comment and nft_compat before rootless BuildKit starts.
	"${LIMA_CIDATA_MNT}/boot.Linux/00-modprobe.sh"
fi
