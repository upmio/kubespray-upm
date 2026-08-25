#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -P "$(dirname "$0")" && pwd)
repo_dir=$(CDPATH='' cd -P "$script_dir/../.." && pwd)
release_version_file=$script_dir/../RELEASE_VERSION

git_value() {
	git -C "$repo_dir" "$@" 2>/dev/null || true
}

validate_release_version() {
	version=$1
	case "$version" in
		''|*[!0-9.]*|.*|*.|*..*) return 1 ;;
	esac
	major=${version%%.*}
	remainder=${version#*.}
	minor=${remainder%%.*}
	patch=${remainder#*.}
	[ "$patch" != "$remainder" ] || return 1
	case "$patch" in *.*) return 1 ;; esac
	for component in "$major" "$minor" "$patch"; do
		case "$component" in
			0|[1-9]|[1-9][0-9]*) ;;
			*) return 1 ;;
		esac
	done
}

release_version() {
	if [ ! -f "$release_version_file" ] || [ -L "$release_version_file" ]; then
		echo "RELEASE_VERSION must be a regular non-symlink file" >&2
		exit 2
	fi
	line_count=$(wc -l < "$release_version_file" | tr -d '[:space:]')
	if [ "$line_count" != 1 ] || ! IFS= read -r version < "$release_version_file"; then
		echo "RELEASE_VERSION must contain exactly one newline-terminated line" >&2
		exit 2
	fi
	if ! validate_release_version "$version"; then
		echo "RELEASE_VERSION must contain a canonical x.y.z version" >&2
		exit 2
	fi
	printf '%s\n' "$version"
}

source_epoch() {
	if [ -n "${SOURCE_DATE_EPOCH:-}" ]; then
		case "$SOURCE_DATE_EPOCH" in
			*[!0-9]*|'')
				echo "SOURCE_DATE_EPOCH must be a non-negative integer" >&2
				exit 2
				;;
		esac
		printf '%s\n' "$SOURCE_DATE_EPOCH"
		return
	fi

	epoch=$(git_value log -1 --format=%ct)
	if [ -n "$epoch" ]; then
		printf '%s\n' "$epoch"
	else
		printf '0\n'
	fi
}

format_epoch() {
	epoch=$1
	if date -u -d "@$epoch" '+%Y-%m-%dT%H:%M:%SZ' >/dev/null 2>&1; then
		date -u -d "@$epoch" '+%Y-%m-%dT%H:%M:%SZ'
	elif date -u -r "$epoch" '+%Y-%m-%dT%H:%M:%SZ' >/dev/null 2>&1; then
		date -u -r "$epoch" '+%Y-%m-%dT%H:%M:%SZ'
	else
		echo "cannot convert SOURCE_DATE_EPOCH using the installed date command" >&2
		exit 2
	fi
}

case "${1:-}" in
	release-version)
		release_version
		;;
	version)
		version=$(release_version)
		tag=$(git_value tag --points-at HEAD --list 'upmctl-v*')
		if [ -n "$tag" ]; then
			case "$tag" in
			*'
'*)
				echo "multiple exact upmctl version tags point at HEAD" >&2
				exit 2
				;;
			esac
			tag_version=${tag#upmctl-v}
			if [ "$tag_version" != "$version" ]; then
				echo "exact upmctl tag version $tag_version does not match RELEASE_VERSION $version" >&2
				exit 2
			fi
			printf '%s\n' "$version"
		else
			printf '%s-dev\n' "$version"
		fi
		;;
	commit)
		commit=$(git_value rev-parse HEAD)
		if [ -n "$commit" ] && [ -n "$(git_value status --porcelain -- upmctl vagrant_setup_scripts LICENSE)" ]; then
			commit=$commit-dirty
		fi
		printf '%s\n' "${commit:-unknown}"
		;;
	epoch)
		source_epoch
		;;
	date)
		format_epoch "$(source_epoch)"
		;;
	*)
		echo "usage: $0 {release-version|version|commit|epoch|date}" >&2
		exit 2
		;;
esac
