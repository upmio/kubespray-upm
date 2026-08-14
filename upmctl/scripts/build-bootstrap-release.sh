#!/bin/sh
set -eu

if [ "$#" -ne 5 ]; then
	echo "usage: $0 VERSION COMMIT BUILD_DATE SOURCE_DATE_EPOCH DIST_DIR" >&2
	exit 2
fi

version=$1
commit=$2
build_date=$3
source_date_epoch=$4
dist_dir=$5

case "$version" in
	''|*[!0-9A-Za-z._+-]*) echo "invalid release version: $version" >&2; exit 2 ;;
esac
case "$commit" in
	''|*[!0-9A-Za-z._-]*) echo "invalid release commit: $commit" >&2; exit 2 ;;
esac
case "$build_date" in
	''|*[!0-9TZ:.-]*) echo "invalid release build date: $build_date" >&2; exit 2 ;;
esac
case "$source_date_epoch" in
	''|*[!0-9]*) echo "invalid SOURCE_DATE_EPOCH: $source_date_epoch" >&2; exit 2 ;;
esac

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/.." && pwd)
repo_dir=$(CDPATH= cd -P "$project_dir/.." && pwd)
source_dir="$repo_dir/vagrant_setup_scripts"
case "$dist_dir" in
	/*) dist_path=$dist_dir ;;
	*) dist_path=$project_dir/$dist_dir ;;
esac
dist_dir_abs=$(mkdir -p "$dist_path" && CDPATH= cd -P "$dist_path" && pwd)
package_name="kubespray-upm-bootstrap_${version}_linux_amd64"
stage_parent="$dist_dir_abs/.stage"
stage="$stage_parent/$package_name"
archive="$dist_dir_abs/$package_name.tar.gz"

if [ -L "$stage_parent" ] || { [ -e "$stage_parent" ] && [ ! -d "$stage_parent" ]; }; then
	echo "release staging parent must be a real directory: $stage_parent" >&2
	exit 1
fi
rm -rf "$stage"
mkdir -p "$stage/tests" "$stage/vagrant-config"
for file in README.md README_libvirt.md Vagrantfile containerd-example.yml \
	libvirt_kubespray_setup.sh upm_setup.sh; do
	[ -f "$source_dir/$file" ] && [ ! -L "$source_dir/$file" ] || {
		echo "required bootstrap source is missing or not a regular file: vagrant_setup_scripts/$file" >&2
		exit 1
	}
	cp "$source_dir/$file" "$stage/$file"
done
[ -f "$source_dir/tests/test_network_wizard.sh" ] && [ ! -L "$source_dir/tests/test_network_wizard.sh" ] || {
	echo "required bootstrap self-test is missing or not a regular file: vagrant_setup_scripts/tests/test_network_wizard.sh" >&2
	exit 1
}
cp "$source_dir/tests/test_network_wizard.sh" "$stage/tests/test_network_wizard.sh"
for file in bridge_network-config.rb nat_network-config.rb; do
	[ -f "$source_dir/vagrant-config/$file" ] && [ ! -L "$source_dir/vagrant-config/$file" ] || {
		echo "required bootstrap source is missing or not a regular file: vagrant_setup_scripts/vagrant-config/$file" >&2
		exit 1
	}
	cp "$source_dir/vagrant-config/$file" "$stage/vagrant-config/$file"
done
[ -f "$repo_dir/LICENSE" ] && [ ! -L "$repo_dir/LICENSE" ] || {
	echo "required release license is missing or not a regular file: LICENSE" >&2
	exit 1
}
cp "$repo_dir/LICENSE" "$stage/LICENSE"

chmod 0755 "$stage/libvirt_kubespray_setup.sh" "$stage/upm_setup.sh" "$stage/tests/test_network_wizard.sh"
chmod 0644 "$stage/LICENSE" "$stage/README.md" "$stage/README_libvirt.md" \
	"$stage/Vagrantfile" "$stage/containerd-example.yml" "$stage/vagrant-config/"*.rb
chmod 0755 "$stage/tests" "$stage/vagrant-config"

(
	cd "$project_dir"
	go run ./scripts/releasemanifest \
		-mode generate -product kubespray-upm-bootstrap \
		-source "$stage" -output "$stage/release-manifest.json" \
		-version "$version" -commit "$commit" -build-date "$build_date" \
		-os linux -arch amd64 -validation-tier rocky9-e2e-candidate \
		-archive "$package_name.tar.gz"
)
"$script_dir/write-checksums.sh" "$stage" "$stage/SHA256SUMS"
(
	cd "$project_dir"
	go run ./scripts/package-release.go -source "$stage" -output "$archive" -epoch "$source_date_epoch"
)
rm -rf "$stage"
rmdir "$stage_parent" 2>/dev/null || true
