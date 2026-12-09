#!/usr/bin/env bash

set -euo pipefail

TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SETUP_SCRIPT="${TEST_DIR}/../libvirt_kubespray_setup.sh"

# shellcheck source=../libvirt_kubespray_setup.sh
source "$SETUP_SCRIPT"
trap - EXIT INT TERM
ALLOW_NON_TTY_INPUT=true

tests_run=0

run_test() {
    local name="$1"
    shift
    if "$@"; then
        printf 'ok - %s\n' "$name"
    else
        printf 'not ok - %s\n' "$name" >&2
        return 1
    fi
    tests_run=$((tests_run + 1))
}

test_rocky_libvirt_packages_use_distribution_package_names() (
    local package
    for package in $LIBVIRT_PACKAGES; do
        [[ $package != "libvirt-python3" ]] || return 1
    done
    [[ " $LIBVIRT_PACKAGES " == *" python3-libvirt "* ]]
)

test_sudo_preflight_rejects_root_operator() (
    local temp_root output
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    : >"$temp_root/sudo-calls"
    export SUDO_CALLS="$temp_root/sudo-calls"
    current_effective_uid() { printf '%s\n' 0; }
    has_controlling_tty() { return 0; }
    sudo() {
        printf '%s\n' "$*" >>"$SUDO_CALLS"
        return 0
    }
    error_exit() {
        printf '%s\n' "$1"
        exit 1
    }

    if output=$(check_sudo_privileges 2>&1); then
        return 1
    fi
    [[ $output == *"non-root operator"* ]]
    [[ ! -s $SUDO_CALLS ]]
)

test_sudo_preflight_fails_clearly_without_tty() (
    local temp_root output
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    : >"$temp_root/sudo-calls"
    export SUDO_CALLS="$temp_root/sudo-calls"
    current_effective_uid() { printf '%s\n' 1000; }
    has_controlling_tty() { return 1; }
    sudo() {
        printf '%s\n' "$*" >>"$SUDO_CALLS"
        return 1
    }
    error_exit() {
        printf '%s\n' "$1"
        exit 1
    }

    if output=$(check_sudo_privileges 2>&1); then
        return 1
    fi
    [[ $output == *"controlling TTY"* ]]
    [[ $(paste -sd, "$SUDO_CALLS") == "-n true" ]]
)

test_sudo_preflight_uses_tty_credential_validation() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    : >"$temp_root/sudo-calls"
    export SUDO_CALLS="$temp_root/sudo-calls"
    current_effective_uid() { printf '%s\n' 1000; }
    has_controlling_tty() { return 0; }
    sudo() {
        printf '%s\n' "$*" >>"$SUDO_CALLS"
        [[ ${1:-} == "-v" ]]
    }

    check_sudo_privileges >/dev/null
    [[ $(paste -sd, "$SUDO_CALLS") == "-n true,-v" ]]
)

test_main_runs_sudo_preflight_before_privileged_system_checks() (
    local body before_preflight
    body=$(declare -f main)
    [[ $body == *"check_sudo_privileges"* ]]
    before_preflight=${body%%check_sudo_privileges*}
    [[ $before_preflight != *"check_system_requirements"* ]]
    [[ $before_preflight != *"check_ntp_synchronization"* ]]
)

test_vagrant_ansible_provisioner_uses_upmctl_bound_executable() (
    local vagrantfile="${TEST_DIR}/../Vagrantfile"
    grep -Fq "UPMCTL_ANSIBLE_PLAYBOOK" "$vagrantfile"
    grep -Fq "ansible.playbook_command" "$vagrantfile"
)

test_existing_vm_recommended_resume_skips_destructive_storage_reprovision() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    mkdir -p "$temp_root/vagrant_setup_scripts/kubespray-upm"
    cp "$SETUP_SCRIPT" "$temp_root/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
    cp "${TEST_DIR}/../Vagrantfile" "$temp_root/vagrant_setup_scripts/kubespray-upm/Vagrantfile"

    TEMP_ROOT="$temp_root" bash <<'EOF'
set -euo pipefail
source "$TEMP_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM

extract_vagrant_config_variables() {
    G_OS=rockylinux9
    G_INSTANCE_NAME_PREFIX=k8s
    G_NUM_INSTANCES=7
}
parse_vagrant_config() { return 0; }
prompt_yes_no() { return 0; }
configure_containerd_registries() { :; }
configure_kubectl_access() { return 0; }
configure_cilium_load_balancer() { :; }
display_cluster_info() { :; }
sudo() {
    if [[ $* == "virsh list --all" ]]; then
        local index
        for index in 1 2 3 4 5 6 7; do
            printf '%s kubesprayk8s-%s running\n' "$index" "$index"
        done
        return 0
    fi
    return 2
}
vagrant() {
    printf '%s\n' "$*" >>"$TEMP_ROOT/vagrant-calls"
    if [[ $* == "box list" ]]; then
        printf 'bento/rockylinux-9.6 (libvirt, 202508.03.0)\n'
    fi
}

vagrant_and_run_kubespray <<<"1" >/dev/null

[[ $(grep -Fxc 'provision --provision-with upm-storage-check,ansible' "$TEMP_ROOT/vagrant-calls") == 1 ]]
if grep -Fq 'up --provider=libvirt --no-parallel --provision' "$TEMP_ROOT/vagrant-calls"; then
    printf 'recommended existing-VM recovery replayed the fail-closed storage provisioner\n' >&2
    exit 1
fi
EOF
)

test_interactive_vm_network_defaults_to_nat() (
    NETWORK_TYPE=""
    NETWORK_TYPE_EXPLICIT=false
    AUTO_CONFIRM=false
    configure_vm_networking_interactive <<<"" >/dev/null
    [[ $NETWORK_TYPE == "nat" ]]
)

test_interactive_vm_network_can_select_bridge() (
    NETWORK_TYPE=""
    NETWORK_TYPE_EXPLICIT=false
    AUTO_CONFIRM=false
    configure_vm_networking_interactive <<<"2" >/dev/null
    [[ $NETWORK_TYPE == "bridge" ]]
)

test_auto_confirm_uses_safe_vm_network_default() (
    NETWORK_TYPE=""
    NETWORK_TYPE_EXPLICIT=false
    AUTO_CONFIRM=true
    configure_vm_networking_interactive >/dev/null
    [[ $NETWORK_TYPE == "nat" ]]
)

test_cli_network_preset_is_preserved() (
    NETWORK_TYPE="bridge"
    NETWORK_TYPE_EXPLICIT=true
    AUTO_CONFIRM=false
    configure_vm_networking_interactive >/dev/null
    [[ $NETWORK_TYPE == "bridge" ]]
)

test_interactive_cni_defaults_to_calico() (
    NETWORK_PLUGIN_EXPLICIT=false
    AUTO_CONFIRM=false
    K8S_NETWORK_PLUGIN="calico"
    CILIUM_KUBE_PROXY_REPLACEMENT=false
    CILIUM_LOAD_BALANCER_ENABLED=false
    CILIUM_L2_INTERFACE_EXPLICIT=false
    configure_kubernetes_networking_interactive <<<"" >/dev/null
    [[ $K8S_NETWORK_PLUGIN == "calico" ]]
)

test_interactive_cilium_load_balancer_plan() (
    NETWORK_TYPE="bridge"
    G_NUM_INSTANCES=8
    G_SUBNET="192.168.29"
    G_NETMASK="255.255.240.0"
    G_GATEWAY="192.168.21.1"
    G_SUBNET_SPLIT4=50
    NETWORK_PLUGIN_EXPLICIT=false
    AUTO_CONFIRM=false
    K8S_NETWORK_PLUGIN="calico"
    CILIUM_KUBE_PROXY_REPLACEMENT=false
    CILIUM_KUBE_PROXY_REPLACEMENT_EXPLICIT=false
    CILIUM_LOAD_BALANCER_ENABLED=false
    CILIUM_LOAD_BALANCER_EXPLICIT=false
    CILIUM_LB_RANGE_EXPLICIT=false
    CILIUM_LOAD_BALANCER_START=""
    CILIUM_LOAD_BALANCER_STOP=""
    CILIUM_L2_ANNOUNCEMENT_INTERFACE="eth1"
    CILIUM_L2_INTERFACE_EXPLICIT=false

    configure_kubernetes_networking_interactive <<'EOF' >/dev/null
2
yes
yes
192.168.29.120-192.168.29.200
eth1
EOF

    [[ $K8S_NETWORK_PLUGIN == "cilium" ]]
    [[ $CILIUM_KUBE_PROXY_REPLACEMENT == "true" ]]
    [[ $CILIUM_LOAD_BALANCER_ENABLED == "true" ]]
    [[ $CILIUM_LOAD_BALANCER_START == "192.168.29.120" ]]
    [[ $CILIUM_LOAD_BALANCER_STOP == "192.168.29.200" ]]
    [[ $CILIUM_L2_ANNOUNCEMENT_INTERFACE == "eth1" ]]
)

test_lb_range_preset_enables_load_balancer() (
    NETWORK_PLUGIN_EXPLICIT=false
    K8S_NETWORK_PLUGIN="calico"
    CILIUM_LOAD_BALANCER_ENABLED=false
    CILIUM_LOAD_BALANCER_EXPLICIT=false
    CILIUM_LB_RANGE_EXPLICIT=false
    parse_arguments --cilium-lb-range 192.168.200.201-192.168.200.220 >/dev/null
    [[ $K8S_NETWORK_PLUGIN == "cilium" ]]
    [[ $CILIUM_LOAD_BALANCER_ENABLED == "true" ]]
    [[ $CILIUM_LOAD_BALANCER_EXPLICIT == "true" ]]
    [[ $CILIUM_LB_RANGE_EXPLICIT == "true" ]]
)

test_auto_confirm_cilium_lb_preset_is_complete() (
    AUTO_CONFIRM=false
    NETWORK_TYPE=""
    NETWORK_TYPE_EXPLICIT=false
    NETWORK_PLUGIN_EXPLICIT=false
    K8S_NETWORK_PLUGIN="calico"
    CILIUM_KUBE_PROXY_REPLACEMENT=false
    CILIUM_KUBE_PROXY_REPLACEMENT_EXPLICIT=false
    CILIUM_LOAD_BALANCER_ENABLED=false
    CILIUM_LOAD_BALANCER_EXPLICIT=false
    CILIUM_LB_RANGE_EXPLICIT=false
    CILIUM_L2_INTERFACE_EXPLICIT=false
    G_NUM_INSTANCES=5
    G_SUBNET_SPLIT4=100

    parse_arguments -y -n nat --cilium-lb-range 192.168.200.201-192.168.200.220 --cilium-lb-interface eth1 >/dev/null
    configure_vm_networking_interactive >/dev/null
    configure_kubernetes_networking_interactive >/dev/null

    [[ $NETWORK_TYPE == nat ]]
    [[ $K8S_NETWORK_PLUGIN == cilium ]]
    [[ $CILIUM_KUBE_PROXY_REPLACEMENT == true ]]
    [[ $CILIUM_LOAD_BALANCER_ENABLED == true ]]
)

test_locked_cluster_reuses_persisted_vm_count() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    mkdir -p "$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant"
    cp "$SETUP_SCRIPT" "$temp_root/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
    cat >"$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant/config.rb" <<'EOF'
$instance_name_prefix = "k8s"
$num_instances = 8
$kube_master_instances = 1
$upm_ctl_instances = 1
$vm_cpus = 6
$vm_memory = 8192
$kube_master_vm_cpus = 4
$kube_master_vm_memory = 4096
$upm_control_plane_vm_cpus = 4
$upm_control_plane_vm_memory = 4096
$vm_network = "nat"
$dns_server = "192.168.21.2"
$network_plugin = "calico"
EOF

    TEST_ROOT="$temp_root" bash <<'EOF'
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
find_existing_libvirt_cluster_vms() { printf '%s\n' 'kubespray_k8s-1'; }
G_NUM_INSTANCES=5
NUM_INSTANCES_EXPLICIT=false
NETWORK_TYPE=""
NETWORK_TYPE_EXPLICIT=false
NETWORK_PLUGIN_EXPLICIT=false
load_existing_kubernetes_network_configuration >/dev/null
[[ $G_NUM_INSTANCES == 8 ]]
[[ $G_VM_CPUS == 6 ]]
[[ $G_VM_MEMORY == 8192 ]]
[[ $NETWORK_TYPE == nat ]]
[[ $K8S_NETWORK_PLUGIN == calico ]]
EOF
)

test_stale_config_does_not_override_safe_defaults() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    mkdir -p "$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant"
    cp "$SETUP_SCRIPT" "$temp_root/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
    cat >"$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant/config.rb" <<'EOF'
$instance_name_prefix = "k8s"
$num_instances = 8
$vm_network = "bridge"
$bridge_host_interface = "ens4f1"
$subnet = "192.168.29"
$netmask = "255.255.240.0"
$gateway = "192.168.21.1"
$dns_server = "192.168.21.2"
$subnet_split4 = 50
$network_plugin = "cilium"
$cilium_kube_proxy_replacement = true
$cilium_load_balancer_enabled = true
EOF

    TEST_ROOT="$temp_root" bash <<'EOF'
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
find_existing_libvirt_cluster_vms() { return 1; }
AUTO_CONFIRM=true
NETWORK_TYPE=""
NETWORK_TYPE_EXPLICIT=false
NETWORK_PLUGIN_EXPLICIT=false
K8S_NETWORK_PLUGIN="calico"
CILIUM_KUBE_PROXY_REPLACEMENT=false
CILIUM_LOAD_BALANCER_ENABLED=false
load_existing_kubernetes_network_configuration >/dev/null
configure_vm_networking_interactive >/dev/null
configure_kubernetes_networking_interactive >/dev/null
[[ $NETWORK_TYPE == nat ]]
[[ $K8S_NETWORK_PLUGIN == calico ]]
[[ $CILIUM_KUBE_PROXY_REPLACEMENT == false ]]
[[ $CILIUM_LOAD_BALANCER_ENABLED == false ]]
EOF
)

test_locked_cluster_rejects_vm_count_change() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    mkdir -p "$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant"
    cp "$SETUP_SCRIPT" "$temp_root/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
    cat >"$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant/config.rb" <<'EOF'
$instance_name_prefix = "k8s"
$num_instances = 8
$kube_master_instances = 1
$upm_ctl_instances = 1
$vm_cpus = 6
$vm_memory = 8192
$kube_master_vm_cpus = 4
$kube_master_vm_memory = 4096
$upm_control_plane_vm_cpus = 4
$upm_control_plane_vm_memory = 4096
$vm_network = "nat"
$dns_server = "192.168.21.2"
$network_plugin = "calico"
EOF

    if TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
find_existing_libvirt_cluster_vms() { printf '%s\n' 'kubespray_k8s-1'; }
G_NUM_INSTANCES=5
NUM_INSTANCES_EXPLICIT=true
load_existing_kubernetes_network_configuration
EOF
    then
        return 1
    fi
)

test_active_bridge_interface_is_detected() (
    ip() {
        case "$*" in
        "link show br0") printf '%s\n' '3: br0: <BROADCAST,MULTICAST,UP> state UP' ;;
        "-o link show master br0") printf '%s\n' '4: ens4f1: <BROADCAST,MULTICAST,UP> master br0 state UP' ;;
        "-o link show ens4f1") printf '%s\n' '4: ens4f1: <BROADCAST,MULTICAST,UP> master br0 state UP' ;;
        *) return 1 ;;
        esac
    }
    nmcli() {
        case "$*" in
        "-t -f NAME,TYPE,DEVICE connection show --active") printf '%s\n' 'br0:bridge:br0' 'bridge-slave-ens4f1:802-3-ethernet:ens4f1' ;;
        "connection show bridge-slave-ens4f1" | "connection show br0") return 0 ;;
        "-g connection.interface-name connection show bridge-slave-ens4f1") printf '%s\n' ens4f1 ;;
        "-g connection.master connection show bridge-slave-ens4f1") printf '%s\n' br0 ;;
        "-g connection.slave-type connection show bridge-slave-ens4f1") printf '%s\n' bridge ;;
        "-g connection.type connection show br0") printf '%s\n' bridge ;;
        "-g connection.interface-name connection show br0") printf '%s\n' br0 ;;
        "-g connection.uuid connection show br0") printf '%s\n' bridge-uuid ;;
        "-g ipv4.method connection show br0" | "-g ipv6.method connection show br0") printf '%s\n' disabled ;;
        *) return 1 ;;
        esac
    }

    [[ $(detect_active_bridge_host_interface) == "ens4f1" ]]
    bridge_interface_matches_active_configuration "ens4f1"
)

test_bridge_interface_drift_is_rejected() (
    ip() {
        case "$*" in
        "link show br0") printf '%s\n' '3: br0: <BROADCAST,MULTICAST,UP> state UP' ;;
        "-o link show master br0") printf '%s\n' '4: ens4f1: <BROADCAST,MULTICAST,UP> master br0 state UP' ;;
        "-o link show ens4f1") printf '%s\n' '4: ens4f1: <BROADCAST,MULTICAST,UP> master br0 state UP' ;;
        *) return 1 ;;
        esac
    }
    nmcli() {
        case "$*" in
        "-t -f NAME,TYPE,DEVICE connection show --active") printf '%s\n' 'br0:bridge:br0' 'bridge-slave-ens4f1:802-3-ethernet:ens4f1' ;;
        "connection show bridge-slave-ens4f1" | "connection show br0") return 0 ;;
        "-g connection.interface-name connection show bridge-slave-ens4f1") printf '%s\n' ens4f1 ;;
        "-g connection.master connection show bridge-slave-ens4f1") printf '%s\n' br0 ;;
        "-g connection.slave-type connection show bridge-slave-ens4f1") printf '%s\n' bridge ;;
        "-g connection.type connection show br0") printf '%s\n' bridge ;;
        "-g connection.interface-name connection show br0") printf '%s\n' br0 ;;
        "-g connection.uuid connection show br0") printf '%s\n' bridge-uuid ;;
        "-g ipv4.method connection show br0" | "-g ipv6.method connection show br0") printf '%s\n' disabled ;;
        *) return 1 ;;
        esac
    }

    ! bridge_interface_matches_active_configuration "ens5f0"
)

test_bridge_networkmanager_profile_drift_is_rejected() (
    ip() {
        case "$*" in
        "link show br0") printf '%s\n' '3: br0: <BROADCAST,MULTICAST,UP> state UP' ;;
        "-o link show master br0") printf '%s\n' '4: ens4f1: <BROADCAST,MULTICAST,UP> master br0 state UP' ;;
        "-o link show ens4f1") printf '%s\n' '4: ens4f1: <BROADCAST,MULTICAST,UP> master br0 state UP' ;;
        *) return 1 ;;
        esac
    }
    nmcli() {
        case "$*" in
        "-t -f NAME,TYPE,DEVICE connection show --active") printf '%s\n' 'br0:bridge:br0' 'bridge-slave-ens4f1:802-3-ethernet:ens4f1' ;;
        "connection show bridge-slave-ens4f1" | "connection show br0") return 0 ;;
        "-g connection.interface-name connection show bridge-slave-ens4f1") printf '%s\n' ens4f1 ;;
        "-g connection.master connection show bridge-slave-ens4f1") printf '%s\n' wrong-bridge ;;
        "-g connection.slave-type connection show bridge-slave-ens4f1") printf '%s\n' bridge ;;
        "-g connection.type connection show br0") printf '%s\n' bridge ;;
        "-g connection.interface-name connection show br0") printf '%s\n' br0 ;;
        "-g connection.uuid connection show br0") printf '%s\n' bridge-uuid ;;
        "-g ipv4.method connection show br0" | "-g ipv6.method connection show br0") printf '%s\n' disabled ;;
        *) return 1 ;;
        esac
    }

    ! bridge_interface_matches_active_configuration "ens4f1"
)

test_other_bridge_profiles_do_not_affect_br0_detection() (
    ip() {
        case "$*" in
        "link show br0") printf '%s\n' '3: br0: <BROADCAST,MULTICAST,UP> state UP' ;;
        "-o link show master br0") printf '%s\n' '4: ens4f1: <BROADCAST,MULTICAST,UP> master br0 state UP' ;;
        *) return 1 ;;
        esac
    }
    nmcli() {
        case "$*" in
        "connection show bridge-slave-ens4f1" | "connection show br0") return 0 ;;
        "-g connection.interface-name connection show bridge-slave-ens4f1") printf '%s\n' ens4f1 ;;
        "-g connection.master connection show bridge-slave-ens4f1") printf '%s\n' br0 ;;
        "-g connection.slave-type connection show bridge-slave-ens4f1") printf '%s\n' bridge ;;
        "-g connection.type connection show br0") printf '%s\n' bridge ;;
        "-g connection.interface-name connection show br0") printf '%s\n' br0 ;;
        "-g connection.uuid connection show br0") printf '%s\n' bridge-uuid ;;
        "-g ipv4.method connection show br0" | "-g ipv6.method connection show br0") printf '%s\n' disabled ;;
        "connection show bridge-slave-ens5f0") return 0 ;;
        *) return 1 ;;
        esac
    }

    [[ $(detect_active_bridge_host_interface) == "ens4f1" ]]
)

test_non_tty_guided_input_fails_clearly() (
    if (
        ALLOW_NON_TTY_INPUT=false
        NETWORK_TYPE=""
        AUTO_CONFIRM=false
        configure_vm_networking_interactive </dev/null
    ) >/dev/null 2>&1; then
        return 1
    fi
)

test_bridge_cidr_allocation_validation() (
    G_NUM_INSTANCES=8
    validate_bridge_vm_allocation "192.168.29.50" "255.255.240.0"
    ! validate_bridge_vm_allocation "192.168.1.120" "255.255.255.128" >/dev/null 2>&1

    G_NUM_INSTANCES=3
    ! validate_bridge_vm_allocation "192.168.1.1" "255.255.255.252" >/dev/null 2>&1
)

test_bridge_gateway_validation() (
    G_NUM_INSTANCES=8
    validate_bridge_gateway "192.168.21.1" "192.168.29.50" "255.255.240.0"
    ! validate_bridge_gateway "192.168.40.1" "192.168.29.50" "255.255.240.0" >/dev/null 2>&1
    ! validate_bridge_gateway "192.168.29.55" "192.168.29.50" "255.255.240.0" >/dev/null 2>&1
)

test_ip_with_leading_zero_is_rejected_cleanly() (
    ! validate_ip_address "192.168.008.1" 2>/dev/null
)

test_invalid_vm_count_is_rejected_cleanly() (
    local err_file
    err_file=$(mktemp)
    trap 'rm -f "$err_file"' EXIT
    if bash <<EOF >/dev/null 2>"$err_file"
set -e
source "$SETUP_SCRIPT"
trap - EXIT INT TERM
parse_arguments -c 3x
EOF
    then
        return 1
    fi
    ! grep -Eq 'value too great for base|syntax error' "$err_file"
)

test_invalid_bridge_connection_profile_is_rejected() (
    nmcli() {
        case "$*" in
        "connection show br0") return 0 ;;
        "-g connection.type connection show br0") printf '%s\n' ethernet ;;
        "-g connection.interface-name connection show br0") printf '%s\n' br0 ;;
        "-g ipv4.method connection show br0" | "-g ipv6.method connection show br0") printf '%s\n' disabled ;;
        *) return 1 ;;
        esac
    }

    ! networkmanager_bridge_connection_matches
)

test_cilium_lb_rejects_service_and_pod_cidrs() (
    NETWORK_TYPE="bridge"
    G_NUM_INSTANCES=3
    G_NETMASK="255.255.192.0"
    G_SUBNET_SPLIT4=100
    CILIUM_LOAD_BALANCER_ENABLED=true
    CILIUM_L2_ANNOUNCEMENT_INTERFACE="eth1"

    G_SUBNET="10.233.0"
    G_GATEWAY="10.233.0.1"
    CILIUM_LOAD_BALANCER_START="10.233.1.10"
    CILIUM_LOAD_BALANCER_STOP="10.233.1.20"
    ! validate_cilium_load_balancer_configuration >/dev/null 2>&1

    G_SUBNET="10.233.64"
    G_GATEWAY="10.233.64.1"
    CILIUM_LOAD_BALANCER_START="10.233.65.10"
    CILIUM_LOAD_BALANCER_STOP="10.233.65.20"
    ! validate_cilium_load_balancer_configuration >/dev/null 2>&1
)

test_eight_node_resource_plan_is_validated() (
    EXISTING_CLUSTER_CONFIGURATION_LOCKED=false
    G_NUM_INSTANCES=8
    G_KUBE_MASTER_INSTANCES=1
    G_UPM_CTL_INSTANCES=1
    G_VM_CPUS=6
    G_VM_MEMORY=8192
    G_KUBE_MASTER_VM_CPUS=4
    G_KUBE_MASTER_VM_MEMORY=4096
    G_UPM_CONTROL_PLANE_VM_CPUS=4
    G_UPM_CONTROL_PLANE_VM_MEMORY=4096
    SYS_CPU_CORES=24
    SYS_MEMORY_MB=106228

    validate_cluster_resource_capacity >/dev/null
    [[ $PLANNED_TOTAL_CPUS == 44 ]]
    [[ $PLANNED_TOTAL_MEMORY_MB == 57344 ]]
)

test_resource_plan_rejects_insufficient_memory() (
    error_exit() { return 1; }
    EXISTING_CLUSTER_CONFIGURATION_LOCKED=false
    G_NUM_INSTANCES=5
    SYS_CPU_CORES=24
    SYS_MEMORY_MB=32768
    ! validate_cluster_resource_capacity >/dev/null 2>&1
)

test_resource_plan_rejects_excessive_cpu() (
    error_exit() { return 1; }
    EXISTING_CLUSTER_CONFIGURATION_LOCKED=false
    G_NUM_INSTANCES=20
    SYS_CPU_CORES=12
    SYS_MEMORY_MB=524288
    ! validate_cluster_resource_capacity >/dev/null 2>&1
)

test_resource_templates_are_consistent() (
    local template
    for template in \
        "$TEST_DIR/../vagrant-config/nat_network-config.rb" \
        "$TEST_DIR/../vagrant-config/bridge_network-config.rb"; do
        grep -Eq '^\$vm_cpus = 6([[:space:]]|$)' "$template"
        grep -Eq '^\$vm_memory = 8192([[:space:]]|$)' "$template"
        grep -Eq '^\$upm_control_plane_vm_memory = 4096([[:space:]]|$)' "$template"
    done
)

test_generated_resource_profile_round_trip() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion_templates="$temp_root/vagrant_setup_scripts/vagrant-config"
    mkdir -p "$companion_templates"
    cp "$SETUP_SCRIPT" "$temp_root/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
    cp "$TEST_DIR/../vagrant-config/nat_network-config.rb" "$companion_templates/"

    TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
NETWORK_TYPE="nat"
DNS_SERVER="192.168.21.2"
HTTP_PROXY=""
HTTPS_PROXY=""
G_NUM_INSTANCES=8
G_VM_CPUS=6
G_VM_MEMORY=8192
configure_vagrant_config
extract_vagrant_config_variables
[[ $G_NUM_INSTANCES == 8 ]]
[[ $G_VM_CPUS == 6 ]]
[[ $G_VM_MEMORY == 8192 ]]
EOF
)

test_vagrant_config_refuses_symlink_directory_without_outside_write() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    local outside="$temp_root/outside"
    mkdir -p "$companion/vagrant-config" "$companion/kubespray-upm" "$outside"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    cp "$TEST_DIR/../vagrant-config/nat_network-config.rb" "$companion/vagrant-config/"
    printf '%s\n' 'must survive' >"$outside/config.rb"
    ln -s "$outside" "$companion/kubespray-upm/vagrant"

    if TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
NETWORK_TYPE="nat"
DNS_SERVER="192.168.21.2"
HTTP_PROXY=""
HTTPS_PROXY=""
configure_vagrant_config
EOF
    then
        return 1
    fi
    [[ $(<"$outside/config.rb") == "must survive" ]]
)

test_vagrant_config_refuses_symlink_companion_template() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    mkdir -p "$companion/vagrant-config" "$companion/kubespray-upm"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    ln -s "$TEST_DIR/../vagrant-config/nat_network-config.rb" "$companion/vagrant-config/nat_network-config.rb"

    if TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
NETWORK_TYPE="nat"
DNS_SERVER="192.168.21.2"
HTTP_PROXY=""
HTTPS_PROXY=""
configure_vagrant_config
EOF
    then
        return 1
    fi
    [[ ! -e $companion/kubespray-upm/vagrant/config.rb ]]
)

test_vagrant_config_refuses_symlink_target_without_outside_write() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    local checkout_config="$companion/kubespray-upm/vagrant"
    local outside="$temp_root/outside-config.rb"
    mkdir -p "$companion/vagrant-config" "$checkout_config"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    cp "$TEST_DIR/../vagrant-config/nat_network-config.rb" "$companion/vagrant-config/"
    printf '%s\n' 'must survive' >"$outside"
    ln -s "$outside" "$checkout_config/config.rb"

    if TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
NETWORK_TYPE="nat"
DNS_SERVER="192.168.21.2"
HTTP_PROXY=""
HTTPS_PROXY=""
configure_vagrant_config
EOF
    then
        return 1
    fi
    [[ $(<"$outside") == "must survive" ]]
    [[ -L $checkout_config/config.rb ]]
)

test_vagrant_config_refuses_symlink_temporary_target_without_outside_write() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    local checkout_config="$companion/kubespray-upm/vagrant"
    local outside="$temp_root/outside-temp"
    mkdir -p "$companion/vagrant-config" "$checkout_config"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    cp "$TEST_DIR/../vagrant-config/nat_network-config.rb" "$companion/vagrant-config/"
    printf '%s\n' 'must survive' >"$outside"
    ln -s "$outside" "$checkout_config/config.rb.tmp"

    if TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
NETWORK_TYPE="nat"
DNS_SERVER="192.168.21.2"
HTTP_PROXY=""
HTTPS_PROXY=""
configure_vagrant_config
EOF
    then
        return 1
    fi
    [[ $(<"$outside") == "must survive" ]]
    [[ -L $checkout_config/config.rb.tmp ]]
)

test_project_setup_installs_companion_deployment_assets() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    local checkout="$companion/kubespray-upm"
    mkdir -p "$checkout/vagrant_setup_scripts"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    printf '%s\n' 'packaged Vagrantfile' >"$companion/Vagrantfile"
    printf '%s\n' 'packaged upm setup' >"$companion/upm_setup.sh"
    printf '%s\n' 'remote Vagrantfile' >"$checkout/vagrant_setup_scripts/Vagrantfile"
    printf '%s\n' 'remote upm setup' >"$checkout/vagrant_setup_scripts/upm_setup.sh"

    TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
git() { return 0; }
pyenv() { return 0; }
setup_virtual_environment() { return 0; }
configure_vagrant_config() { return 0; }
setup_kubespray_project
cmp "$SCRIPT_DIR/Vagrantfile" "$KUBESPRAY_DIR/Vagrantfile"
cmp "$SCRIPT_DIR/upm_setup.sh" "$KUBESPRAY_DIR/vagrant_setup_scripts/upm_setup.sh"
EOF
)

test_project_setup_fails_closed_on_asset_content_readback_mismatch() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    local checkout="$companion/kubespray-upm"
    mkdir -p "$checkout/vagrant_setup_scripts"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    printf '%s\n' 'packaged Vagrantfile' >"$companion/Vagrantfile"
    printf '%s\n' 'packaged upm setup' >"$companion/upm_setup.sh"

    if TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
git() { return 0; }
pyenv() { return 0; }
setup_virtual_environment() { return 0; }
configure_vagrant_config() { return 0; }
cp() {
    command cp "$@"
    if [[ ${2:-} == "$VAGRANTFILE_PATH" ]]; then
        printf '%s\n' 'corrupted after copy' >"$VAGRANTFILE_PATH"
    fi
    return 0
}
setup_kubespray_project
EOF
    then
        return 1
    fi
)

test_project_setup_fails_closed_on_asset_mode_readback_mismatch() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    local checkout="$companion/kubespray-upm"
    mkdir -p "$checkout/vagrant_setup_scripts"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    printf '%s\n' 'packaged Vagrantfile' >"$companion/Vagrantfile"
    printf '%s\n' 'packaged upm setup' >"$companion/upm_setup.sh"

    if TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
git() { return 0; }
pyenv() { return 0; }
setup_virtual_environment() { return 0; }
configure_vagrant_config() { return 0; }
chmod() { return 0; }
setup_kubespray_project
EOF
    then
        return 1
    fi
)

test_project_setup_refuses_symlink_checkout_without_outside_write() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    local outside="$temp_root/outside-checkout"
    mkdir -p "$companion" "$outside/vagrant_setup_scripts"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    printf '%s\n' 'packaged Vagrantfile' >"$companion/Vagrantfile"
    printf '%s\n' 'packaged upm setup' >"$companion/upm_setup.sh"
    printf '%s\n' 'must survive Vagrantfile' >"$outside/Vagrantfile"
    printf '%s\n' 'must survive upm setup' >"$outside/vagrant_setup_scripts/upm_setup.sh"
    ln -s "$outside" "$companion/kubespray-upm"

    if TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
git() { return 0; }
pyenv() { return 0; }
setup_virtual_environment() { return 0; }
configure_vagrant_config() { return 0; }
setup_kubespray_project
EOF
    then
        return 1
    fi
    [[ $(<"$outside/Vagrantfile") == "must survive Vagrantfile" ]]
    [[ $(<"$outside/vagrant_setup_scripts/upm_setup.sh") == "must survive upm setup" ]]
)

test_project_setup_revalidates_first_clone_workspace() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    local companion="$temp_root/vagrant_setup_scripts"
    local outside="$temp_root/outside-checkout"
    mkdir -p "$companion" "$outside/vagrant_setup_scripts"
    cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
    printf '%s\n' 'packaged Vagrantfile' >"$companion/Vagrantfile"
    printf '%s\n' 'packaged upm setup' >"$companion/upm_setup.sh"
    printf '%s\n' 'must survive Vagrantfile' >"$outside/Vagrantfile"
    printf '%s\n' 'must survive upm setup' >"$outside/vagrant_setup_scripts/upm_setup.sh"

    if TEST_ROOT="$temp_root" OUTSIDE="$outside" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
git() {
    if [[ ${1:-} == clone ]]; then
        ln -s "$OUTSIDE" "$KUBESPRAY_DIR"
    fi
    return 0
}
pyenv() { return 0; }
setup_virtual_environment() { return 0; }
configure_vagrant_config() { return 0; }
setup_kubespray_project
EOF
    then
        return 1
    fi
    [[ $(<"$outside/Vagrantfile") == "must survive Vagrantfile" ]]
    [[ $(<"$outside/vagrant_setup_scripts/upm_setup.sh") == "must survive upm setup" ]]
)

test_project_setup_refuses_non_regular_deployment_targets() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'chmod -R u+rwx "$temp_root" 2>/dev/null || true; rm -rf "$temp_root"' EXIT
    local scenario
    for scenario in Vagrantfile upm_setup; do
        local root="$temp_root/$scenario"
        local companion="$root/vagrant_setup_scripts"
        local checkout="$companion/kubespray-upm"
        mkdir -p "$checkout/vagrant_setup_scripts"
        cp "$SETUP_SCRIPT" "$companion/libvirt_kubespray_setup.sh"
        printf '%s\n' 'packaged Vagrantfile' >"$companion/Vagrantfile"
        printf '%s\n' 'packaged upm setup' >"$companion/upm_setup.sh"
        if [[ $scenario == Vagrantfile ]]; then
            mkdir "$checkout/Vagrantfile"
        else
            mkdir "$checkout/vagrant_setup_scripts/upm_setup.sh"
        fi

        if TEST_ROOT="$root" bash <<'EOF' >/dev/null 2>&1
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
git() { return 0; }
pyenv() { return 0; }
setup_virtual_environment() { return 0; }
configure_vagrant_config() { return 0; }
setup_kubespray_project
EOF
        then
            return 1
        fi
    done
)

test_existing_cluster_resource_config_is_preserved() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    mkdir -p "$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant"
    cp "$SETUP_SCRIPT" "$temp_root/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
    cat >"$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant/config.rb" <<'EOF'
$num_instances = 8
$vm_cpus = 5
$vm_memory = 6144
EOF

    TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
EXISTING_CLUSTER_CONFIGURATION_LOCKED=true
before=$(sha256sum "$VAGRANT_CONF_FILE")
configure_vagrant_config
after=$(sha256sum "$VAGRANT_CONF_FILE")
[[ $before == "$after" ]]
EOF
)

test_legacy_bridge_host_interface_is_persisted() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    mkdir -p "$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant"
    cp "$SETUP_SCRIPT" "$temp_root/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
    cat >"$temp_root/vagrant_setup_scripts/kubespray-upm/vagrant/config.rb" <<'EOF'
$instance_name_prefix = "k8s"
$num_instances = 5
$kube_master_instances = 1
$upm_ctl_instances = 1
$vm_cpus = 6
$vm_memory = 8192
$kube_master_vm_cpus = 4
$kube_master_vm_memory = 4096
$upm_control_plane_vm_cpus = 4
$upm_control_plane_vm_memory = 4096
$vm_network = "bridge"
$subnet = "192.168.29"
$netmask = "255.255.240.0"
$gateway = "192.168.21.1"
$dns_server = "192.168.21.2"
$subnet_split4 = 50
$network_plugin = "calico"
EOF

    TEST_ROOT="$temp_root" bash <<'EOF' >/dev/null
set -euo pipefail
source "$TEST_ROOT/vagrant_setup_scripts/libvirt_kubespray_setup.sh"
trap - EXIT INT TERM
find_existing_libvirt_cluster_vms() { printf '%s\n' 'kubespray_k8s-1'; }
detect_active_bridge_host_interface() { printf '%s\n' 'ens4f1'; }
bridge_interface_matches_active_configuration() { [[ $1 == ens4f1 ]]; }
load_existing_kubernetes_network_configuration
load_existing_kubernetes_network_configuration
[[ $(grep -Fc '$bridge_host_interface = "ens4f1"' "$VAGRANT_CONF_FILE") -eq 1 ]]
EOF
)

test_vagrant_plugin_install_retries_transient_failure() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    printf '0\n' >"$temp_root/install-attempts"

    safe_sudo() { return 0; }
    is_rhel_system() { return 0; }
    install_packages() { return 0; }
    sleep() { printf '%s\n' "$1" >>"$temp_root/sleeps"; }
    vagrant() {
        case "$*" in
        "plugin list")
            return 0
            ;;
        "plugin install vagrant-libvirt")
            local attempts
            attempts=$(<"$temp_root/install-attempts")
            attempts=$((attempts + 1))
            printf '%s\n' "$attempts" >"$temp_root/install-attempts"
            ((attempts >= 2))
            ;;
        *)
            return 1
            ;;
        esac
    }

    install_vagrant_libvirt_plugin >/dev/null 2>&1
    [[ $(<"$temp_root/install-attempts") == 2 ]]
    [[ $(<"$temp_root/sleeps") == 5 ]]
)

test_vagrant_plugin_install_stops_after_retry_limit() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    printf '0\n' >"$temp_root/install-attempts"

    safe_sudo() { return 0; }
    is_rhel_system() { return 0; }
    install_packages() { return 0; }
    sleep() { printf '%s\n' "$1" >>"$temp_root/sleeps"; }
    error_exit() { exit 1; }
    vagrant() {
        case "$*" in
        "plugin list")
            return 0
            ;;
        "plugin install vagrant-libvirt")
            local attempts
            attempts=$(<"$temp_root/install-attempts")
            printf '%s\n' "$((attempts + 1))" >"$temp_root/install-attempts"
            return 1
            ;;
        *)
            return 1
            ;;
        esac
    }

    if (install_vagrant_libvirt_plugin) >/dev/null 2>&1; then
        return 1
    fi
    [[ $(<"$temp_root/install-attempts") == 3 ]]
    [[ $(paste -sd, "$temp_root/sleeps") == 5,10 ]]
)

test_pyenv_install_retries_masked_transient_raw_failure() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    mkdir -p "$temp_root/bin" "$temp_root/home"
    printf '0\n' >"$temp_root/raw-attempts"

    cat >"$temp_root/bin/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

output_file=""
url=""
while (($# > 0)); do
    case "$1" in
    -o)
        output_file="$2"
        shift 2
        ;;
    http://* | https://*)
        url="$1"
        shift
        ;;
    *)
        shift
        ;;
    esac
done

case "$url" in
https://pyenv.run)
    cat >"$output_file" <<'INSTALLER'
#!/usr/bin/env bash
set -e
curl -fsSL https://raw.githubusercontent.com/pyenv/pyenv-installer/master/bin/pyenv-installer | bash
INSTALLER
    ;;
https://raw.githubusercontent.com/*)
    attempts=$(<"$PYENV_TEST_STATE")
    attempts=$((attempts + 1))
    printf '%s\n' "$attempts" >"$PYENV_TEST_STATE"
    if ((attempts == 1)); then
        printf '%s\n' 'mkdir -p "$HOME/.pyenv"'
        printf '%s\n' 'touch "$HOME/.pyenv/partial"'
        printf '%s\n' 'curl: (56) Recv failure: Connection reset by peer' >&2
        exit 56
    fi
    if [[ -e $HOME/.pyenv/partial ]]; then
        printf '%s\n' 'partial pyenv installation was not cleaned' >&2
        exit 99
    fi
    cat <<'SUCCESS'
mkdir -p "$HOME/.pyenv/bin"
mkdir -p "$HOME/.pyenv/plugins/pyenv-update/bin"
mkdir -p "$HOME/.pyenv/plugins/pyenv-virtualenv/bin"
touch "$HOME/.pyenv/bin/pyenv"
touch "$HOME/.pyenv/plugins/pyenv-update/bin/pyenv-update"
touch "$HOME/.pyenv/plugins/pyenv-virtualenv/bin/pyenv-virtualenv"
chmod +x "$HOME/.pyenv/bin/pyenv"
chmod +x "$HOME/.pyenv/plugins/pyenv-update/bin/pyenv-update"
chmod +x "$HOME/.pyenv/plugins/pyenv-virtualenv/bin/pyenv-virtualenv"
SUCCESS
    ;;
*)
    printf 'unexpected curl URL: %s\n' "$url" >&2
    exit 2
    ;;
esac
EOF
    chmod +x "$temp_root/bin/curl"

    export HOME="$temp_root/home"
    export PATH="$temp_root/bin:$PATH"
    export PYENV_TEST_STATE="$temp_root/raw-attempts"
    HTTP_PROXY=""
    HTTPS_PROXY=""
    LOG_FILE="$temp_root/setup.log"
    install_packages() { return 0; }
    setup_pyenv_environment() { return 0; }
    sleep() { printf '%s\n' "$1" >>"$temp_root/sleeps"; }

    install_pyenv >/dev/null 2>&1
    [[ $(<"$temp_root/raw-attempts") == 2 ]]
    [[ $(<"$temp_root/sleeps") == 5 ]]
    [[ -x $HOME/.pyenv/bin/pyenv ]]
    [[ -x $HOME/.pyenv/plugins/pyenv-update/bin/pyenv-update ]]
    [[ -x $HOME/.pyenv/plugins/pyenv-virtualenv/bin/pyenv-virtualenv ]]
    [[ ! -e $HOME/.pyenv/partial ]]
)

test_pyenv_install_stops_after_retry_limit() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    mkdir -p "$temp_root/bin" "$temp_root/home"
    printf '0\n' >"$temp_root/raw-attempts"

    cat >"$temp_root/bin/curl" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail

output_file=""
url=""
while (($# > 0)); do
    case "$1" in
    -o)
        output_file="$2"
        shift 2
        ;;
    http://* | https://*)
        url="$1"
        shift
        ;;
    *)
        shift
        ;;
    esac
done

case "$url" in
https://pyenv.run)
    cat >"$output_file" <<'INSTALLER'
#!/usr/bin/env bash
set -e
curl -fsSL https://raw.githubusercontent.com/pyenv/pyenv-installer/master/bin/pyenv-installer | bash
INSTALLER
    ;;
https://raw.githubusercontent.com/*)
    attempts=$(<"$PYENV_TEST_STATE")
    printf '%s\n' "$((attempts + 1))" >"$PYENV_TEST_STATE"
    printf '%s\n' 'curl: (28) Operation timed out with 0 bytes received' >&2
    exit 28
    ;;
*)
    printf 'unexpected curl URL: %s\n' "$url" >&2
    exit 2
    ;;
esac
EOF
    chmod +x "$temp_root/bin/curl"

    export HOME="$temp_root/home"
    export PATH="$temp_root/bin:$PATH"
    export PYENV_TEST_STATE="$temp_root/raw-attempts"
    HTTP_PROXY=""
    HTTPS_PROXY=""
    LOG_FILE="$temp_root/setup.log"
    install_packages() { return 0; }
    setup_pyenv_environment() { return 0; }
    sleep() { printf '%s\n' "$1" >>"$temp_root/sleeps"; }
    error_exit() { exit 1; }

    if (install_pyenv) >/dev/null 2>&1; then
        return 1
    fi
    [[ $(<"$temp_root/raw-attempts") == 3 ]]
    [[ $(paste -sd, "$temp_root/sleeps") == 5,10 ]]
    [[ ! -e $HOME/.pyenv ]]
)

test_python_environment_retries_pyenv_update_transient_failure() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    printf '0\n' >"$temp_root/update-attempts"
    printf '0\n' >"$temp_root/install-attempts"

    command_exists() { [[ $1 == pyenv ]]; }
    setup_pyenv_environment() { return 0; }
    sleep() { printf '%s\n' "$1" >>"$temp_root/sleeps"; }
    pyenv() {
        case "$*" in
        "versions --bare")
            return 0
            ;;
        "update")
            local attempts
            attempts=$(<"$temp_root/update-attempts")
            attempts=$((attempts + 1))
            printf '%s\n' "$attempts" >"$temp_root/update-attempts"
            ((attempts >= 2))
            ;;
        "install $PYTHON_VERSION")
            local attempts
            attempts=$(<"$temp_root/install-attempts")
            printf '%s\n' "$((attempts + 1))" >"$temp_root/install-attempts"
            return 0
            ;;
        *)
            return 2
            ;;
        esac
    }

    setup_python_environment >/dev/null 2>&1
    [[ $(<"$temp_root/update-attempts") == 2 ]]
    [[ $(<"$temp_root/install-attempts") == 1 ]]
    [[ $(<"$temp_root/sleeps") == 5 ]]
)

test_python_environment_stops_after_pyenv_update_retry_limit() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    printf '0\n' >"$temp_root/update-attempts"
    printf '0\n' >"$temp_root/install-attempts"

    command_exists() { [[ $1 == pyenv ]]; }
    setup_pyenv_environment() { return 0; }
    sleep() { printf '%s\n' "$1" >>"$temp_root/sleeps"; }
    error_exit() { exit 1; }
    pyenv() {
        case "$*" in
        "versions --bare")
            return 0
            ;;
        "update")
            local attempts
            attempts=$(<"$temp_root/update-attempts")
            printf '%s\n' "$((attempts + 1))" >"$temp_root/update-attempts"
            return 1
            ;;
        "install $PYTHON_VERSION")
            local attempts
            attempts=$(<"$temp_root/install-attempts")
            printf '%s\n' "$((attempts + 1))" >"$temp_root/install-attempts"
            return 0
            ;;
        *)
            return 2
            ;;
        esac
    }

    if (setup_python_environment) >/dev/null 2>&1; then
        return 1
    fi
    [[ $(<"$temp_root/update-attempts") == 3 ]]
    [[ $(paste -sd, "$temp_root/sleeps") == 5,10 ]]
    [[ $(<"$temp_root/install-attempts") == 0 ]]
)

test_python_environment_retries_transient_python_install_failure() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    printf '0\n' >"$temp_root/update-attempts"
    printf '0\n' >"$temp_root/install-attempts"

    command_exists() { [[ $1 == pyenv ]]; }
    setup_pyenv_environment() { return 0; }
    sleep() { printf '%s\n' "$1" >>"$temp_root/sleeps"; }
    pyenv() {
        case "$*" in
        "versions --bare")
            return 0
            ;;
        "update")
            local attempts
            attempts=$(<"$temp_root/update-attempts")
            printf '%s\n' "$((attempts + 1))" >"$temp_root/update-attempts"
            return 0
            ;;
        "install $PYTHON_VERSION")
            local attempts
            attempts=$(<"$temp_root/install-attempts")
            attempts=$((attempts + 1))
            printf '%s\n' "$attempts" >"$temp_root/install-attempts"
            ((attempts >= 2))
            ;;
        *)
            return 2
            ;;
        esac
    }

    setup_python_environment >/dev/null 2>&1
    [[ $(<"$temp_root/update-attempts") == 1 ]]
    [[ $(<"$temp_root/install-attempts") == 2 ]]
    [[ $(<"$temp_root/sleeps") == 5 ]]
)

test_python_environment_stops_after_python_install_retry_limit() (
    local temp_root
    temp_root=$(mktemp -d)
    trap 'rm -rf "$temp_root"' EXIT
    printf '0\n' >"$temp_root/update-attempts"
    printf '0\n' >"$temp_root/install-attempts"

    command_exists() { [[ $1 == pyenv ]]; }
    setup_pyenv_environment() { return 0; }
    sleep() { printf '%s\n' "$1" >>"$temp_root/sleeps"; }
    error_exit() { exit 1; }
    pyenv() {
        case "$*" in
        "versions --bare")
            return 0
            ;;
        "update")
            local attempts
            attempts=$(<"$temp_root/update-attempts")
            printf '%s\n' "$((attempts + 1))" >"$temp_root/update-attempts"
            return 0
            ;;
        "install $PYTHON_VERSION")
            local attempts
            attempts=$(<"$temp_root/install-attempts")
            printf '%s\n' "$((attempts + 1))" >"$temp_root/install-attempts"
            return 1
            ;;
        *)
            return 2
            ;;
        esac
    }

    if (setup_python_environment) >/dev/null 2>&1; then
        return 1
    fi
    [[ $(<"$temp_root/update-attempts") == 1 ]]
    [[ $(<"$temp_root/install-attempts") == 3 ]]
    [[ $(paste -sd, "$temp_root/sleeps") == 5,10 ]]
)

test_upm_managed_storage_preflight() (
    local expectation="$1"
    local work_dir
    work_dir=$(mktemp -d)
    trap 'rm -rf "$work_dir"' EXIT
    mkdir -p "$work_dir/vagrant" "$work_dir/vagrant_setup_scripts"
    cp "${TEST_DIR}/../upm_setup.sh" "$work_dir/vagrant_setup_scripts/"
    cat >"$work_dir/vagrant/config.rb" <<'RUBY'
$num_instances = 5
$kube_master_instances = 2
$etcd_instances = 3
$upm_ctl_instances = 1
$instance_name_prefix = "k8s"
$kube_node_instances_create_vg = true
RUBY

    if bash -s -- "$work_dir" "$expectation" >"$work_dir/output" 2>&1 <<'SHELL'
source "$1/vagrant_setup_scripts/upm_setup.sh"
trap - EXIT INT TERM
export EXPECTATION="$2"
kubectl() {
    if [[ $EXPECTATION == stale_label ]]; then printf '%s\n' 'node/k8s-3'; fi
}
vagrant() {
    printf '%s\n' "$*" >>"$SCRIPT_DIR/../checks"
    if [[ $EXPECTATION != skipped_check ]]; then printf 'INFO: Verified VG local_vg_dev\n'; fi
}
extract_vagrant_config_variables
check_openebs_storage
SHELL
    then
        [[ $expectation == pass ]] || return 1
        diff - "$work_dir/checks" <<'CHECKS'
provision k8s-4 --provision-with upm-storage-check
provision k8s-5 --provision-with upm-storage-check
CHECKS
    else
        case "$expectation" in
            stale_label)
                grep -Fq 'Unexpected OpenEBS storage label on node/k8s-3' "$work_dir/output" &&
                    [[ ! -e "$work_dir/checks" ]]
                ;;
            skipped_check)
                grep -Fq 'Storage check did not run on k8s-4' "$work_dir/output"
                ;;
            *) cat "$work_dir/output" >&2; return 1 ;;
        esac
    fi
)

run_test "Rocky libvirt dependencies use valid distribution package names" test_rocky_libvirt_packages_use_distribution_package_names
run_test "bootstrap refuses a root operator before sudo use" test_sudo_preflight_rejects_root_operator
run_test "bootstrap explains passworded sudo needs a controlling TTY" test_sudo_preflight_fails_clearly_without_tty
run_test "bootstrap validates sudo credentials through the controlling TTY" test_sudo_preflight_uses_tty_credential_validation
run_test "bootstrap checks sudo before privileged system checks" test_main_runs_sudo_preflight_before_privileged_system_checks
run_test "Vagrant Ansible provisioner uses the upmctl-bound executable" test_vagrant_ansible_provisioner_uses_upmctl_bound_executable
run_test "recommended existing-VM recovery skips destructive storage reprovision" test_existing_vm_recommended_resume_skips_destructive_storage_reprovision
run_test "interactive VM network defaults to NAT" test_interactive_vm_network_defaults_to_nat
run_test "interactive VM network can select Bridge" test_interactive_vm_network_can_select_bridge
run_test "-y uses safe NAT default" test_auto_confirm_uses_safe_vm_network_default
run_test "CLI VM network preset is preserved" test_cli_network_preset_is_preserved
run_test "interactive CNI defaults to Calico" test_interactive_cni_defaults_to_calico
run_test "interactive Cilium LB plan is collected and validated" test_interactive_cilium_load_balancer_plan
run_test "LB range preset enables Cilium LoadBalancer" test_lb_range_preset_enables_load_balancer
run_test "-y Cilium LB presets form a complete noninteractive plan" test_auto_confirm_cilium_lb_preset_is_complete
run_test "locked cluster reuses persisted VM count" test_locked_cluster_reuses_persisted_vm_count
run_test "stale config does not override -y safe defaults" test_stale_config_does_not_override_safe_defaults
run_test "locked cluster rejects VM count changes" test_locked_cluster_rejects_vm_count_change
run_test "active Bridge host interface is detected" test_active_bridge_interface_is_detected
run_test "Bridge host-interface drift is rejected" test_bridge_interface_drift_is_rejected
run_test "Bridge NetworkManager profile drift is rejected" test_bridge_networkmanager_profile_drift_is_rejected
run_test "other Bridge profiles do not affect br0 detection" test_other_bridge_profiles_do_not_affect_br0_detection
run_test "guided input without a TTY fails clearly" test_non_tty_guided_input_fails_clearly
run_test "Bridge VM allocation respects CIDR boundaries" test_bridge_cidr_allocation_validation
run_test "Bridge gateway stays in subnet and outside VM range" test_bridge_gateway_validation
run_test "IPv4 leading zeros are rejected without arithmetic errors" test_ip_with_leading_zero_is_rejected_cleanly
run_test "invalid VM counts are rejected without arithmetic errors" test_invalid_vm_count_is_rejected_cleanly
run_test "invalid existing Bridge profiles are rejected" test_invalid_bridge_connection_profile_is_rejected
run_test "Cilium LB rejects Kubernetes Service and Pod CIDRs" test_cilium_lb_rejects_service_and_pod_cidrs
run_test "8-node resource plan fits the validated host" test_eight_node_resource_plan_is_validated
run_test "insufficient memory fails before VM creation" test_resource_plan_rejects_insufficient_memory
run_test "excessive CPU overcommit fails before VM creation" test_resource_plan_rejects_excessive_cpu
run_test "NAT and Bridge templates use the same worker resources" test_resource_templates_are_consistent
run_test "generated worker resources round-trip through config.rb" test_generated_resource_profile_round_trip
run_test "Vagrant config refuses symlink directory without outside write" test_vagrant_config_refuses_symlink_directory_without_outside_write
run_test "Vagrant config refuses symlink companion template" test_vagrant_config_refuses_symlink_companion_template
run_test "Vagrant config refuses symlink target without outside write" test_vagrant_config_refuses_symlink_target_without_outside_write
run_test "Vagrant config refuses symlink temporary target without outside write" test_vagrant_config_refuses_symlink_temporary_target_without_outside_write
run_test "project setup installs companion deployment assets" test_project_setup_installs_companion_deployment_assets
run_test "project setup fails closed on asset content readback mismatch" test_project_setup_fails_closed_on_asset_content_readback_mismatch
run_test "project setup fails closed on asset mode readback mismatch" test_project_setup_fails_closed_on_asset_mode_readback_mismatch
run_test "project setup refuses symlink checkout without outside write" test_project_setup_refuses_symlink_checkout_without_outside_write
run_test "project setup revalidates first clone workspace" test_project_setup_revalidates_first_clone_workspace
run_test "project setup refuses non-regular deployment targets" test_project_setup_refuses_non_regular_deployment_targets
run_test "existing cluster resources are preserved" test_existing_cluster_resource_config_is_preserved
run_test "legacy Bridge host interface is persisted" test_legacy_bridge_host_interface_is_persisted
run_test "vagrant-libvirt install retries a transient failure" test_vagrant_plugin_install_retries_transient_failure
run_test "vagrant-libvirt install stops after retry limit" test_vagrant_plugin_install_stops_after_retry_limit
run_test "pyenv install retries a masked transient raw failure" test_pyenv_install_retries_masked_transient_raw_failure
run_test "pyenv install stops after retry limit" test_pyenv_install_stops_after_retry_limit
run_test "Python setup retries a transient pyenv update failure" test_python_environment_retries_pyenv_update_transient_failure
run_test "Python setup stops after pyenv update retry limit" test_python_environment_stops_after_pyenv_update_retry_limit
run_test "Python setup retries a transient Python install failure" test_python_environment_retries_transient_python_install_failure
run_test "Python setup stops after Python install retry limit" test_python_environment_stops_after_python_install_retry_limit

run_test "OpenEBS checks only the VMs after the control-plane and etcd boundary" test_upm_managed_storage_preflight pass
run_test "OpenEBS rejects stale labels before trying to install storage" test_upm_managed_storage_preflight stale_label
run_test "OpenEBS rejects a Vagrant command that skipped the VG check" test_upm_managed_storage_preflight skipped_check

printf '1..%d\n' "$tests_run"
