#!/usr/bin/env bash

# SPDX-FileCopyrightText: Copyright The Lima Authors
# SPDX-License-Identifier: Apache-2.0

set -eu -o pipefail

# Functions in this script assume error handling with 'set -e'.
# To ensure 'set -e' works correctly:
# - Use 'set +e' before assignments and '$(set -e; <function>)' to capture output without exiting on errors.
# - Avoid calling functions directly in conditions to prevent disabling 'set -e'.
# - Use 'shopt -s inherit_errexit' (Bash 4.4+) to avoid repeated 'set -e' in all '$(...)'.
shopt -s inherit_errexit || error_exit "inherit_errexit not supported. Please use bash 4.4 or later."

function amazonlinux_print_help() {
	cat <<HELP
$(basename "${BASH_SOURCE[0]}"): Update the Amazon Linux image location in the specified templates

Usage:
  $(basename "${BASH_SOURCE[0]}") <template.yaml>...

Description:
  This script updates the Amazon Linux image location in the specified templates.
  Image location format:

	https://cdn-al<major version>.amazonlinux.com/os-images/<release>/<variant>/al<major version>[-preview]-<variant>-<release>-kernel-<kernel version>-<arch>.<extension>

  The latest release is detected from the redirect of the following URL:

	https://cdn-al<major version>.amazonlinux.com/os-images/latest/

  The image filename and digest are fetched from <variant>/SHA256SUMS of the release.

  The downloaded files will be cached in the Lima cache directory.

Examples:
  Update the Amazon Linux image location in templates/**.yaml:
  $ $(basename "${BASH_SOURCE[0]}") templates/**.yaml

  Update the Amazon Linux image location in ~/.lima/amazonlinux-2027/lima.yaml:
  $ $(basename "${BASH_SOURCE[0]}") ~/.lima/amazonlinux-2027/lima.yaml
  $ limactl factory-reset amazonlinux-2027

Flags:
  -h, --help          Print this help message
HELP
}

# print the URL spec for the given location
function amazonlinux_url_spec_from_location() {
	local location=$1 jq_filter url_spec
	jq_filter='capture("
		^https://cdn-al(?<major_version>\\d+)\\.amazonlinux\\.com/os-images/(?<path_release>[^/]+)/(?<variant>[^/]+)/
		al(?<filename_major_version>\\d+)(?<preview>-preview)?-(?<filename_variant>[^-]+)-(?<release>[^-]+)-kernel-(?<kernel_version>[^-]+)-(?<arch>[^.]+)\\.(?<file_extension>.*)$
	";"x")
	'
	url_spec=$(jq -e -r "${jq_filter}" <<<"\"${location}\"")
	echo "${url_spec}"
}

function amazonlinux_latest_image_entry_for_url_spec() {
	local url_spec=$1 major_version variant arch file_extension latest_url release directory downloaded_sha256sums filename
	major_version=$(jq -e -r '.major_version' <<<"${url_spec}")
	variant=$(jq -e -r '.variant' <<<"${url_spec}")
	arch=$(jq -e -r '.arch' <<<"${url_spec}")
	file_extension=$(jq -e -r '.file_extension' <<<"${url_spec}")
	latest_url=$(validate_url "https://cdn-al${major_version}.amazonlinux.com/os-images/latest/")
	[[ ${latest_url} =~ /os-images/([^/]+)/$ ]] || error_exit "Failed to detect the latest release from ${latest_url}"
	release=${BASH_REMATCH[1]}
	[[ ${release} != "latest" ]] || error_exit "https://cdn-al${major_version}.amazonlinux.com/os-images/latest/ was not redirected"
	directory="https://cdn-al${major_version}.amazonlinux.com/os-images/${release}/${variant}/"
	downloaded_sha256sums=$(download_to_cache "${directory}SHA256SUMS")
	filename=$(awk -v arch="${arch}" -v ext="${file_extension}" '
		$2 ~ ("-" arch "\\.") && substr($2, length($2) - length(ext) + 1) == ext { print $2 }
	' "${downloaded_sha256sums}")
	[[ -n ${filename} && $(wc -l <<<"${filename}") -eq 1 ]] ||
		error_exit "Failed to find a unique *-${arch}.${file_extension} image in ${directory}SHA256SUMS"
	local location digest
	location=$(validate_url_without_redirect "${directory}${filename}")
	# shellcheck disable=SC2034
	digest="sha256:$(awk -v f="${filename}" '$2 == f { print $1 }' "${downloaded_sha256sums}")"
	arch=$(limayaml_arch "${arch}")
	json_vars location arch digest
}

function amazonlinux_cache_key_for_image_kernel() {
	local location=$1 url_spec
	url_spec=$(amazonlinux_url_spec_from_location "${location}")
	jq -r '["amazonlinux", .major_version, .variant, .arch, .file_extension] | join(":")' <<<"${url_spec}"
}

function amazonlinux_image_entry_for_image_kernel() {
	local location=$1 kernel_is_not_supported=$2 url_spec image_entry=''
	[[ ${kernel_is_not_supported} == "null" ]] || echo "Updating kernel information is not supported on Amazon Linux" >&2
	url_spec=$(amazonlinux_url_spec_from_location "${location}")
	image_entry=$(amazonlinux_latest_image_entry_for_url_spec "${url_spec}")
	# shellcheck disable=SC2031
	if [[ -z ${image_entry} ]]; then
		error_exit "Failed to get the ${url_spec} image location for ${location}"
	elif jq -e ".location == \"${location}\"" <<<"${image_entry}" >/dev/null; then
		echo "Image location is up-to-date: ${location}" >&2
	else
		echo "${image_entry}"
	fi
}

# check if the script is executed or sourced
# shellcheck disable=SC1091
if [[ ${BASH_SOURCE[0]} == "${0}" ]]; then
	scriptdir=$(dirname "${BASH_SOURCE[0]}")
	# shellcheck source=./cache-common-inc.sh
	. "${scriptdir}/cache-common-inc.sh"

	# shellcheck source=/dev/null # avoid shellcheck hangs on source looping
	. "${scriptdir}/update-template.sh"
else
	# this script is sourced
	if [[ -v SUPPORTED_DISTRIBUTIONS ]]; then
		SUPPORTED_DISTRIBUTIONS+=("amazonlinux")
	else
		declare -a SUPPORTED_DISTRIBUTIONS=("amazonlinux")
	fi
	return 0
fi

declare -a templates=()
while [[ $# -gt 0 ]]; do
	case "$1" in
	-h | --help)
		amazonlinux_print_help
		exit 0
		;;
	-d | --debug) set -x ;;
	*.yaml) templates+=("$1") ;;
	*)
		error_exit "Unknown argument: $1"
		;;
	esac
	shift
done

if [[ ${#templates[@]} -eq 0 ]]; then
	amazonlinux_print_help
	exit 0
fi

declare -A image_entry_cache=()

for template in "${templates[@]}"; do
	echo "Processing ${template}"
	# 1. extract location by parsing template using arch
	yq_filter="
		.images[] | [.location, .kernel.location, .kernel.cmdline] | @tsv
	"
	parsed=$(yq eval "${yq_filter}" "${template}")

	# 2. get the image location
	arr=()
	while IFS= read -r line; do arr+=("${line}"); done <<<"${parsed}"
	locations=("${arr[@]}")
	for ((index = 0; index < ${#locations[@]}; index++)); do
		[[ ${locations[index]} != "null" ]] || continue
		set -e
		IFS=$'\t' read -r location kernel_location kernel_cmdline <<<"${locations[index]}"
		set +e # Disable 'set -e' to avoid exiting on error for the next assignment.
		cache_key=$(
			set -e # Enable 'set -e' for the next command.
			amazonlinux_cache_key_for_image_kernel "${location}" "${kernel_location}"
		) # Check exit status separately to prevent disabling 'set -e' by using the function call in the condition.
		# shellcheck disable=2181
		[[ $? -eq 0 ]] || continue
		image_entry=$(
			set -e # Enable 'set -e' for the next command.
			if [[ -v image_entry_cache[${cache_key}] ]]; then
				echo "${image_entry_cache[${cache_key}]}"
			else
				amazonlinux_image_entry_for_image_kernel "${location}" "${kernel_location}"
			fi
		) # Check exit status separately to prevent disabling 'set -e' by using the function call in the condition.
		# shellcheck disable=2181
		[[ $? -eq 0 ]] || continue
		set -e
		image_entry_cache[${cache_key}]="${image_entry}"
		if [[ -n ${image_entry} ]]; then
			[[ ${kernel_cmdline} != "null" ]] &&
				jq -e 'has("kernel")' <<<"${image_entry}" >/dev/null &&
				image_entry=$(jq ".kernel.cmdline = \"${kernel_cmdline}\"" <<<"${image_entry}")
			echo "${image_entry}" | jq
			limactl edit --log-level error --set "
				.images[${index}] *= ${image_entry}|
				(.images[${index}] | ..) style = \"double\"
			" "${template}"
		fi
	done
done
