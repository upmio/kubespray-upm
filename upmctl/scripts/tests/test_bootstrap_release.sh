#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -P "$(dirname "$0")" && pwd)
project_dir=$(CDPATH= cd -P "$script_dir/../.." && pwd)
repo_dir=$(CDPATH= cd -P "$project_dir/.." && pwd)
temp=$(mktemp -d "${TMPDIR:-/tmp}/upmctl-bootstrap-release-test.XXXXXX")
trap 'rm -rf "$temp"' EXIT HUP INT TERM

version=0.1.2
commit=0123456789abcdef0123456789abcdef01234567
build_date=2026-08-14T00:00:00Z
epoch=1786665600
package="kubespray-upm-bootstrap_${version}_linux_amd64"
archive="$temp/dist/$package.tar.gz"

"$project_dir/scripts/build-bootstrap-release.sh" \
	"$version" "$commit" "$build_date" "$epoch" "$temp/dist"
[ -f "$archive" ] || { echo "bootstrap archive was not created" >&2; exit 1; }

if tar -tzf "$archive" | awk '/^\// || /(^|\/)\.\.($|\/)/ { bad=1 } END { exit bad ? 0 : 1 }'; then
	echo "bootstrap archive contains an unsafe path" >&2
	exit 1
fi

mkdir "$temp/extract"
tar -xzf "$archive" -C "$temp/extract"
root="$temp/extract/$package"
[ -d "$root" ] || { echo "bootstrap archive root is missing" >&2; exit 1; }

cat >"$temp/expected-files" <<'EOF'
LICENSE
README.md
README_libvirt.md
SHA256SUMS
Vagrantfile
containerd-example.yml
libvirt_kubespray_setup.sh
release-manifest.json
tests/test_network_wizard.sh
upm_setup.sh
vagrant-config/bridge_network-config.rb
vagrant-config/nat_network-config.rb
EOF
(
	cd "$root"
	find . -type f -print | sed 's|^\./||' | LC_ALL=C sort
) >"$temp/actual-files"
diff -u "$temp/expected-files" "$temp/actual-files"

for file in README.md README_libvirt.md Vagrantfile containerd-example.yml \
	libvirt_kubespray_setup.sh upm_setup.sh \
	vagrant-config/bridge_network-config.rb vagrant-config/nat_network-config.rb; do
	cmp "$repo_dir/vagrant_setup_scripts/$file" "$root/$file"
done
cmp "$repo_dir/vagrant_setup_scripts/tests/test_network_wizard.sh" "$root/tests/test_network_wizard.sh"
cmp "$repo_dir/LICENSE" "$root/LICENSE"

[ -x "$root/libvirt_kubespray_setup.sh" ] && [ -x "$root/upm_setup.sh" ] && \
	[ -x "$root/tests/test_network_wizard.sh" ] || {
	echo "bootstrap scripts are not executable" >&2
	exit 1
}
for file in LICENSE README.md README_libvirt.md Vagrantfile containerd-example.yml \
	release-manifest.json SHA256SUMS \
	vagrant-config/bridge_network-config.rb vagrant-config/nat_network-config.rb; do
	[ ! -x "$root/$file" ] || { echo "non-executable file has execute permission: $file" >&2; exit 1; }
done

if command -v sha256sum >/dev/null 2>&1; then
	(cd "$root" && sha256sum -c SHA256SUMS >/dev/null)
else
	(cd "$root" && shasum -a 256 -c SHA256SUMS >/dev/null)
fi
(
	cd "$project_dir"
	go run ./scripts/releasemanifest \
		-mode verify -product kubespray-upm-bootstrap -source "$root" \
		-version "$version" -commit "$commit" -build-date "$build_date" \
		-os linux -arch amd64 -validation-tier rocky9-e2e-candidate \
		-archive "$package.tar.gz"
)

if ! (
	cd "$root"
	bash ./tests/test_network_wizard.sh
) >"$temp/bootstrap-self-test.stdout" 2>"$temp/bootstrap-self-test.stderr"; then
	cat "$temp/bootstrap-self-test.stdout"
	cat "$temp/bootstrap-self-test.stderr" >&2
	echo "bootstrap archive self-test failed outside the repository" >&2
	exit 1
fi

echo "bootstrap release builder test passed"

symlink_dist="$temp/symlink-dist"
outside_stage="$temp/outside-stage"
mkdir -p "$symlink_dist" "$outside_stage"
printf '%s\n' "must-survive" >"$outside_stage/sentinel"
ln -s "$outside_stage" "$symlink_dist/.stage"
if "$project_dir/scripts/build-bootstrap-release.sh" \
	"$version" "$commit" "$build_date" "$epoch" "$symlink_dist" \
	>"$temp/symlink-stage.stdout" 2>"$temp/symlink-stage.stderr"; then
	echo "bootstrap builder accepted a symbolic-link staging parent" >&2
	exit 1
fi
[ -L "$symlink_dist/.stage" ] || {
	echo "bootstrap builder modified the symbolic-link staging parent" >&2
	exit 1
}
[ "$(cat "$outside_stage/sentinel")" = "must-survive" ] || {
	echo "bootstrap builder modified data outside the distribution directory" >&2
	exit 1
}
grep -F "release staging parent must be a real directory:" \
	"$temp/symlink-stage.stderr" >/dev/null || {
	echo "bootstrap builder did not report the symbolic-link staging guard" >&2
	exit 1
}

echo "bootstrap release symlink staging guard test passed"

nondirectory_dist="$temp/nondirectory-dist"
mkdir -p "$nondirectory_dist"
printf '%s\n' "must-survive" >"$nondirectory_dist/.stage"
if "$project_dir/scripts/build-bootstrap-release.sh" \
	"$version" "$commit" "$build_date" "$epoch" "$nondirectory_dist" \
	>"$temp/nondirectory-stage.stdout" 2>"$temp/nondirectory-stage.stderr"; then
	echo "bootstrap builder accepted a non-directory staging parent" >&2
	exit 1
fi
[ "$(cat "$nondirectory_dist/.stage")" = "must-survive" ] || {
	echo "bootstrap builder modified the non-directory staging parent" >&2
	exit 1
}
grep -F "release staging parent must be a real directory:" \
	"$temp/nondirectory-stage.stderr" >/dev/null || {
	echo "bootstrap builder did not report the non-directory staging guard" >&2
	exit 1
}

echo "bootstrap release non-directory staging guard test passed"

make_dist="$temp/make-dist"
make -C "$project_dir" release-bootstrap \
	VERSION="$version" GIT_COMMIT="$commit" BUILD_DATE="$build_date" \
	SOURCE_DATE_EPOCH="$epoch" DIST_DIR="$make_dist" >/dev/null
[ -f "$make_dist/$package.tar.gz" ] || {
	echo "make release-bootstrap did not create the companion archive" >&2
	exit 1
}

echo "bootstrap release Make target test passed"
