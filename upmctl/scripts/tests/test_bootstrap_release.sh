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

validate_guest_clock_contract() {
	vagrantfile=$1
	guest_clock_contract_failed=0

	awk '
		/^[[:space:]]*node\.vm\.provision[[:space:]]+"shell",[[:space:]]+inline:[[:space:]]+"timedatectl set-local-rtc 0",[[:space:]]*$/ {
			count++
		}
		END { exit count == 1 ? 0 : 1 }
	' "$vagrantfile" || {
		echo "bootstrap Vagrantfile must provision guests with an explicit UTC RTC contract" >&2
		guest_clock_contract_failed=1
	}
	awk '
		/^[[:space:]]*\$time_zone[[:space:]]*\|\|=[[:space:]]*"Asia\/Shanghai"([[:space:]]*#.*)?[[:space:]]*$/ {
			count++
		}
		END { exit count == 1 ? 0 : 1 }
	' "$vagrantfile" &&
		awk '
			/^[[:space:]]*node\.vm\.provision[[:space:]]+"shell",[[:space:]]+inline:[[:space:]]+"timedatectl set-timezone #\{\$time_zone\}",[[:space:]]*$/ {
				count++
			}
			END { exit count == 1 ? 0 : 1 }
		' "$vagrantfile" || {
		echo "bootstrap Vagrantfile must keep Asia/Shanghai as the provisioned guest timezone" >&2
		guest_clock_contract_failed=1
	}

	[ "$guest_clock_contract_failed" -eq 0 ]
}

validate_guest_baseline_provisioner_contract() {
	vagrantfile=$1
	contract_failed=0
	volume_group_pattern='\A[A-Za-z0-9_+][A-Za-z0-9_.+-]{0,126}\z'

	grep -F "unless /$volume_group_pattern/.match?(volume_group)" "$vagrantfile" >/dev/null || {
		echo "bootstrap Vagrantfile must enforce the canonical 127-character safe VolumeGroup contract" >&2
		contract_failed=1
	}
	if command -v ruby >/dev/null 2>&1; then
		ruby -e '
			pattern = /\A[A-Za-z0-9_+][A-Za-z0-9_.+-]{0,126}\z/
			valid = ["a" * 63, "a" * 64, "a" * 127, "+vg.data-1", "_vg.data-1"]
			invalid = ["", "a" * 128, "-vg", ".vg"]
			exit(valid.all? { |value| pattern.match?(value) } && invalid.none? { |value| pattern.match?(value) } ? 0 : 1)
		' || {
			echo "bootstrap VolumeGroup regex failed its 63/64/127/128 or leading-character boundary cases" >&2
			contract_failed=1
		}
	else
		echo "ruby is required to validate the bootstrap Vagrantfile VolumeGroup contract" >&2
		contract_failed=1
	fi

	for provisioner in \
		upmctl-rocky-network \
		upmctl-safe-storage-vg \
		upmctl-disable-swap \
		upmctl-disable-firewalld \
		upmctl-set-rtc-utc \
		upmctl-set-timezone; do
		count=$(grep -F -c "name: \"$provisioner\"" "$vagrantfile" || true)
		if [ "$count" -ne 1 ]; then
			echo "bootstrap Vagrantfile must define exactly one named $provisioner provisioner" >&2
			contract_failed=1
		fi
	done

	storage_script="$temp/upmctl-safe-storage-vg.sh"
	awk '
		/name: "upmctl-safe-storage-vg"/ { named = 1; next }
		named && /inline: <<-SHELL/ { capture = 1; next }
		capture && /^[[:space:]]*SHELL[[:space:]]*$/ { complete = 1; exit }
		capture { print }
		END { if (!complete) exit 1 }
	' "$vagrantfile" |
		sed \
			-e 's/#{expected_disk_count}/2/g' \
			-e 's/#{expected_disk_size_bytes}/214748364800/g' \
			-e 's/#{volume_group}/local_vg_dev/g' \
			>"$storage_script" || {
		echo "bootstrap Vagrantfile safe storage provisioner could not be extracted" >&2
		contract_failed=1
	}

	if [ -s "$storage_script" ]; then
		bash -n "$storage_script" || {
			echo "bootstrap Vagrantfile safe storage provisioner is not valid bash" >&2
			contract_failed=1
		}

		grep -F "readonly mapping_prefix='/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-'" \
			"$storage_script" >/dev/null || {
			echo "safe storage provisioner must use the exact libvirt stable disk mapping prefix" >&2
			contract_failed=1
		}
		grep -F '(( ${#mapped_links[@]} == expected_count ))' "$storage_script" >/dev/null &&
			grep -F '[[ -z "${seen_devices[$device]+present}" ]]' "$storage_script" >/dev/null || {
			echo "safe storage provisioner must reject extra and duplicate stable disk mappings" >&2
			contract_failed=1
		}
		grep -F 'blockdev --getsize64 "$device"' "$storage_script" >/dev/null &&
			grep -F 'lsblk -snrpo NAME "$root_source"' "$storage_script" >/dev/null &&
			grep -F 'mountpoints=$(lsblk -nrpo MOUNTPOINTS "$device")' "$storage_script" >/dev/null &&
			grep -F 'wipefs --no-act --noheadings --output TYPE "$device"' "$storage_script" >/dev/null &&
			grep -F 'pvs --readonly --noheadings -o pv_name --select "pv_name=$device"' "$storage_script" >/dev/null &&
			grep -F 'vgs --readonly --noheadings -o vg_name --select "vg_name=$volume_group"' "$storage_script" >/dev/null || {
			echo "safe storage provisioner is missing a required read-only safety check" >&2
			contract_failed=1
		}
		grep -F 'pvcreate "${disk_devices[@]}"' "$storage_script" >/dev/null &&
			grep -F 'vgcreate "$volume_group" "${disk_devices[@]}"' "$storage_script" >/dev/null || {
			echo "safe storage provisioner must mutate only the exact validated disk array" >&2
			contract_failed=1
		}
		if grep -E 'lsblk[[:space:]]+-d[^[:space:]]*[[:space:]]+NAME,TYPE|vgextend|pvcreate[^\n]*(--force|[[:space:]]-f([[:space:]]|$))|wipefs[^\n]*(--all|[[:space:]]-a([[:space:]]|$))' \
			"$storage_script" >/dev/null; then
			echo "safe storage provisioner contains a broad scan, extension, force, or wipe mutation" >&2
			contract_failed=1
		fi
	fi

	[ "$contract_failed" -eq 0 ]
}

bootstrap_contract_failed=0
halt_timeout=$(
	awk '
		/^[[:space:]]*config\.vm\.graceful_halt_timeout[[:space:]]*=/ {
			count++
			if ($2 == "=" && $3 ~ /^[0-9]+$/ && NF == 3) {
				value = $3
			} else {
				invalid = 1
			}
		}
		END {
			if (count != 1 || invalid) exit 1
			print value
		}
	' "$root/Vagrantfile"
) || {
	echo "bootstrap Vagrantfile must set one fixed numeric config.vm.graceful_halt_timeout" >&2
	bootstrap_contract_failed=1
	halt_timeout=
}
if [ -n "$halt_timeout" ] && {
	[ "$halt_timeout" -ne 180 ] ||
	[ "$halt_timeout" -le 60 ] ||
	[ "$halt_timeout" -ge 300 ];
}; then
	echo "bootstrap Vagrantfile graceful halt timeout must be fixed at 180 seconds (greater than 60 and less than 300)" >&2
	bootstrap_contract_failed=1
fi
if ! validate_guest_clock_contract "$root/Vagrantfile"; then
	bootstrap_contract_failed=1
fi
if ! validate_guest_baseline_provisioner_contract "$root/Vagrantfile"; then
	bootstrap_contract_failed=1
fi
[ "$bootstrap_contract_failed" -eq 0 ] || exit 1

rtc_commented_fixture="$temp/Vagrantfile.rtc-commented"
awk '
	/^[[:space:]]*node\.vm\.provision[[:space:]]+"shell",[[:space:]]+inline:[[:space:]]+"timedatectl set-local-rtc 0",[[:space:]]*$/ {
		print "# " $0
		changed++
		next
	}
	{ print }
	END { if (changed != 1) exit 1 }
' "$root/Vagrantfile" >"$rtc_commented_fixture"
if validate_guest_clock_contract "$rtc_commented_fixture" \
	>"$temp/rtc-commented.stdout" 2>"$temp/rtc-commented.stderr"; then
	echo "bootstrap clock contract accepted a commented UTC RTC provision command" >&2
	exit 1
fi
grep -F "bootstrap Vagrantfile must provision guests with an explicit UTC RTC contract" \
	"$temp/rtc-commented.stderr" >/dev/null || {
	echo "bootstrap clock contract did not report the commented UTC RTC provision command" >&2
	exit 1
}

timezone_commented_fixture="$temp/Vagrantfile.timezone-commented"
awk '
	/^[[:space:]]*node\.vm\.provision[[:space:]]+"shell",[[:space:]]+inline:[[:space:]]+"timedatectl set-timezone #\{\$time_zone\}",[[:space:]]*$/ {
		print "# " $0
		changed++
		next
	}
	{ print }
	END { if (changed != 1) exit 1 }
' "$root/Vagrantfile" >"$timezone_commented_fixture"
if validate_guest_clock_contract "$timezone_commented_fixture" \
	>"$temp/timezone-commented.stdout" 2>"$temp/timezone-commented.stderr"; then
	echo "bootstrap clock contract accepted a commented timezone provision command" >&2
	exit 1
fi
grep -F "bootstrap Vagrantfile must keep Asia/Shanghai as the provisioned guest timezone" \
	"$temp/timezone-commented.stderr" >/dev/null || {
	echo "bootstrap clock contract did not report the commented timezone provision command" >&2
	exit 1
}

echo "bootstrap release guest clock contract test passed"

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
