#!/usr/bin/env bash
#
# Kubespray Libvirt Environment Setup Script
#
# Description:
#   Automated setup script for Kubespray Kubernetes cluster with libvirt virtualization
#   on RHEL-based distributions (RHEL/Rocky/AlmaLinux 8/9).
#
# Requirements:
#   - Hardware: CPU 12+ cores, default 5-VM plan needs about 40GiB MemAvailable, Storage 200GB+
#   - Access: sudo privileges, Internet connectivity
#   - Virtualization: Intel VT-x/AMD-V enabled
#
# Features:
#   - libvirt/KVM virtualization setup
#   - Python environment via pyenv
#   - Kubernetes cluster deployment
#   - Network configuration (nat/bridge)
#   - Proxy support for enterprise environments
#
# Environment Variables:
#   HTTP_PROXY/HTTPS_PROXY - Proxy server URLs
#   NO_PROXY               - Hosts to bypass proxy
#   PYTHON_VERSION         - Python version (default: 3.12.11)
#
# Key Paths:
#   KUBESPRAY_DIR - ./kubespray-upm
#   KUBECONFIG    - $HOME/.kube/config
#   LOG_FILE      - ./libvirt_kubespray_setup.log
#
# License: Apache License 2.0
# Author: Kubespray UPM Team
# Repository: https://github.com/upmio/kubespray-upm
#

set -eE

#######################################
# Cleanup and Signal Handling
#######################################
cleanup() {
    local exit_code=$?
    log_info "Cleaning up temporary resources..."
    exit $exit_code
}

# Set up signal handlers
trap cleanup EXIT INT TERM

#######################################
# Constants and Configuration
#######################################

# Script metadata
readonly SCRIPT_VERSION="1.1"
readonly SCRIPT_NAME="Kubespray Libvirt Environment Setup Script"
readonly SCRIPT_AUTHOR="Kubespray UPM Team"
readonly SCRIPT_LICENSE="Apache License 2.0"
readonly SCRIPT_REPOSITORY="https://github.com/upmio/kubespray-upm"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]:-$0}")" && pwd)"
readonly SCRIPT_DIR
readonly KUBESPRAY_DIR="${SCRIPT_DIR}/kubespray-upm"
readonly KUBESPRAY_REPO_URL="https://github.com/upmio/kubespray-upm.git"
readonly PYTHON_VERSION="3.12.11"
readonly VAGRANT_CONF_DIR="${KUBESPRAY_DIR}/vagrant"
readonly VAGRANT_CONF_FILE="${VAGRANT_CONF_DIR}/config.rb"
readonly VAGRANTFILE_PATH="${KUBESPRAY_DIR}/Vagrantfile"
readonly LOCAL_BIN_DIR="${HOME}/bin"
readonly KUBECTL="${LOCAL_BIN_DIR}/kubectl"
readonly KUBE_DIR="${HOME}/.kube"
export KUBECONFIG="${KUBE_DIR}/config"

# Network configuration constants
readonly BRIDGE_NAME="br0"

# Package lists
readonly SYSTEM_PACKAGES="curl git rsync yum-utils"
readonly LIBVIRT_PACKAGES="qemu-kvm libvirt python3-libvirt libvirt-client virt-install virt-viewer virt-manager"
readonly PLUGIN_DEPENDENCIES="pkgconf-pkg-config libvirt-libs libvirt-devel libxml2-devel libxslt-devel ruby-devel gcc gcc-c++ make krb5-devel zlib-devel bridge-utils"
readonly PYENV_DEPENDENCIES="gcc make patch zlib-devel bzip2 bzip2-devel readline-devel sqlite sqlite-devel openssl-devel tk-devel libffi-devel xz-devel"

# Global configuration variables (initialized from environment)
declare HTTP_PROXY="${HTTP_PROXY:-${http_proxy:-""}}"
declare HTTPS_PROXY="${HTTPS_PROXY:-${https_proxy:-$HTTP_PROXY}}"
declare NO_PROXY="${NO_PROXY:-${no_proxy:-"localhost,127.0.0.1,192.168.0.0/16,10.0.0.0/8"}}"
declare PIP_PROXY="${PIP_PROXY:-${HTTP_PROXY:-${HTTPS_PROXY:-""}}}"
declare GIT_PROXY="${GIT_PROXY:-${HTTP_PROXY:-${HTTPS_PROXY:-""}}}"
declare BRIDGE_INTERFACE=""
declare BRIDGE_CONFIGURATION_REUSED=false
declare NETWORK_TYPE=""
declare NETWORK_TYPE_EXPLICIT=false

# Kubernetes network configuration
declare K8S_NETWORK_PLUGIN="calico"
declare NETWORK_PLUGIN_EXPLICIT=false
declare CILIUM_KUBE_PROXY_REPLACEMENT=false
declare CILIUM_KUBE_PROXY_REPLACEMENT_EXPLICIT=false
declare CILIUM_LOAD_BALANCER_ENABLED=false
declare CILIUM_LOAD_BALANCER_EXPLICIT=false
declare CILIUM_LB_RANGE_EXPLICIT=false
declare CILIUM_LOAD_BALANCER_POOL_NAME="default-lb-pool"
declare CILIUM_LOAD_BALANCER_START=""
declare CILIUM_LOAD_BALANCER_STOP=""
declare CILIUM_L2_ANNOUNCEMENT_INTERFACE="eth1"
declare CILIUM_L2_INTERFACE_EXPLICIT=false
declare EXISTING_CLUSTER_CONFIGURATION_LOCKED=false
readonly CILIUM_L2_ANNOUNCEMENT_POLICY_NAME="default-l2-announcement-policy"
readonly KUBE_SERVICE_CIDR="10.233.0.0/18"
readonly KUBE_POD_CIDR="10.233.64.0/18"

# Global variable for prompt function results
declare PROMPT_RESULT=""
declare ALLOW_NON_TTY_INPUT="${LIBVIRT_KUBESPRAY_ALLOW_NON_TTY_INPUT:-false}"

# Global variable for auto-confirm mode (-y parameter)
declare AUTO_CONFIRM=false

# Global variable for bridge network configuration (pipe-separated string)
declare BRIDGE_NETWORK_CONFIG=""

# Global variables for Vagrant configuration (extracted from config.rb)
declare G_NUM_INSTANCES="5"
declare G_KUBE_MASTER_INSTANCES="1"
declare G_UPM_CTL_INSTANCES="1"
declare G_VM_CPUS="6"
declare G_VM_MEMORY="8192"
declare G_KUBE_MASTER_VM_CPUS="4"
declare G_KUBE_MASTER_VM_MEMORY="4096"
declare G_UPM_CONTROL_PLANE_VM_CPUS="4"
declare G_UPM_CONTROL_PLANE_VM_MEMORY="4096"
declare G_KUBE_VERSION
declare G_OS
declare G_NETWORK_PLUGIN
declare G_INSTANCE_NAME_PREFIX="k8s"
declare NUM_INSTANCES_EXPLICIT=false
declare G_WORKER_NODES
declare G_SUBNET_SPLIT4="100"
declare G_SUBNET
declare G_NETMASK
declare G_GATEWAY
declare G_DNS_SERVER
declare SYS_MEMORY_MB
declare SYS_CPU_CORES
declare PLANNED_TOTAL_CPUS="0"
declare PLANNED_TOTAL_MEMORY_MB="0"

# Log file configuration
LOG_FILE="${SCRIPT_DIR}/libvirt_kubespray_setup.log"

#######################################
# Color Definitions (Global)
#######################################
readonly GREEN='\033[0;32m'
readonly YELLOW='\033[1;33m'
readonly RED='\033[0;31m'
readonly CYAN='\033[0;36m'
readonly WHITE='\033[1;37m'
readonly BLUE='\033[0;34m'
readonly MAGENTA='\033[0;35m'
readonly BOLD='\033[1m'
readonly NC='\033[0m'

#######################################
# Logging Functions
#######################################
log_with_level() {
    local level="$1"
    shift
    local message="$*"
    local timestamp
    timestamp=$(date '+%Y-%m-%d %H:%M:%S')

    case "$level" in
    "INFO")
        echo "[$timestamp] [INFO] $message" | tee -a "$LOG_FILE"
        ;;
    "WARN")
        echo "[$timestamp] [WARN] $message" | tee -a "$LOG_FILE" >&2
        ;;
    "ERROR")
        echo "[$timestamp] [ERROR] $message" | tee -a "$LOG_FILE" >&2
        ;;
    esac
}

log_info() { log_with_level "INFO" "$@"; }
log_warn() { log_with_level "WARN" "$@"; }
log_error() { log_with_level "ERROR" "$@"; }

# Function execution timing wrapper
# Usage: time_function "function_name" [args...]
time_function() {
    local func_name="$1"
    shift

    # Simple performance monitoring display with timestamps
    local start_timestamp
    start_timestamp=$(date '+%H:%M:%S')
    echo -e "${YELLOW}⏱️  Starting: ${BOLD}$func_name${NC} ${BLUE}[$start_timestamp]${NC}"

    log_info "Starting function: $func_name"
    local start_time
    start_time=$(date +%s)

    # Execute the function
    "$func_name" "$@"
    local exit_code=$?

    local end_time
    end_time=$(date +%s)
    local duration=$((end_time - start_time))
    local end_timestamp
    end_timestamp=$(date '+%H:%M:%S')

    # Simple completion display with timestamps
    if [[ $exit_code -eq 0 ]]; then
        log_info "Function $func_name completed successfully (Duration: ${duration}s)"
        echo -e "${GREEN}✅ Completed: ${BOLD}$func_name${NC} ${BLUE}[$end_timestamp]${NC} ${MAGENTA}(${duration}s)${NC}"
    else
        log_error "Function $func_name failed (Duration: ${duration}s, Exit code: $exit_code)"
        echo -e "${RED}❌ Failed: ${BOLD}$func_name${NC} ${BLUE}[$end_timestamp]${NC} ${MAGENTA}(${duration}s, exit: $exit_code)${NC}"
    fi
    echo

    return $exit_code
}

#######################################
# Error Handling
#######################################
error_exit() {
    log_error "$1"
    exit 1
}

#######################################
# Utility Functions
#######################################
command_exists() {
    command -v "$1" >/dev/null 2>&1 || {
        log_error "Command not found: $1"
        return 1
    }
}

read_file_mode() {
    local path="$1"
    if stat -c '%a' "$path" >/dev/null 2>&1; then
        stat -c '%a' "$path"
    else
        stat -f '%Lp' "$path"
    fi
}

# Safe sudo execution function
# Usage: safe_sudo command [args...]
# Returns: exit code of the command
current_effective_uid() {
    printf '%s\n' "$EUID"
}

has_controlling_tty() {
    [[ -t 0 && -t 1 ]]
}

safe_sudo() {
    if [[ $(current_effective_uid) -eq 0 ]]; then
        "$@"
    else
        sudo "$@"
    fi
}

#######################################
# Unified Input Validation Functions
#######################################

# Unified yes/no confirmation function
# Usage: prompt_yes_no "question" [default_answer] [force_interactive]
# Returns: 0 for yes, 1 for no
# force_interactive: if true, ignores AUTO_CONFIRM mode (for network bridge inputs)
prompt_yes_no() {
    local question="$1"
    local default="${2:-}"
    local force_interactive="${3:-false}"
    local response

    # Auto-confirm mode: automatically return 'yes' unless force_interactive is true
    if [[ $AUTO_CONFIRM == "true" && $force_interactive != "true" ]]; then
        echo -e "${CYAN}❓ $question${NC} ${GREEN}(auto-confirmed: yes)${NC}"
        return 0
    fi

    while true; do
        if [[ -n $default ]]; then
            printf "${CYAN}❓ %s [%s]: ${NC}" "$question" "$default"
        else
            printf "${CYAN}❓ %s (yes/no): ${NC}" "$question"
        fi
        # Improved output buffer flushing
        printf "" >&1
        read -r response

        # Use default if response is empty
        if [[ -z $response && -n $default ]]; then
            response="$default"
        fi

        case "$response" in
        [Yy][Ee][Ss] | [Yy])
            return 0
            ;;
        [Nn][Oo] | [Nn])
            return 1
            ;;
        *)
            echo -e "${RED}❌ Please enter 'yes' or 'no'${NC}"
            ;;
        esac
    done
}

require_interactive_input() {
    local context="$1"
    if [[ $ALLOW_NON_TTY_INPUT != "true" && ! -t 0 ]]; then
        error_exit "$context requires an interactive terminal; rerun with a TTY or preselect all supported options"
    fi
}

# Unified IP address validation function
# Usage: validate_ip_address "ip_address"
# Returns: 0 if valid, 1 if invalid
validate_ip_address() {
    local ip="$1"
    local ip_regex='^([0-9]{1,3}\.){3}[0-9]{1,3}$'

    [[ $ip =~ $ip_regex ]] || return 1

    # Check each octet with proper IFS handling
    local IFS='.'
    local -a octets
    read -ra octets <<<"$ip"

    local octet
    for octet in "${octets[@]}"; do
        # Validate the string before arithmetic so Bash never interprets values
        # such as 008 as invalid octal numbers.
        if [[ ! $octet =~ ^(0|[1-9][0-9]{0,2})$ ]] || ((10#$octet > 255)); then
            return 1
        fi
    done

    return 0
}

# Unified IP input function with validation
# Usage: prompt_ip_input "prompt_message" [validation_function]
# Returns: validated IP address via global variable PROMPT_RESULT
prompt_ip_input() {
    local prompt="$1"
    local validation_func="${2:-validate_ip_address}"
    local ip_input

    # Parameter validation
    if [[ $# -lt 1 ]]; then
        log_error "Usage: prompt_ip_input 'prompt_message' [validation_function]"
        return 1
    fi

    while true; do
        printf "${CYAN}🌐 %s: ${NC}" "$prompt"
        # Improved output buffer flushing
        printf "" >&1
        read -r ip_input

        if [[ -z $ip_input ]]; then
            echo -e "${RED}❌ IP address cannot be empty${NC}"
            continue
        fi

        if $validation_func "$ip_input"; then
            PROMPT_RESULT="$ip_input"
            return 0
        else
            if [[ $validation_func == "validate_vm_ip_range" ]]; then
                # Special error message for VM IP range validation
                local fourth_octet
                fourth_octet=$(echo "$ip_input" | cut -d'.' -f4)
                if validate_ip_address "$ip_input"; then
                    echo -e "${RED}❌ Fourth octet ($fourth_octet) must be between 1 and $((254 - G_NUM_INSTANCES)) for VM allocation${NC}"
                    echo -e "${YELLOW}💡 Please enter an IP with fourth octet between 1 and $((254 - G_NUM_INSTANCES)) (e.g., 192.168.1.10)${NC}"
                else
                    echo -e "${RED}❌ Invalid IP address format: $ip_input${NC}"
                    echo -e "${YELLOW}💡 Please enter a valid IP address (e.g., 192.168.1.10)${NC}"
                fi
            else
                echo -e "${RED}❌ Invalid IP address format: $ip_input${NC}"
                echo -e "${YELLOW}💡 Please enter a valid IP address (e.g., 192.168.1.100)${NC}"
            fi
        fi
    done
}

# Unified text input function with validation
# Usage: prompt_text_input "prompt_message" [validation_function] [allow_empty]
# Returns: validated text via global variable PROMPT_RESULT
prompt_text_input() {
    local prompt="$1"
    local validation_func="${2:-}"
    local allow_empty="${3:-false}"
    local text_input

    while true; do
        printf "${CYAN}📝 %s: ${NC}" "$prompt"
        # Improved output buffer flushing
        printf "" >&1
        read -r text_input

        if [[ -z $text_input ]]; then
            if [[ $allow_empty == "true" ]]; then
                PROMPT_RESULT="$text_input"
                return 0
            else
                echo -e "${RED}❌ Input cannot be empty${NC}"
                continue
            fi
        fi

        if [[ -n $validation_func ]]; then
            if $validation_func "$text_input"; then
                PROMPT_RESULT="$text_input"
                return 0
            else
                echo -e "${RED}❌ Invalid input: $text_input${NC}"
                continue
            fi
        else
            PROMPT_RESULT="$text_input"
            return 0
        fi
    done
}

# Unified confirmation with retry function
# Usage: prompt_confirmation_with_retry "prompt" "expected_value" [max_attempts]
# Returns: 0 if confirmed, 1 if failed
prompt_confirmation_with_retry() {
    local prompt="$1"
    local expected_value="$2"
    local max_attempts="${3:-3}"
    local user_input
    local attempt=1

    while [[ $attempt -le $max_attempts ]]; do
        printf "${CYAN}🔑 %s: ${NC}" "$prompt"
        # Improved output buffer flushing
        printf "" >&1
        read -r user_input

        if [[ $user_input == "$expected_value" ]]; then
            echo -e "${GREEN}✅ Confirmation successful${NC}"
            return 0
        else
            echo -e "${RED}❌ Entered value '$user_input' does not match expected value '$expected_value'${NC}"
            if [[ $attempt -eq $max_attempts ]]; then
                echo -e "${RED}🚫 Maximum attempts reached. Operation cancelled for safety.${NC}"
                return 1
            else
                echo -e "${YELLOW}⚠️  Attempt $attempt of $max_attempts. Please try again.${NC}"
                ((attempt++))
            fi
        fi
    done

    return 1
}

# IP address range validation for VM allocation
# Usage: validate_vm_ip_range "ip_address"
# Returns: 0 if valid for VM allocation, 1 if invalid
validate_vm_ip_range() {
    local ip="$1"

    if ! validate_ip_address "$ip"; then
        return 1
    fi

    # Extract the fourth octet with proper IFS handling
    local IFS='.'
    local -a octets
    local fourth_octet
    read -ra octets <<<"$ip"
    fourth_octet="${octets[3]}"

    # Check if the fourth octet is in valid range for VM allocation
    if [[ $fourth_octet -lt 1 || $fourth_octet -gt $((254 - G_NUM_INSTANCES)) ]]; then
        # Don't echo here as it interferes with prompt_ip_input return value
        return 1
    fi

    return 0
}

# Validate an interface name that will be embedded into an anchored regular expression.
validate_interface_name() {
    local interface_name="$1"
    [[ $interface_name =~ ^[a-zA-Z0-9_.:-]+$ ]]
}

# Convert an IPv4 address to an integer for ordering comparisons.
ipv4_to_integer() {
    local ip="$1"
    local IFS='.'
    local -a octets
    read -ra octets <<<"$ip"
    printf '%u\n' "$((octets[0] * 16777216 + octets[1] * 65536 + octets[2] * 256 + octets[3]))"
}

ipv4_cidr_bounds() {
    local cidr="$1"
    local address="${cidr%/*}"
    local prefix="${cidr#*/}"
    validate_ip_address "$address" || return 1
    [[ $prefix =~ ^([0-9]|[12][0-9]|3[0-2])$ ]] || return 1

    local address_value
    local netmask_value
    local network_value
    local broadcast_value
    address_value=$(ipv4_to_integer "$address")
    if [[ $prefix -eq 0 ]]; then
        netmask_value=0
    else
        netmask_value=$(((0xFFFFFFFF << (32 - prefix)) & 0xFFFFFFFF))
    fi
    network_value=$((address_value & netmask_value))
    broadcast_value=$((network_value | (0xFFFFFFFF ^ netmask_value)))
    printf '%u %u\n' "$network_value" "$broadcast_value"
}

ipv4_range_overlaps_cidr() {
    local start_value="$1"
    local stop_value="$2"
    local cidr="$3"
    local cidr_start
    local cidr_stop
    read -r cidr_start cidr_stop < <(ipv4_cidr_bounds "$cidr") || return 1
    [[ $start_value -le $cidr_stop && $stop_value -ge $cidr_start ]]
}

validate_bridge_vm_allocation() {
    local allocation_base="$1"
    local netmask="$2"
    local base_value
    local netmask_value
    local network_value
    local broadcast_value
    local first_vm_value
    local last_vm_value
    base_value=$(ipv4_to_integer "$allocation_base")
    netmask_value=$(ipv4_to_integer "$netmask")
    network_value=$((base_value & netmask_value))
    broadcast_value=$((network_value | (0xFFFFFFFF ^ netmask_value)))
    first_vm_value=$((base_value + 1))
    last_vm_value=$((base_value + G_NUM_INSTANCES))

    if [[ $first_vm_value -le $network_value || $last_vm_value -ge $broadcast_value ]]; then
        log_error "VM address allocation crosses the selected subnet or uses its network/broadcast address"
        return 1
    fi
}

validate_bridge_gateway() {
    local gateway="$1"
    local allocation_base="$2"
    local netmask="$3"
    local gateway_value
    local base_value
    local netmask_value
    local network_value
    local broadcast_value
    local first_vm_value
    local last_vm_value
    gateway_value=$(ipv4_to_integer "$gateway")
    base_value=$(ipv4_to_integer "$allocation_base")
    netmask_value=$(ipv4_to_integer "$netmask")
    network_value=$((base_value & netmask_value))
    broadcast_value=$((network_value | (0xFFFFFFFF ^ netmask_value)))
    first_vm_value=$((base_value + 1))
    last_vm_value=$((base_value + G_NUM_INSTANCES))

    if [[ $gateway_value -le $network_value || $gateway_value -ge $broadcast_value ]]; then
        log_error "Gateway must be a host address in the same subnet as the VM allocation"
        return 1
    fi
    if [[ $gateway_value -ge $first_vm_value && $gateway_value -le $last_vm_value ]]; then
        log_error "Gateway overlaps the VM address range"
        return 1
    fi
}

# Load the persisted CNI settings before regenerating config.rb. This prevents a
# routine rerun (especially with -y) from silently changing an existing Cilium
# cluster back to the default Calico configuration.
find_existing_libvirt_cluster_vms() {
    local instance_name_prefix="$1"
    command -v virsh >/dev/null 2>&1 || return 2

    local vm_names
    vm_names=$(safe_sudo virsh -c qemu:///system list --all --name 2>/dev/null) || return 2

    printf '%s\n' "$vm_names" | grep -F "kubespray" | grep -F "$instance_name_prefix" | grep -E '[0-9]+$'
}

networkmanager_bridge_connection_matches() {
    command -v nmcli >/dev/null 2>&1 || return 1
    nmcli connection show "$BRIDGE_NAME" >/dev/null 2>&1 || return 1

    local bridge_type
    local bridge_profile_interface
    local ipv4_method
    local ipv6_method
    bridge_type=$(nmcli -g connection.type connection show "$BRIDGE_NAME" 2>/dev/null)
    bridge_profile_interface=$(nmcli -g connection.interface-name connection show "$BRIDGE_NAME" 2>/dev/null)
    ipv4_method=$(nmcli -g ipv4.method connection show "$BRIDGE_NAME" 2>/dev/null)
    ipv6_method=$(nmcli -g ipv6.method connection show "$BRIDGE_NAME" 2>/dev/null)

    [[ $bridge_type == "bridge" ]] || return 1
    [[ $bridge_profile_interface == "$BRIDGE_NAME" ]] || return 1
    [[ $ipv4_method == "disabled" ]] || return 1
    [[ $ipv6_method == "disabled" ]]
}

networkmanager_bridge_profile_matches() {
    local interface_name="$1"
    command -v nmcli >/dev/null 2>&1 || return 1

    local slave_connection="bridge-slave-$interface_name"
    nmcli connection show "$slave_connection" >/dev/null 2>&1 || return 1
    networkmanager_bridge_connection_matches || return 1

    local profile_interface
    local profile_master
    local profile_slave_type
    local bridge_profile_uuid
    profile_interface=$(nmcli -g connection.interface-name connection show "$slave_connection" 2>/dev/null)
    profile_master=$(nmcli -g connection.master connection show "$slave_connection" 2>/dev/null)
    profile_slave_type=$(nmcli -g connection.slave-type connection show "$slave_connection" 2>/dev/null)
    bridge_profile_uuid=$(nmcli -g connection.uuid connection show "$BRIDGE_NAME" 2>/dev/null)

    [[ $profile_interface == "$interface_name" ]] || return 1
    [[ $profile_master == "$BRIDGE_NAME" || $profile_master == "$bridge_profile_uuid" ]] || return 1
    [[ $profile_slave_type == "bridge" ]]
}

detect_active_bridge_host_interface() {
    ip link show "$BRIDGE_NAME" 2>/dev/null | grep -q "state UP" || return 1

    local live_interfaces
    live_interfaces=$(ip -o link show master "$BRIDGE_NAME" 2>/dev/null |
        awk -F': ' '{print $2}' | cut -d'@' -f1)

    local candidates=""
    local interface_name
    while IFS= read -r interface_name; do
        [[ -n $interface_name ]] || continue
        if networkmanager_bridge_profile_matches "$interface_name"; then
            candidates+="${interface_name}"$'\n'
        fi
    done <<<"$live_interfaces"

    [[ $(grep -c . <<<"$candidates") -eq 1 ]] || return 1
    head -1 <<<"$candidates"
}

bridge_interface_matches_active_configuration() {
    local interface_name="$1"
    local active_interface
    active_interface=$(detect_active_bridge_host_interface) || return 1
    [[ $active_interface == "$interface_name" ]]
}

persist_bridge_host_interface_migration() {
    local interface_name="$1"
    local temp_file
    temp_file=$(mktemp "${VAGRANT_CONF_FILE}.migration.XXXXXX") || return 1

    if ! cp -p "$VAGRANT_CONF_FILE" "$temp_file" ||
        ! printf '\n$bridge_host_interface = "%s"\n' "$interface_name" >>"$temp_file" ||
        ! mv "$temp_file" "$VAGRANT_CONF_FILE"; then
        rm -f "$temp_file"
        return 1
    fi
}

load_existing_kubernetes_network_configuration() {
    local persisted_instance_name_prefix=""
    if [[ -f $VAGRANT_CONF_FILE ]]; then
        persisted_instance_name_prefix=$(sed -nE 's/^\$instance_name_prefix[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    fi

    local has_existing_vagrant_machines=false
    local existing_libvirt_vms=""
    local libvirt_scan_status=0
    if existing_libvirt_vms=$(find_existing_libvirt_cluster_vms "$persisted_instance_name_prefix"); then
        log_info "Detected existing libvirt VMs before configuration update: $(tr '\n' ' ' <<<"$existing_libvirt_vms")"
        has_existing_vagrant_machines=true
    else
        libvirt_scan_status=$?
        if [[ $libvirt_scan_status -eq 2 && -f $VAGRANT_CONF_FILE ]]; then
            error_exit "Cannot inspect system libvirt VMs; refuse to overwrite existing config.rb networking"
        fi
    fi
    if [[ $has_existing_vagrant_machines == "true" ]]; then
        EXISTING_CLUSTER_CONFIGURATION_LOCKED=true
    fi

    if [[ ! -f $VAGRANT_CONF_FILE ]]; then
        if [[ $EXISTING_CLUSTER_CONFIGURATION_LOCKED == "true" ]]; then
            error_exit "Existing libvirt VMs were found but config.rb is missing; refuse to overwrite unknown cluster networking"
        fi
        return 0
    fi

    # A config.rb without matching libvirt domains is treated as a stale or
    # incomplete deployment. It must not silently pre-fill a new guided run.
    if [[ $EXISTING_CLUSTER_CONFIGURATION_LOCKED != "true" ]]; then
        log_info "Ignoring persisted network choices because no matching libvirt VMs were found"
        return 0
    fi

    local existing_num_instances
    existing_num_instances=$(sed -nE 's/^\$num_instances[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    [[ $existing_num_instances =~ ^[0-9]+$ ]] || error_exit "Existing cluster config.rb has no valid VM count"
    if [[ $NUM_INSTANCES_EXPLICIT == "true" && $G_NUM_INSTANCES != "$existing_num_instances" ]]; then
        error_exit "Changing an existing cluster VM count from $existing_num_instances to $G_NUM_INSTANCES is unsupported by this workflow"
    fi
    if [[ $NUM_INSTANCES_EXPLICIT != "true" ]]; then
        G_NUM_INSTANCES="$existing_num_instances"
        log_info "Reusing VM count from existing config.rb: $G_NUM_INSTANCES"
    fi

    local existing_kube_master_instances
    local existing_upm_ctl_instances
    local existing_vm_cpus
    local existing_vm_memory
    local existing_kube_master_vm_cpus
    local existing_kube_master_vm_memory
    local existing_upm_vm_cpus
    local existing_upm_vm_memory
    existing_kube_master_instances=$(sed -nE 's/^\$kube_master_instances[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    existing_upm_ctl_instances=$(sed -nE 's/^\$upm_ctl_instances[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    existing_vm_cpus=$(sed -nE 's/^\$vm_cpus[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    existing_vm_memory=$(sed -nE 's/^\$vm_memory[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    existing_kube_master_vm_cpus=$(sed -nE 's/^\$kube_master_vm_cpus[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    existing_kube_master_vm_memory=$(sed -nE 's/^\$kube_master_vm_memory[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    existing_upm_vm_cpus=$(sed -nE 's/^\$upm_control_plane_vm_cpus[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    existing_upm_vm_memory=$(sed -nE 's/^\$upm_control_plane_vm_memory[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)

    local existing_resource_value
    for existing_resource_value in \
        "$existing_kube_master_instances" "$existing_upm_ctl_instances" \
        "$existing_vm_cpus" "$existing_vm_memory" \
        "$existing_kube_master_vm_cpus" "$existing_kube_master_vm_memory" \
        "$existing_upm_vm_cpus" "$existing_upm_vm_memory"; do
        [[ $existing_resource_value =~ ^[1-9][0-9]*$ ]] ||
            error_exit "Existing cluster config.rb has missing or invalid VM resource settings"
    done

    G_KUBE_MASTER_INSTANCES="$existing_kube_master_instances"
    G_UPM_CTL_INSTANCES="$existing_upm_ctl_instances"
    G_VM_CPUS="$existing_vm_cpus"
    G_VM_MEMORY="$existing_vm_memory"
    G_KUBE_MASTER_VM_CPUS="$existing_kube_master_vm_cpus"
    G_KUBE_MASTER_VM_MEMORY="$existing_kube_master_vm_memory"
    G_UPM_CONTROL_PLANE_VM_CPUS="$existing_upm_vm_cpus"
    G_UPM_CONTROL_PLANE_VM_MEMORY="$existing_upm_vm_memory"
    log_info "Reusing installation-time VM resources from existing config.rb"

    local existing_vm_network
    existing_vm_network=$(sed -nE 's/^\$vm_network[[:space:]]*=[[:space:]]*"(nat|bridge)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    if [[ $existing_vm_network != "nat" && $existing_vm_network != "bridge" ]]; then
        error_exit "Existing libvirt VMs were found but config.rb has no supported VM network mode; refuse to overwrite unknown networking"
    else
        if [[ $NETWORK_TYPE_EXPLICIT == "true" && $NETWORK_TYPE != "$existing_vm_network" ]]; then
            error_exit "Changing an existing cluster VM network from $existing_vm_network to $NETWORK_TYPE is unsupported; destroy and rebuild the cluster"
        fi

        if [[ $NETWORK_TYPE_EXPLICIT != "true" ]]; then
            NETWORK_TYPE="$existing_vm_network"
            NETWORK_TYPE_EXPLICIT=true
            log_info "Reusing VM network mode from existing config.rb: $NETWORK_TYPE"
        fi
    fi

    if [[ $existing_vm_network == "bridge" ]]; then
        local existing_bridge_host_interface
        local existing_subnet
        local existing_netmask
        local existing_gateway
        local existing_dns_server
        local existing_subnet_split4
        local bridge_host_interface_migration_required=false
        existing_bridge_host_interface=$(sed -nE 's/^\$bridge_host_interface[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        existing_subnet=$(sed -nE 's/^\$subnet[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        existing_netmask=$(sed -nE 's/^\$netmask[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        existing_gateway=$(sed -nE 's/^\$gateway[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        existing_dns_server=$(sed -nE 's/^\$dns_server[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        existing_subnet_split4=$(sed -nE 's/^\$subnet_split4[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)

        if [[ -z $existing_bridge_host_interface ]]; then
            existing_bridge_host_interface=$(detect_active_bridge_host_interface) ||
                error_exit "Cannot uniquely determine the active host interface attached to $BRIDGE_NAME; refuse to modify an existing Bridge cluster"
            bridge_host_interface_migration_required=true
            log_info "Detected host interface for legacy Bridge configuration: $existing_bridge_host_interface"
        fi

        if [[ -z $existing_subnet || -z $existing_netmask || -z $existing_gateway ||
            -z $existing_dns_server || -z $existing_subnet_split4 ]]; then
            error_exit "Existing Bridge cluster has incomplete network settings in config.rb; refuse to overwrite unknown networking"
        fi
        if ! bridge_interface_matches_active_configuration "$existing_bridge_host_interface"; then
            error_exit "Existing Bridge configuration does not match the active $BRIDGE_NAME interface; repair the host bridge before rerunning"
        fi
        if [[ $bridge_host_interface_migration_required == "true" ]]; then
            persist_bridge_host_interface_migration "$existing_bridge_host_interface" ||
                error_exit "Failed to persist detected Bridge host interface in $VAGRANT_CONF_FILE"
            log_info "Migrated existing Bridge configuration with host interface: $existing_bridge_host_interface"
        fi

        BRIDGE_INTERFACE="$existing_bridge_host_interface"
        G_SUBNET="$existing_subnet"
        G_NETMASK="$existing_netmask"
        G_GATEWAY="$existing_gateway"
        G_DNS_SERVER="$existing_dns_server"
        G_SUBNET_SPLIT4="$existing_subnet_split4"
        BRIDGE_NETWORK_CONFIG="$BRIDGE_INTERFACE|$G_SUBNET|$G_NETMASK|$G_GATEWAY|$G_DNS_SERVER|$G_SUBNET_SPLIT4"
        BRIDGE_CONFIGURATION_REUSED=true
        log_info "Reusing locked bridge configuration from existing config.rb: $BRIDGE_NETWORK_CONFIG"
    elif [[ $existing_vm_network == "nat" ]]; then
        local existing_nat_dns_server
        existing_nat_dns_server=$(sed -nE 's/^\$dns_server[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        if validate_ip_address "$existing_nat_dns_server"; then
            DNS_SERVER="$existing_nat_dns_server"
            G_DNS_SERVER="$existing_nat_dns_server"
            log_info "Reusing locked NAT DNS configuration from existing config.rb: $DNS_SERVER"
        else
            error_exit "Existing NAT cluster has no valid DNS server in config.rb; refuse to overwrite unknown networking"
        fi
    fi

    local existing_network_plugin
    existing_network_plugin=$(sed -nE 's/^\$network_plugin[[:space:]]*=[[:space:]]*"([^"]+)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    if [[ $existing_network_plugin != "calico" && $existing_network_plugin != "cilium" ]]; then
        error_exit "Existing libvirt VMs were found but config.rb has no supported CNI setting; refuse to overwrite unknown cluster networking"
    fi

    if [[ $NETWORK_PLUGIN_EXPLICIT == "true" && $K8S_NETWORK_PLUGIN != "$existing_network_plugin" ]]; then
        error_exit "Changing an existing cluster CNI from $existing_network_plugin to $K8S_NETWORK_PLUGIN is unsupported; destroy and rebuild the cluster"
    fi

    if [[ $NETWORK_PLUGIN_EXPLICIT != "true" ]]; then
        K8S_NETWORK_PLUGIN="$existing_network_plugin"
        NETWORK_PLUGIN_EXPLICIT=true
        log_info "Reusing Kubernetes network plugin from existing config.rb: $K8S_NETWORK_PLUGIN"
    fi

    [[ $K8S_NETWORK_PLUGIN == "cilium" ]] || return 0

    local existing_kube_proxy_replacement=false
    local existing_load_balancer_enabled=false
    local existing_pool_name="default-lb-pool"
    local existing_load_balancer_start=""
    local existing_load_balancer_stop=""
    local existing_l2_interface="eth1"
    local value
    value=$(sed -nE 's/^\$cilium_kube_proxy_replacement[[:space:]]*=[[:space:]]*(true|false).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    [[ -n $value ]] && existing_kube_proxy_replacement="$value"
    value=$(sed -nE 's/^\$cilium_load_balancer_enabled[[:space:]]*=[[:space:]]*(true|false).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    [[ -n $value ]] && existing_load_balancer_enabled="$value"
    value=$(sed -nE 's/^\$cilium_load_balancer_pool_name[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    [[ -n $value ]] && existing_pool_name="$value"
    value=$(sed -nE 's/^\$cilium_load_balancer_start[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    [[ -n $value ]] && existing_load_balancer_start="$value"
    value=$(sed -nE 's/^\$cilium_load_balancer_stop[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    [[ -n $value ]] && existing_load_balancer_stop="$value"
    value=$(sed -nE 's/^\$cilium_l2_announcement_interface[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
    [[ -n $value ]] && existing_l2_interface="$value"

    if [[ $has_existing_vagrant_machines == "true" ]]; then
        if [[ $CILIUM_KUBE_PROXY_REPLACEMENT_EXPLICIT == "true" &&
            $CILIUM_KUBE_PROXY_REPLACEMENT != "$existing_kube_proxy_replacement" ]]; then
            error_exit "Changing kube-proxy replacement on an existing Cilium cluster is unsupported; destroy and rebuild the cluster"
        fi
        if [[ $CILIUM_LOAD_BALANCER_EXPLICIT == "true" &&
            $CILIUM_LOAD_BALANCER_ENABLED != "$existing_load_balancer_enabled" ]]; then
            error_exit "Changing Cilium LoadBalancer mode on an existing cluster is unsupported; destroy and rebuild the cluster"
        fi
        if [[ $CILIUM_LB_RANGE_EXPLICIT == "true" &&
            ($CILIUM_LOAD_BALANCER_START != "$existing_load_balancer_start" ||
                $CILIUM_LOAD_BALANCER_STOP != "$existing_load_balancer_stop") ]]; then
            error_exit "Changing the Cilium LoadBalancer range on an existing cluster is unsupported; destroy and rebuild the cluster"
        fi
        if [[ $CILIUM_L2_INTERFACE_EXPLICIT == "true" &&
            $CILIUM_L2_ANNOUNCEMENT_INTERFACE != "$existing_l2_interface" ]]; then
            error_exit "Changing the Cilium L2 announcement interface on an existing cluster is unsupported; destroy and rebuild the cluster"
        fi
    fi

    if [[ $CILIUM_KUBE_PROXY_REPLACEMENT_EXPLICIT != "true" ]]; then
        CILIUM_KUBE_PROXY_REPLACEMENT="$existing_kube_proxy_replacement"
    fi
    if [[ $CILIUM_LOAD_BALANCER_EXPLICIT != "true" ]]; then
        CILIUM_LOAD_BALANCER_ENABLED="$existing_load_balancer_enabled"
    fi
    CILIUM_LOAD_BALANCER_POOL_NAME="$existing_pool_name"
    if [[ -z $CILIUM_LOAD_BALANCER_START ]]; then
        CILIUM_LOAD_BALANCER_START="$existing_load_balancer_start"
    fi
    if [[ -z $CILIUM_LOAD_BALANCER_STOP ]]; then
        CILIUM_LOAD_BALANCER_STOP="$existing_load_balancer_stop"
    fi
    if [[ $CILIUM_L2_INTERFACE_EXPLICIT != "true" ]]; then
        CILIUM_L2_ANNOUNCEMENT_INTERFACE="$existing_l2_interface"
    fi
}

configure_vm_networking_interactive() {
    if [[ -n $NETWORK_TYPE ]]; then
        log_info "VM network mode selected: $NETWORK_TYPE"
        return 0
    fi

    if [[ $AUTO_CONFIRM == "true" ]]; then
        NETWORK_TYPE="nat"
        log_info "No VM network mode was preselected; using safe automatic default: nat"
        return 0
    fi

    require_interactive_input "VM network selection"

    echo -e "\n${YELLOW}🌐 VM Network Selection${NC}"
    echo -e "   ${GREEN}1.${NC} NAT ${CYAN}(recommended for local testing)${NC}"
    echo -e "      Uses the isolated 192.168.200.0/24 libvirt network."
    echo -e "      Cilium LoadBalancer addresses are normally reachable only from the host/libvirt network."
    echo -e "   ${GREEN}2.${NC} Bridge ${YELLOW}(physical Layer-2 access)${NC}"
    echo -e "      Places VM addresses on a physical network and is suitable for LAN-accessible LoadBalancer services."
    echo -e "      This can change host networking; use a console or out-of-band access when possible."

    local choice
    while true; do
        read -r -p "Select VM network mode [1]: " choice
        choice="${choice:-1}"
        case "$choice" in
        1)
            NETWORK_TYPE="nat"
            break
            ;;
        2)
            NETWORK_TYPE="bridge"
            break
            ;;
        *)
            echo -e "${RED}❌ Please select 1 or 2${NC}"
            ;;
        esac
    done

    log_info "VM network mode selected interactively: $NETWORK_TYPE"
}

parse_cilium_load_balancer_range() {
    local range="$1"
    local start_ip
    local stop_ip

    if [[ $range != *-* ]]; then
        log_error "Cilium LoadBalancer range must use START_IP-STOP_IP format"
        return 1
    fi

    start_ip="${range%%-*}"
    stop_ip="${range#*-}"

    if ! validate_ip_address "$start_ip" || ! validate_ip_address "$stop_ip"; then
        log_error "Invalid Cilium LoadBalancer IP range: $range"
        return 1
    fi

    if [[ $(ipv4_to_integer "$start_ip") -gt $(ipv4_to_integer "$stop_ip") ]]; then
        log_error "Cilium LoadBalancer range start must not be greater than the stop address"
        return 1
    fi

    CILIUM_LOAD_BALANCER_START="$start_ip"
    CILIUM_LOAD_BALANCER_STOP="$stop_ip"
    CILIUM_LOAD_BALANCER_ENABLED=true
    return 0
}

validate_cilium_load_balancer_configuration() {
    [[ $CILIUM_LOAD_BALANCER_ENABLED == "true" ]] || return 0

    if [[ -z $CILIUM_LOAD_BALANCER_START || -z $CILIUM_LOAD_BALANCER_STOP ]]; then
        log_error "Cilium LoadBalancer requires an IP range"
        return 1
    fi

    if ! validate_interface_name "$CILIUM_L2_ANNOUNCEMENT_INTERFACE"; then
        log_error "Invalid Cilium L2 announcement interface: $CILIUM_L2_ANNOUNCEMENT_INTERFACE"
        return 1
    fi

    local node_ip
    local node_netmask
    if [[ $NETWORK_TYPE == "nat" ]]; then
        node_ip="192.168.200.$((G_SUBNET_SPLIT4 + 1))"
        node_netmask="255.255.255.0"
    else
        node_ip="${G_SUBNET}.$((G_SUBNET_SPLIT4 + 1))"
        node_netmask="$G_NETMASK"
    fi

    if ! validate_ip_address "$node_ip" || ! validate_ip_address "$node_netmask"; then
        log_error "Unable to determine the node subnet for Cilium LoadBalancer validation"
        return 1
    fi

    local node_value
    local netmask_value
    local network_value
    local broadcast_value
    local start_value
    local stop_value
    node_value=$(ipv4_to_integer "$node_ip")
    netmask_value=$(ipv4_to_integer "$node_netmask")
    network_value=$((node_value & netmask_value))
    broadcast_value=$((network_value | (0xFFFFFFFF ^ netmask_value)))
    start_value=$(ipv4_to_integer "$CILIUM_LOAD_BALANCER_START")
    stop_value=$(ipv4_to_integer "$CILIUM_LOAD_BALANCER_STOP")

    if [[ $start_value -le $network_value || $stop_value -ge $broadcast_value ]]; then
        log_error "Cilium LoadBalancer range must use host addresses in the node subnet (netmask $node_netmask)"
        return 1
    fi

    if ipv4_range_overlaps_cidr "$start_value" "$stop_value" "$KUBE_SERVICE_CIDR"; then
        log_error "Cilium LoadBalancer range overlaps the Kubernetes Service CIDR $KUBE_SERVICE_CIDR"
        return 1
    fi
    if ipv4_range_overlaps_cidr "$start_value" "$stop_value" "$KUBE_POD_CIDR"; then
        log_error "Cilium LoadBalancer range overlaps the Kubernetes Pod CIDR $KUBE_POD_CIDR"
        return 1
    fi

    local vm_start_ip
    local vm_stop_ip
    local gateway_ip
    if [[ $NETWORK_TYPE == "nat" ]]; then
        vm_start_ip="192.168.200.$((G_SUBNET_SPLIT4 + 1))"
        vm_stop_ip="192.168.200.$((G_SUBNET_SPLIT4 + G_NUM_INSTANCES))"
        gateway_ip="192.168.200.1"
    else
        vm_start_ip="${G_SUBNET}.$((G_SUBNET_SPLIT4 + 1))"
        vm_stop_ip="${G_SUBNET}.$((G_SUBNET_SPLIT4 + G_NUM_INSTANCES))"
        gateway_ip="$G_GATEWAY"
    fi
    local vm_start_value
    local vm_stop_value
    vm_start_value=$(ipv4_to_integer "$vm_start_ip")
    vm_stop_value=$(ipv4_to_integer "$vm_stop_ip")
    if [[ $start_value -le $vm_stop_value && $stop_value -ge $vm_start_value ]]; then
        log_error "Cilium LoadBalancer range overlaps VM addresses $vm_start_ip-$vm_stop_ip"
        return 1
    fi

    if [[ -n $gateway_ip ]]; then
        local gateway_value
        gateway_value=$(ipv4_to_integer "$gateway_ip")
        if [[ $gateway_value -ge $start_value && $gateway_value -le $stop_value ]]; then
            log_error "Cilium LoadBalancer range must not include the gateway $gateway_ip"
            return 1
        fi
    fi

    if [[ $NETWORK_TYPE == "nat" && $start_value -le $(ipv4_to_integer "192.168.200.100") ]]; then
        log_error "Cilium LoadBalancer range overlaps the NAT DHCP pool (192.168.200.2-192.168.200.100)"
        return 1
    fi

    return 0
}

configure_kubernetes_networking_interactive() {
    if [[ $NETWORK_PLUGIN_EXPLICIT != "true" && $AUTO_CONFIRM != "true" ]]; then
        require_interactive_input "Kubernetes CNI selection"
        echo -e "\n${YELLOW}☸️  Kubernetes CNI Selection${NC}"
        echo -e "   ${GREEN}1.${NC} Calico ${CYAN}(default, keeps kube-proxy)${NC}"
        echo -e "      Recommended when you want the conventional Kubespray networking model."
        echo -e "   ${GREEN}2.${NC} Cilium ${CYAN}(eBPF networking and optional LoadBalancer)${NC}"
        echo -e "      Can keep kube-proxy or replace it, and can provide LB IPAM with L2 announcements."
        local choice
        while true; do
            read -r -p "Select Kubernetes network plugin [1]: " choice
            choice="${choice:-1}"
            case "$choice" in
            1)
                K8S_NETWORK_PLUGIN="calico"
                break
                ;;
            2)
                K8S_NETWORK_PLUGIN="cilium"
                break
                ;;
            *)
                echo -e "${RED}❌ Please select 1 or 2${NC}"
                ;;
            esac
        done
    elif [[ $NETWORK_PLUGIN_EXPLICIT != "true" ]]; then
        K8S_NETWORK_PLUGIN="calico"
        log_info "No Kubernetes CNI was preselected; using safe automatic default: calico"
    fi

    if [[ $K8S_NETWORK_PLUGIN == "calico" ]]; then
        if [[ $CILIUM_KUBE_PROXY_REPLACEMENT == "true" || $CILIUM_LOAD_BALANCER_ENABLED == "true" ||
            $CILIUM_L2_INTERFACE_EXPLICIT == "true" ]]; then
            error_exit "Cilium-specific options require --network-plugin cilium"
        fi
        log_info "Kubernetes network plugin selected: Calico"
        return 0
    fi

    if [[ $K8S_NETWORK_PLUGIN != "cilium" ]]; then
        error_exit "Unsupported Kubernetes network plugin: $K8S_NETWORK_PLUGIN"
    fi

    if [[ $EXISTING_CLUSTER_CONFIGURATION_LOCKED == "true" ]]; then
        log_info "Existing Cilium cluster detected; retaining its installation-time Cilium configuration"
        if [[ $CILIUM_LOAD_BALANCER_ENABLED == "true" ]]; then
            validate_cilium_load_balancer_configuration || error_exit "Invalid persisted Cilium LoadBalancer configuration"
        fi
        return 0
    fi

    if [[ $CILIUM_KUBE_PROXY_REPLACEMENT_EXPLICIT != "true" && $AUTO_CONFIRM != "true" ]]; then
        require_interactive_input "Cilium kube-proxy replacement selection"
        echo -e "\n${WHITE}Cilium service forwarding mode:${NC}"
        echo -e "   Replacing kube-proxy uses Cilium eBPF for Kubernetes Service handling."
        echo -e "   Keep the default 'no' unless kube-proxy-free operation is an installation requirement."
        if prompt_yes_no "Use Cilium to replace kube-proxy?" "no"; then
            CILIUM_KUBE_PROXY_REPLACEMENT=true
        fi
    fi

    if [[ $CILIUM_LOAD_BALANCER_EXPLICIT != "true" && $AUTO_CONFIRM != "true" ]]; then
        require_interactive_input "Cilium LoadBalancer selection"
        echo -e "\n${WHITE}Service LoadBalancer mode:${NC}"
        echo -e "   Cilium LB IPAM assigns addresses to LoadBalancer Services."
        echo -e "   L2 announcements require addresses reserved from the node Layer-2 subnet."
        if prompt_yes_no "Enable Cilium LoadBalancer IPAM and L2 announcements?" "no"; then
            CILIUM_LOAD_BALANCER_ENABLED=true
        fi
    fi

    if [[ $CILIUM_LOAD_BALANCER_ENABLED == "true" ]]; then
        if [[ $CILIUM_KUBE_PROXY_REPLACEMENT != "true" ]]; then
            log_warn "Cilium L2 LoadBalancer requires kube-proxy replacement; enabling it automatically"
            CILIUM_KUBE_PROXY_REPLACEMENT=true
        fi

        local default_range=""
        if [[ $NETWORK_TYPE == "nat" ]]; then
            default_range="192.168.200.201-192.168.200.220"
        elif [[ $G_NETMASK == "255.255.255.0" ]]; then
            default_range="${G_SUBNET}.201-${G_SUBNET}.220"
        fi

        if [[ -z $CILIUM_LOAD_BALANCER_START || -z $CILIUM_LOAD_BALANCER_STOP ]]; then
            if [[ $AUTO_CONFIRM == "true" ]]; then
                error_exit "--cilium-load-balancer with -y requires --cilium-lb-range START_IP-STOP_IP"
            fi

            require_interactive_input "Cilium LoadBalancer address range"
            local range_input
            echo -e "${CYAN}ℹ️  The pool must be in the node subnet and must not overlap VM addresses, the gateway,"
            echo -e "   DHCP ranges, Pod/Service CIDRs, or addresses already used by other devices.${NC}"
            while true; do
                if [[ -n $default_range ]]; then
                    read -r -p "Cilium LoadBalancer IP range [$default_range]: " range_input
                    range_input="${range_input:-$default_range}"
                else
                    read -r -p "Cilium LoadBalancer IP range (START_IP-STOP_IP, node netmask $G_NETMASK): " range_input
                fi
                if parse_cilium_load_balancer_range "$range_input"; then
                    break
                fi
            done
        fi

        if [[ $CILIUM_L2_INTERFACE_EXPLICIT != "true" && $AUTO_CONFIRM != "true" ]]; then
            require_interactive_input "Cilium LoadBalancer L2 interface"
            local interface_input
            read -r -p "Guest interface used for LoadBalancer L2 announcements [eth1]: " interface_input
            CILIUM_L2_ANNOUNCEMENT_INTERFACE="${interface_input:-eth1}"
        fi

        validate_cilium_load_balancer_configuration || error_exit "Invalid Cilium LoadBalancer configuration"
    elif [[ $CILIUM_L2_INTERFACE_EXPLICIT == "true" ]]; then
        error_exit "--cilium-lb-interface is only valid when Cilium LoadBalancer is enabled"
    fi

    log_info "Kubernetes network plugin selected: Cilium"
    log_info "Cilium kube-proxy replacement: $CILIUM_KUBE_PROXY_REPLACEMENT"
    log_info "Cilium LoadBalancer: $CILIUM_LOAD_BALANCER_ENABLED"
    if [[ $CILIUM_LOAD_BALANCER_ENABLED == "true" ]]; then
        log_info "Cilium LoadBalancer range: $CILIUM_LOAD_BALANCER_START-$CILIUM_LOAD_BALANCER_STOP"
        log_info "Cilium L2 announcement interface: $CILIUM_L2_ANNOUNCEMENT_INTERFACE"
    fi
}

# Function to list and select network interface
# Usage: select_network_interface
# Returns: selected interface name via global variable SELECTED_INTERFACE
select_network_interface() {
    local interfaces=()
    local interface_data=()
    local choice
    local interface_name
    local interface_state
    local interface_mac
    local interface_ip
    local interface_speed

    log_info "Detecting available network interfaces..."

    # Get all non-bridge, non-loopback interfaces using ip -br link
    while IFS= read -r line; do
        # Parse ip -br link output: interface_name state mac_address flags
        if [[ $line =~ ^([^[:space:]]+)[[:space:]]+([^[:space:]]+)[[:space:]]+([^[:space:]]+)[[:space:]]*(.*)$ ]]; then
            interface_name="${BASH_REMATCH[1]}"
            interface_state="${BASH_REMATCH[2]}"
            interface_mac="${BASH_REMATCH[3]}"

            # Skip loopback, bridge, and virtual interfaces
            if [[ $interface_name != "lo" &&
                $interface_name != *"br"* &&
                $interface_name != *"virbr"* &&
                $interface_name != *"docker"* &&
                $interface_name != *"vnet"* &&
                $interface_name != *"veth"* ]]; then

                # Get IP address if available
                interface_ip=$(ip addr show "$interface_name" 2>/dev/null | grep -oP 'inet \K[0-9.]+' | head -1)
                if [[ -z $interface_ip ]]; then
                    interface_ip="No IP"
                fi

                # Normalize state (UNKNOWN -> DOWN for display purposes)
                if [[ $interface_state == "UNKNOWN" ]]; then
                    interface_state="DOWN"
                fi

                # Get interface speed
                if [[ -r "/sys/class/net/$interface_name/speed" ]]; then
                    local speed_value
                    speed_value=$(cat "/sys/class/net/$interface_name/speed" 2>/dev/null)
                    if [[ $speed_value =~ ^[0-9]+$ ]] && [[ $speed_value -gt 0 ]]; then
                        if [[ $speed_value -ge 1000 ]]; then
                            interface_speed="$((speed_value / 1000))Gbps"
                        else
                            interface_speed="${speed_value}Mbps"
                        fi
                    else
                        interface_speed="Unknown"
                    fi
                else
                    interface_speed="Unknown"
                fi

                interfaces+=("$interface_name")
                interface_data+=("$interface_name|$interface_ip|$interface_state|$interface_mac|$interface_speed")
            fi
        fi
    done < <(ip -br link)

    if [[ ${#interfaces[@]} -eq 0 ]]; then
        log_error "No suitable network interfaces found"
        return 1
    fi

    echo -e "\n${YELLOW}🌐 Available Network Interfaces:${NC}"
    printf "  ${CYAN}%-3s %-12s %-15s %-7s %-20s %-10s${NC}\n" "No." "Interface" "IP Address" "State" "MAC Address" "Speed"
    printf "  ${CYAN}%-3s %-12s %-15s %-7s %-20s %-10s${NC}\n" "---" "----------" "-----------" "-----" "-----------" "-----"

    for i in "${!interface_data[@]}"; do
        IFS='|' read -r name ip state mac speed <<<"${interface_data[i]}"

        # Apply color to state
        if [[ $state == "UP" ]]; then
            colored_state="${GREEN}UP${NC}\t  "
        else
            colored_state="${RED}DOWN${NC}\t  "
        fi

        printf "  ${CYAN}%-3s${NC} %-12s %-15s %b %-20s %-10s\n" "$((i + 1))." "$name" "$ip" "$colored_state" "$mac" "$speed"
    done
    echo

    while true; do
        printf "${CYAN}🔗 Select network interface (1-%s): ${NC}" "${#interfaces[@]}"
        read -r choice

        if [[ $choice =~ ^[0-9]+$ ]] && [[ $choice -ge 1 ]] && [[ $choice -le ${#interfaces[@]} ]]; then
            SELECTED_INTERFACE="${interfaces[$((choice - 1))]}"
            echo -e "${GREEN}✅ Selected interface: ${CYAN}$SELECTED_INTERFACE${NC}\n"
            return 0
        else
            echo -e "${RED}❌ Invalid choice. Please enter a number between 1 and ${#interfaces[@]}${NC}"
        fi
    done
}

# Function to interactively configure bridge network settings
# Usage: configure_bridge_network_interactive
# Sets global variables: BRIDGE_INTERFACE, subnet, netmask, gateway, dns_server, subnet_split4
# Bridge network configuration structure
# Returns: "bridge_interface|subnet|netmask|gateway|dns_server|subnet_split4"
configure_bridge_network_interactive() {
    require_interactive_input "Bridge network configuration"
    log_info "Starting interactive bridge network configuration..."
    echo
    echo -e "${YELLOW}🌐 Bridge Network Configuration${NC}"
    echo -e "${WHITE}Please provide the network configuration for bridge network:${NC}"
    echo

    # Step 1: Select bridge interface
    if ! select_network_interface; then
        error_exit "Failed to select network interface"
    fi
    local bridge_interface="$SELECTED_INTERFACE"

    # Step 1.5: Bridge configuration confirmation
    log_info "Validating bridge interface configuration..."

    # Get and validate current IP address of the interface for warning
    local current_ip
    current_ip=$(ip addr show "$bridge_interface" 2>/dev/null | grep 'inet ' | grep -v '127.0.0.1' | awk '{print $2}' | cut -d'/' -f1 | head -1 | tr -d '[:space:]')

    # Debug: log the current IP for troubleshooting
    log_info "Detected IP address for interface '$bridge_interface': '${current_ip:-<empty>}'"

    # Interactive confirmation for bridge setup
    if [[ -n $current_ip ]]; then
        echo -e "\n${RED}⚠️  Bridge Configuration Warning${NC}"
        echo -e "${YELLOW}🔧 Interface:${NC} ${WHITE}$bridge_interface${NC}"
        echo -e "${YELLOW}🌐 Current IP:${NC} ${WHITE}$current_ip${NC}"
        echo -e "${RED}⚠️  WARNING:${NC} Configuring bridge will remove this IP address and may disconnect existing connections!\n"

        if ! prompt_yes_no "Continue with bridge configuration?" "" true; then
            echo -e "\n${YELLOW}⏸️  Bridge configuration cancelled by user.${NC}\n"
            exit 0
        fi

        # Second confirmation: require user to input the current IP address
        echo -e "\n${RED}🔐 Second Confirmation Required${NC}"
        echo -e "${YELLOW}🔒 Security Check:${NC} To proceed with bridge configuration"
        echo -e "${WHITE}   Please enter the current IP address of '$bridge_interface'${NC}"
        echo -e "${RED}⚠️  This confirms you understand that IP '$current_ip' will be permanently removed${NC}\n"

        if ! prompt_confirmation_with_retry "Enter current IP address to confirm deletion" "$current_ip" 3; then
            echo -e "\n${RED}🚫 Bridge configuration cancelled for safety.${NC}\n"
            exit 0
        fi
        echo -e "\n${GREEN}✅ IP address confirmed. Proceeding with bridge configuration...${NC}\n"
    fi

    # Step 2: Get starting IP with CIDR notation
    local starting_ip_cidr
    local starting_ip
    local cidr_prefix
    local netmask

    while true; do
        read -r -p "$(echo -e "${WHITE}Enter starting IP for VM allocation with CIDR (e.g., 192.168.1.90/24): ${NC}")" starting_ip_cidr

        # Validate CIDR format
        if [[ $starting_ip_cidr =~ ^([0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})/([0-9]{1,2})$ ]]; then
            starting_ip="${BASH_REMATCH[1]}"
            cidr_prefix="${BASH_REMATCH[2]}"

            # Validate IP address
            if validate_vm_ip_range "$starting_ip"; then
                # Validate CIDR prefix (8-30 for practical use)
                if [[ $cidr_prefix -ge 8 && $cidr_prefix -le 30 ]]; then
                    local netmasks=(
                        [8]="255.0.0.0" [9]="255.128.0.0" [10]="255.192.0.0" [11]="255.224.0.0"
                        [12]="255.240.0.0" [13]="255.248.0.0" [14]="255.252.0.0" [15]="255.254.0.0"
                        [16]="255.255.0.0" [17]="255.255.128.0" [18]="255.255.192.0" [19]="255.255.224.0"
                        [20]="255.255.240.0" [21]="255.255.248.0" [22]="255.255.252.0" [23]="255.255.254.0"
                        [24]="255.255.255.0" [25]="255.255.255.128" [26]="255.255.255.192" [27]="255.255.255.224"
                        [28]="255.255.255.240" [29]="255.255.255.248" [30]="255.255.255.252"
                    )
                    netmask="${netmasks[$cidr_prefix]}"
                    if validate_bridge_vm_allocation "$starting_ip" "$netmask"; then
                        break
                    fi
                    echo -e "${RED}The resulting $G_NUM_INSTANCES VM addresses do not fit in $starting_ip_cidr.${NC}"
                    echo -e "${YELLOW}Choose a larger subnet or move the allocation base away from the broadcast address.${NC}"
                else
                    echo -e "${RED}Invalid CIDR prefix. Please use a value between 8 and 30.${NC}"
                fi
            else
                echo -e "${RED}Invalid IP address format.${NC}"
            fi
        else
            echo -e "${RED}Invalid CIDR format. Please use format like 192.168.1.90/24${NC}"
        fi
    done

    # Extract subnet and fourth octet from IP
    local octets
    IFS='.' read -ra octets <<<"$starting_ip"
    local subnet="${octets[0]}.${octets[1]}.${octets[2]}"
    local subnet_split4="${octets[3]}"

    local first_vm_ip="${subnet}.$((subnet_split4 + 1))"
    local last_vm_ip="${subnet}.$((subnet_split4 + G_NUM_INSTANCES))"
    echo -e "${GREEN}✅ Parsed VM address allocation:${NC}"
    echo -e "   ${GREEN}•${NC} Allocation base: ${CYAN}$starting_ip/$cidr_prefix${NC}"
    echo -e "   ${GREEN}•${NC} Actual VM range: ${CYAN}$first_vm_ip - $last_vm_ip${NC}"
    echo -e "   ${GREEN}•${NC} Netmask: ${CYAN}$netmask${NC}"
    echo -e "   ${GREEN}•${NC} CIDR: ${CYAN}/$cidr_prefix${NC}\n"

    # Step 3: Get gateway using unified function
    local gateway
    while true; do
        prompt_ip_input "Enter gateway IP (e.g., $subnet.1)"
        gateway="$PROMPT_RESULT"
        if validate_bridge_gateway "$gateway" "$starting_ip" "$netmask"; then
            break
        fi
        echo -e "${RED}Gateway must be in the VM subnet and outside $first_vm_ip - $last_vm_ip.${NC}"
    done

    # Step 4: Get DNS server using unified function
    prompt_ip_input "Enter DNS server IP (e.g., 8.8.8.8 or $gateway)"
    local dns_server="$PROMPT_RESULT"

    # Display final configuration
    echo -e "\n${GREEN}🎯 Final Bridge Network Configuration:${NC}"
    echo -e "   ${GREEN}•${NC} Bridge Interface: ${CYAN}$bridge_interface${NC}"
    echo -e "   ${GREEN}•${NC} Subnet: ${CYAN}$subnet${NC}"
    echo -e "   ${GREEN}•${NC} Starting IP: ${CYAN}$subnet.$subnet_split4${NC}"
    echo -e "   ${GREEN}•${NC} Netmask: ${CYAN}$netmask${NC}"
    echo -e "   ${GREEN}•${NC} Gateway: ${CYAN}$gateway${NC}"
    echo -e "   ${GREEN}•${NC} DNS Server: ${CYAN}$dns_server${NC}\n"

    log_info "Bridge network configuration completed successfully"

    # Set global variables for backward compatibility
    BRIDGE_INTERFACE="$bridge_interface"
    G_SUBNET="$subnet"
    G_NETMASK="$netmask"
    G_GATEWAY="$gateway"
    G_DNS_SERVER="$dns_server"
    G_SUBNET_SPLIT4="$subnet_split4"

    # Set configuration as global variable instead of echo output
    BRIDGE_NETWORK_CONFIG="$bridge_interface|$subnet|$netmask|$gateway|$dns_server|$subnet_split4"
    return 0
}

install_packages() {
    local packages="$1"
    local max_retries="${2:-3}"
    local retry_delay="${3:-5}"

    log_info "Installing packages: $packages (max retries: $max_retries)"

    local package_array
    read -ra package_array <<<"$packages"

    local failed_packages=()
    local installed_count=0
    local skipped_count=0
    local retry_count

    for package in "${package_array[@]}"; do
        if ! rpm -q "$package" &>/dev/null; then
            retry_count=0
            while [[ $retry_count -lt $max_retries ]]; do
                log_info "Installing $package... (attempt $((retry_count + 1))/$max_retries)"

                if safe_sudo dnf install -y "$package"; then
                    log_info "$package installed successfully"
                    installed_count=$((installed_count + 1))
                    break
                else
                    retry_count=$((retry_count + 1))
                    if [[ $retry_count -lt $max_retries ]]; then
                        log_warn "Failed to install $package, retrying in ${retry_delay}s... ($retry_count/$max_retries)"
                        sleep "$retry_delay"

                        # Try to clean dnf cache before retry
                        log_info "Cleaning dnf cache before retry..."
                        safe_sudo dnf clean all &>/dev/null || true
                    else
                        log_error "Failed to install $package after $max_retries attempts"
                        failed_packages+=("$package")
                    fi
                fi
            done
        else
            log_info "Package $package is already installed"
            skipped_count=$((skipped_count + 1))
        fi
    done

    if [[ ${#failed_packages[@]} -gt 0 ]]; then
        log_error "Failed to install packages after retries: ${failed_packages[*]}"
        log_error "Troubleshooting suggestions:"
        log_error "  1. Check network connectivity: ping 8.8.8.8"
        log_error "  2. Verify repository configuration: dnf repolist"
        log_error "  3. Try manual installation: dnf install ${failed_packages[*]}"
        log_error "  4. Check disk space: df -h"
        error_exit "Package installation failed"
    fi

    log_info "Package installation summary: $installed_count installed, $skipped_count already present"
}

manage_service() {
    local service_name="$1"
    local action="$2"
    local timeout="${3:-30}"
    local retry_count=0
    local max_retries=3

    # Verify service exists
    if ! systemctl list-unit-files "$service_name.service" &>/dev/null; then
        log_error "Service $service_name does not exist"
        return 1
    fi

    case "$action" in
    "enable")
        if ! systemctl is-enabled "$service_name" &>/dev/null; then
            log_info "Enabling $service_name service..."
            if safe_sudo systemctl enable "$service_name"; then
                log_info "Service $service_name enabled successfully"
            else
                log_error "Failed to enable service $service_name"
                return 1
            fi
        else
            log_info "Service $service_name is already enabled"
        fi
        ;;
    "start")
        if ! systemctl is-active "$service_name" &>/dev/null; then
            log_info "Starting $service_name service..."
            if safe_sudo systemctl start "$service_name"; then
                # Wait for service to start with timeout
                local wait_time=0
                while [[ $wait_time -lt $timeout ]]; do
                    if systemctl is-active "$service_name" &>/dev/null; then
                        log_info "Service $service_name started successfully"
                        return 0
                    fi
                    sleep 2
                    wait_time=$((wait_time + 2))
                done
                log_error "Service $service_name failed to start within ${timeout}s timeout"
                # Show service status for debugging
                log_error "Service status: $(systemctl status "$service_name" --no-pager -l)"
                return 1
            else
                log_error "Failed to start service $service_name"
                return 1
            fi
        else
            log_info "Service $service_name is already running"
        fi
        ;;
    "stop")
        if systemctl is-active "$service_name" &>/dev/null; then
            log_info "Stopping $service_name service..."
            if safe_sudo systemctl stop "$service_name"; then
                # Wait for service to stop with timeout
                local wait_time=0
                while [[ $wait_time -lt $timeout ]]; do
                    if ! systemctl is-active "$service_name" &>/dev/null; then
                        log_info "Service $service_name stopped successfully"
                        return 0
                    fi
                    sleep 2
                    wait_time=$((wait_time + 2))
                done
                log_warn "Service $service_name did not stop within ${timeout}s, forcing stop..."
                safe_sudo systemctl kill "$service_name" || true
            else
                log_error "Failed to stop service $service_name"
                return 1
            fi
        else
            log_info "Service $service_name is already stopped"
        fi
        ;;
    "disable")
        if systemctl is-enabled "$service_name" &>/dev/null; then
            log_info "Disabling $service_name service..."
            if safe_sudo systemctl disable "$service_name"; then
                log_info "Service $service_name disabled successfully"
            else
                log_error "Failed to disable service $service_name"
                return 1
            fi
        else
            log_info "Service $service_name is already disabled or not found"
        fi
        ;;
    *)
        log_error "Invalid action: $action. Valid actions: enable, start, stop, disable, restart"
        return 1
        ;;
    esac

    return 0
}

add_user_to_group() {
    local user="$1"
    local group="$2"

    if ! groups "$user" | grep -q "$group"; then
        log_info "Adding user '$user' to '$group' group..."
        safe_sudo usermod -aG "$group" "$user"
        log_info "User added to $group group. Please log out and back in for changes to take effect."
    else
        log_info "User $user is already in group $group"
    fi
}

#######################################
# Variable Validation Functions
#######################################
validate_required_variables() {
    log_info "Validating required variables..."

    # Initialize log file with proper permissions
    touch "$LOG_FILE" 2>/dev/null || {
        echo "Warning: Cannot create log file $LOG_FILE, logging to stdout only"
        LOG_FILE="/dev/stdout"
    }
    chmod 666 "$LOG_FILE" 2>/dev/null || true

    # Validate kubespray directory permissions
    if [[ -d $KUBESPRAY_DIR ]]; then
        if [[ ! -w $KUBESPRAY_DIR ]]; then
            error_exit "No write permission for kubespray directory parent: $KUBESPRAY_DIR"
        fi
    fi

    log_info "Variable validation passed"
}

#######################################
# System Validation Functions
#######################################
# Helper function to detect RHEL system more accurately
is_rhel_system() {
    # Check for RHEL-specific files AND subscription-manager (both required for RHEL)
    if [[ -f /etc/redhat-release ]] && grep -q "Red Hat Enterprise Linux" /etc/redhat-release; then
        # Also verify subscription-manager is available and shows Red Hat identity
        if command -v subscription-manager &>/dev/null; then
            return 0
        fi
    fi

    return 1
}

check_rhel_repositories() {
    log_info "Checking RHEL repository configuration..."

    # Check if this is a RHEL system using improved detection
    if ! is_rhel_system; then
        log_info "Not a RHEL system, skipping RHEL repository checks"
        return 0
    fi

    local rhel_version
    rhel_version=$(grep "VERSION_ID" /etc/os-release | cut -d'"' -f2 | cut -d'.' -f1)
    if [[ $rhel_version != "9" ]]; then
        error_exit "This script only supports RHEL 9. Current version: $rhel_version"
    fi

    log_info "Detected RHEL version: $rhel_version"

    # Define required repositories based on detected RHEL version
    local required_repos=(
        "rhel-${rhel_version}-for-$(arch)-baseos-rpms"
        "rhel-${rhel_version}-for-$(arch)-appstream-rpms"
        "codeready-builder-for-rhel-${rhel_version}-$(arch)-rpms"
    )

    log_info "Required repositories for RHEL ${rhel_version}: ${required_repos[*]}"

    # Check and enable required repositories
    local missing_repos=()
    local enabled_repos
    enabled_repos=$(safe_sudo subscription-manager repos --list-enabled 2>/dev/null | grep "Repo ID" | awk '{print $3}' || true)

    for repo in "${required_repos[@]}"; do
        if ! echo "$enabled_repos" | grep -q "^$repo$"; then
            missing_repos+=("$repo")
        else
            log_info "Repository already enabled: $repo"
        fi
    done

    # Enable missing repositories
    if [[ ${#missing_repos[@]} -gt 0 ]]; then
        log_info "Enabling missing RHEL repositories: ${missing_repos[*]}"

        for repo in "${missing_repos[@]}"; do
            log_info "Enabling repository: $repo"
            if safe_sudo subscription-manager repos --enable="$repo" 2>/dev/null; then
                log_info "Successfully enabled repository: $repo"
            else
                log_error "Failed to enable repository: $repo"
                error_exit "Required RHEL repository unavailable: $repo"
            fi
        done

        # Verify repositories are now enabled
        log_info "Verifying enabled repositories..."
        enabled_repos=$(safe_sudo subscription-manager repos --list-enabled 2>/dev/null | grep "Repo ID" | awk '{print $3}' || true)

        for repo in "${required_repos[@]}"; do
            if echo "$enabled_repos" | grep -q "^$repo$"; then
                log_info "✅ Repository verified: $repo"
            else
                log_error "❌ Repository verification failed: $repo"
                error_exit "Failed to enable required RHEL repository: $repo"
            fi
        done

        # Clean and update repository cache
        log_info "Updating repository cache..."
        safe_sudo dnf clean all >/dev/null 2>&1 || true
        safe_sudo dnf makecache >/dev/null 2>&1 || log_warn "Failed to update repository cache"

        log_info "RHEL repositories successfully configured"
    else
        log_info "All required RHEL repositories are already enabled"
    fi

    log_info "RHEL repository check completed"
}

check_system_requirements() {
    log_info "Checking system requirements..."

    # Check operating system
    if ! grep -q "Red Hat\|CentOS\|Rocky\|AlmaLinux" /etc/os-release; then
        error_exit "This script is designed for RHEL-based distributions"
    fi

    # Check and enable RHEL repositories if needed (uses improved RHEL detection)
    check_rhel_repositories

    # Check system architecture
    if [ "$(uname -m)" != "x86_64" ]; then
        log_warn "This script is optimized for x86_64 architecture"
    fi

    # Check disk space (at least 200GB free)
    local available_disk
    available_disk=$(df / | awk 'NR==2 {print $4}')
    local required_disk=209715200 # 200GB in KB
    if [ "$available_disk" -lt "$required_disk" ]; then
        error_exit "Insufficient disk space. At least 200GB required, but only $((available_disk / 1024 / 1024))GB available."
    else
        log_info "Disk space check passed: $((available_disk / 1024 / 1024))GB available"
    fi

    # Check available memory for the default 5-VM plan (32GiB guests plus 20% host reserve)
    SYS_MEMORY_MB=$(free -m | awk 'NR==2{print $7}')
    local required_memory=40960 # 40GiB MemAvailable in MiB
    if [ "$SYS_MEMORY_MB" -lt "$required_memory" ]; then
        log_warn "Low available memory. The default 5-VM plan needs about 40GiB MemAvailable, but only ${SYS_MEMORY_MB}MiB is available. The cluster resource capacity check may reject this plan."
    else
        log_info "Memory check passed: ${SYS_MEMORY_MB}MB available"
    fi

    # Check CPU cores (at least 16 cores recommended)
    SYS_CPU_CORES=$(nproc)
    local required_cores=12
    if [ "$SYS_CPU_CORES" -lt "$required_cores" ]; then
        error_exit "Insufficient CPU cores. At least 12 cores required, but only $SYS_CPU_CORES available."
    else
        log_info "CPU cores check passed: $SYS_CPU_CORES cores available"
    fi

    # Check CPU hardware virtualization extensions (Intel VT-x or AMD-V)
    log_info "Checking CPU hardware virtualization support..."
    local vt_support=false
    local cpu_flags=""
    local os_type
    os_type="$(uname -s)"

    # Only perform this check on Linux systems
    if [ "$os_type" = "Linux" ]; then
        if [ -r "/proc/cpuinfo" ]; then
            cpu_flags=$(grep -m1 "^flags" /proc/cpuinfo | cut -d: -f2 2>/dev/null || echo "")

            # Check for Intel VT-x (vmx flag)
            if echo "$cpu_flags" | grep -q "vmx"; then
                log_info "Intel VT-x (vmx) support detected"
                vt_support=true
            # Check for AMD-V (svm flag)
            elif echo "$cpu_flags" | grep -q "svm"; then
                log_info "AMD-V (svm) support detected"
                vt_support=true
            fi
        fi

        if [ "$vt_support" = false ]; then
            log_error "CPU hardware virtualization extensions not found or not enabled"
            log_error "Libvirt requires Intel VT-x or AMD-V support for hardware virtualization"
            log_error "Please check:"
            log_error "  1. CPU supports hardware virtualization (Intel VT-x or AMD-V)"
            log_error "  2. Virtualization is enabled in BIOS/UEFI settings"
            log_error "  3. Nested virtualization is enabled if running in a VM"
            error_exit "Hardware virtualization support check failed"
        else
            log_info "CPU hardware virtualization support check passed"
        fi

        # Additional check for KVM module availability (Linux only)
        if [ -e "/dev/kvm" ]; then
            log_info "KVM device (/dev/kvm) is available"
        else
            log_warn "KVM device (/dev/kvm) not found - KVM modules may not be loaded"
            log_warn "This will be addressed during libvirt installation"
        fi
    else
        error_exit "Only supported on Linux systems"
    fi

    log_info "System requirements check passed"
}

check_ntp_synchronization() {
    log_info "Checking NTP time synchronization..."

    # Install and configure chronyd if needed
    if ! command -v chronyd >/dev/null 2>&1; then
        log_warn "chrony is not installed. Installing chrony for time synchronization..."
        install_packages "chrony"
    fi

    # Ensure chronyd service is enabled and running
    systemctl is-enabled chronyd &>/dev/null || {
        log_info "Enabling chronyd service..."
        manage_service "chronyd" "enable"
    }

    systemctl is-active chronyd &>/dev/null || {
        log_info "Starting chronyd service..."
        manage_service "chronyd" "start"
        sleep 3 # Wait for chronyd to start
    }

    # Check synchronization status using chronyc
    if command -v chronyc >/dev/null 2>&1; then
        local tracking_output
        tracking_output=$(chronyc tracking 2>/dev/null)
        local sync_status
        sync_status=$(echo "$tracking_output" | grep "Leap status" | awk '{print $4}')
        local time_offset
        time_offset=$(echo "$tracking_output" | grep "System time" | awk '{print $4}' | sed 's/seconds//')

        if [[ $sync_status == "Normal" ]]; then
            log_info "NTP synchronization status: Normal"
            if [[ -n $time_offset ]]; then
                local abs_offset=${time_offset#-}
                if (($(echo "$abs_offset < 5" | bc -l 2>/dev/null || echo "1"))); then
                    log_info "Time offset: ${time_offset} seconds (within acceptable range)"
                else
                    log_warn "Time offset: ${time_offset} seconds (exceeds acceptable range of ±5s)"
                    log_warn "Consider manual time synchronization if issues persist"
                fi
            fi
        else
            log_warn "NTP synchronization status: ${sync_status:-unknown}"
            log_warn "Time synchronization may not be working properly"
        fi
    else
        log_warn "chronyc command not available, cannot verify detailed sync status"
    fi

    # Check using timedatectl as alternative
    if command -v timedatectl >/dev/null 2>&1; then
        local timedatectl_output
        timedatectl_output=$(timedatectl status)
        local ntp_status
        ntp_status=$(echo "$timedatectl_output" | grep "NTP service" | awk '{print $3}')
        local sync_status_alt
        sync_status_alt=$(echo "$timedatectl_output" | grep "synchronized" | awk '{print $3}')

        log_info "System time status: NTP service: ${ntp_status:-unknown}, Time synchronized: ${sync_status_alt:-unknown}"

        if [[ $ntp_status == "active" && $sync_status_alt == "yes" ]]; then
            log_info "System time is properly synchronized"
        else
            log_warn "System time synchronization may have issues - this could cause SSL certificate validation problems"
        fi
    fi

    log_info "Current system time: $(date)"

    # Test NTP server connectivity
    local ntp_servers=("pool.ntp.org" "time.nist.gov" "time.google.com")
    for server in "${ntp_servers[@]}"; do
        if timeout 5 bash -c "</dev/tcp/$server/123" 2>/dev/null; then
            log_info "NTP synchronization check completed"
            return 0
        fi
    done

    log_warn "Cannot reach any NTP servers. This may cause time synchronization issues."
    log_warn "Please check network connectivity and firewall settings."
    log_info "NTP synchronization check completed"
}

# Combined network connectivity and proxy validation function
validate_network_and_proxy() {
    log_info "Validating network connectivity and proxy configuration..."

    local test_urls=("http://www.google.com" "https://github.com" "https://pypi.org")
    local connectivity_passed=false

    # Test HTTP proxy if configured
    if [[ -n $HTTP_PROXY ]]; then
        log_info "Testing HTTP proxy: $HTTP_PROXY"
        if curl -s --proxy "$HTTP_PROXY" --connect-timeout 10 "http://www.google.com" >/dev/null; then
            log_info "HTTP proxy validation passed"
            connectivity_passed=true
        else
            log_warn "HTTP proxy $HTTP_PROXY may not be working correctly"
        fi
    fi

    # Test HTTPS proxy if configured and different from HTTP proxy
    if [[ -n $HTTPS_PROXY && $HTTPS_PROXY != "$HTTP_PROXY" ]]; then
        log_info "Testing HTTPS proxy: $HTTPS_PROXY"
        if curl -s --proxy "$HTTPS_PROXY" --connect-timeout 10 "https://www.google.com" >/dev/null; then
            log_info "HTTPS proxy validation passed"
            connectivity_passed=true
        else
            log_warn "HTTPS proxy $HTTPS_PROXY may not be working correctly"
        fi
    fi

    # Test general network connectivity
    if [[ $connectivity_passed == "false" ]]; then
        log_info "Testing general network connectivity..."
        local proxy_set=""
        if [ -n "$HTTP_PROXY" ]; then
            proxy_set="$HTTP_PROXY"
        elif [ -n "$HTTPS_PROXY" ]; then
            proxy_set="$HTTPS_PROXY"
        fi

        for url in "${test_urls[@]}"; do
            if curl -s --proxy "$proxy_set" --connect-timeout 10 "$url" >/dev/null; then
                log_info "Network connectivity test passed for $url"
                connectivity_passed=true
                break
            fi
        done
    fi

    if [[ -n $HTTP_PROXY || -n $HTTPS_PROXY ]]; then
        export http_proxy="$HTTP_PROXY"
        export https_proxy="$HTTPS_PROXY"
        export no_proxy="$NO_PROXY"
    fi

    if [[ $connectivity_passed == "false" ]]; then
        log_warn "Network connectivity test failed. Please check your internet connection and proxy settings."
        return 1
    fi

    log_info "Network connectivity and proxy validation completed successfully"
    return 0
}

check_sudo_privileges() {
    log_info "Checking sudo privileges..."
    if [[ $(current_effective_uid) -eq 0 ]]; then
        error_exit "Run this script as the intended non-root operator with sudo access; running the complete bootstrap as root would create root-owned Vagrant, pyenv, kubeconfig, and workspace state"
    fi
    if ! command -v sudo >/dev/null 2>&1; then
        error_exit "sudo is required for the host-bootstrap steps; install sudo and grant the operator an approved scoped policy"
    fi
    if sudo -n true 2>/dev/null; then
        log_info "Sudo privileges confirmed"
        return 0
    fi
    if ! has_controlling_tty; then
        error_exit "Passworded sudo requires a controlling TTY; rerun this bootstrap interactively as the non-root operator or provide an approved scoped non-interactive sudo policy"
    fi
    log_info "This script requires sudo privileges. Please enter your password when prompted."
    if ! sudo -v; then
        error_exit "Failed to obtain sudo privileges"
    fi
    log_info "Sudo privileges confirmed"
}

#######################################
# Network and Proxy Functions
#######################################

configure_git_proxy() {
    if [ -n "$GIT_PROXY" ]; then
        log_info "Configuring git proxy: $GIT_PROXY"
        git config --global http.proxy "$GIT_PROXY"
        git config --global https.proxy "$GIT_PROXY"
    else
        log_info "No git proxy configured"
    fi
}

#######################################
# Installation Functions
#######################################
install_libvirt() {
    log_info "Installing Libvirt..."

    # Install Development Tools
    if ! dnf group list --installed | grep -q "Development Tools"; then
        log_info "Installing Development Tools..."
        safe_sudo dnf groupinstall -y "Development Tools"
    else
        log_info "Development Tools are already installed"
    fi
    # Install basic packages
    log_info "Installing basic packages..."
    install_packages "$SYSTEM_PACKAGES"

    # Install Libvirt packages
    log_info "Installing Libvirt packages..."
    install_packages "$LIBVIRT_PACKAGES"

    log_info "Libvirt installation completed"
}

configure_system_security() {
    log_info "Configuring system security..."

    # Configure firewall
    if systemctl is-active --quiet firewalld 2>/dev/null; then
        log_info "Stopping firewalld..."
        manage_service "firewalld" "stop"
    fi

    manage_service "firewalld" "disable"

    # Configure SELinux
    log_info "Configuring SELinux..."
    if [ "$(getenforce)" != "Disabled" ]; then
        log_info "Temporarily disabling SELinux"
        safe_sudo setenforce 0

        log_info "Permanently disabling SELinux"
        safe_sudo sed -i 's/^SELINUX=enforcing$/SELINUX=disabled/' "/etc/selinux/config"
        safe_sudo sed -i 's/^SELINUX=permissive$/SELINUX=disabled/' "/etc/selinux/config"

        log_info "SELinux disabled. Changes will be permanent after reboot."
    else
        log_info "SELinux is already disabled"
    fi

    log_info "System security configuration completed"
}

# Create and configure bridge network connections
create_bridge_connections() {
    local slave_name="bridge-slave-$BRIDGE_INTERFACE"

    # Create bridge connection if it doesn't exist
    if ! safe_sudo nmcli con show "$BRIDGE_NAME" &>/dev/null; then
        log_info "Creating transparent bridge $BRIDGE_NAME..."
        safe_sudo nmcli con add type bridge con-name "$BRIDGE_NAME" ifname "$BRIDGE_NAME" ||
            error_exit "Failed to create bridge connection $BRIDGE_NAME"

        # Configure bridge (disable IP, disable STP)
        safe_sudo nmcli con mod "$BRIDGE_NAME" ipv4.method disabled ipv6.method disabled ||
            error_exit "Failed to disable IP on bridge $BRIDGE_NAME"
        safe_sudo nmcli con mod "$BRIDGE_NAME" bridge.stp no ||
            log_warn "Failed to disable STP on bridge $BRIDGE_NAME"
    elif ! networkmanager_bridge_connection_matches; then
        error_exit "Existing NetworkManager connection '$BRIDGE_NAME' is not the required IP-disabled bridge; refuse to activate it"
    fi

    # Create bridge slave connection if it doesn't exist
    if ! safe_sudo nmcli con show "$slave_name" &>/dev/null; then
        log_info "Adding $BRIDGE_INTERFACE to bridge $BRIDGE_NAME..."
        safe_sudo nmcli con add type bridge-slave ifname "$BRIDGE_INTERFACE" master "$BRIDGE_NAME" con-name "$slave_name" ||
            error_exit "Failed to add $BRIDGE_INTERFACE to bridge $BRIDGE_NAME"
    elif ! networkmanager_bridge_profile_matches "$BRIDGE_INTERFACE"; then
        error_exit "Existing NetworkManager connection '$slave_name' does not attach $BRIDGE_INTERFACE to $BRIDGE_NAME; refuse to activate it"
    fi

    # Activate connections
    if ! safe_sudo nmcli con up "$BRIDGE_NAME" || ! safe_sudo nmcli con up "$slave_name"; then
        error_exit "Failed to activate bridge connections"
    fi

    # Wait and verify bridge is ready
    sleep 2
    if ! ip link show "$BRIDGE_NAME" | grep -q "state UP"; then
        error_exit "Bridge $BRIDGE_NAME is not in UP state"
    fi
}

# Setup libvirt with bridge networking
setup_libvirt() {
    # Enable and start libvirtd service
    manage_service "libvirtd" "enable"
    manage_service "libvirtd" "start"

    # Add current user to libvirt group
    add_user_to_group "$USER" "libvirt"

    if [[ $NETWORK_TYPE == "bridge" ]]; then
        [[ -n ${BRIDGE_INTERFACE:-} ]] || error_exit "Bridge network mode requires a selected host interface"
        log_info "Setting up Libvirt with bridge networking..."
        echo -e "${GREEN}🚀 Starting bridge configuration...${NC}"
        local network_name="bridge-network"
        local xml_file="/tmp/$network_name.xml"

        # First create the bridge connections if interface is provided
        log_info "Setting up bridge connections for network '$network_name'..."
        create_bridge_connections

        if safe_sudo virsh net-list --all | grep -q "$network_name"; then
            local network_xml
            network_xml=$(safe_sudo virsh net-dumpxml "$network_name")
            if ! grep -Eq "<forward mode=['\"]bridge['\"]" <<<"$network_xml" ||
                ! grep -Eq "<bridge name=['\"]${BRIDGE_NAME}['\"]" <<<"$network_xml"; then
                error_exit "Existing libvirt network '$network_name' is not attached to bridge $BRIDGE_NAME"
            fi
            # Ensure existing network is active and set to autostart
            safe_sudo virsh net-list | grep -q "$network_name.*active" ||
                safe_sudo virsh net-start "$network_name" 2>/dev/null
            safe_sudo virsh net-list --autostart | grep -q "$network_name" ||
                safe_sudo virsh net-autostart "$network_name" 2>/dev/null
            log_info "Bridge network '$network_name' is already configured and active"
        else
            # Create new bridge network
            log_info "Creating libvirt bridge network '$network_name'..."
            cat >"$xml_file" <<EOF
<network>
  <name>$network_name</name>
  <forward mode='bridge'/>
  <bridge name='$BRIDGE_NAME'/>
</network>
EOF

            if ! safe_sudo virsh net-define "$xml_file" ||
                ! safe_sudo virsh net-autostart "$network_name" ||
                ! safe_sudo virsh net-start "$network_name"; then
                error_exit "Failed to create bridge network '$network_name'"
            fi

            rm -f "$xml_file"
            log_info "Bridge network '$network_name' created and configured"
        fi
    elif [[ $NETWORK_TYPE == "nat" ]]; then
        local network_name="nat-200-network"
        local xml_file="/tmp/$network_name.xml"
        log_info "Ensuring libvirt NAT network '$network_name' exists..."

        if safe_sudo virsh net-list --all | grep -q "[[:space:]]${network_name}[[:space:]]"; then
            local network_xml
            network_xml=$(safe_sudo virsh net-dumpxml "$network_name")
            if ! grep -q "<ip address='192.168.200.1' netmask='255.255.255.0'>" <<<"$network_xml"; then
                error_exit "Existing libvirt network '$network_name' does not use 192.168.200.0/24"
            fi
            safe_sudo virsh net-list | grep -q "[[:space:]]${network_name}[[:space:]].*active" ||
                safe_sudo virsh net-start "$network_name"
            safe_sudo virsh net-list --autostart | grep -q "[[:space:]]${network_name}[[:space:]]" ||
                safe_sudo virsh net-autostart "$network_name"
        else
            cat >"$xml_file" <<EOF
<network>
  <name>$network_name</name>
  <forward mode='nat'/>
  <bridge name='virbr200' stp='on' delay='0'/>
  <ip address='192.168.200.1' netmask='255.255.255.0'>
    <dhcp>
      <range start='192.168.200.2' end='192.168.200.100'/>
    </dhcp>
  </ip>
</network>
EOF
            if ! safe_sudo virsh net-define "$xml_file" ||
                ! safe_sudo virsh net-autostart "$network_name" ||
                ! safe_sudo virsh net-start "$network_name"; then
                rm -f "$xml_file"
                error_exit "Failed to create libvirt NAT network '$network_name'"
            fi
            rm -f "$xml_file"
        fi
        log_info "Libvirt NAT network '$network_name' is active and configured"
    else
        error_exit "Unsupported VM network mode: $NETWORK_TYPE"
    fi

    log_info "Libvirt setup completed"
}

install_vagrant() {
    log_info "Installing Vagrant..."

    if command_exists vagrant; then
        log_info "Vagrant is already installed"
        return 0
    fi

    # Add HashiCorp repository
    if [ ! -f "/etc/yum.repos.d/hashicorp.repo" ]; then
        log_info "Adding HashiCorp YUM repository..."
        safe_sudo yum-config-manager --add-repo https://rpm.releases.hashicorp.com/RHEL/hashicorp.repo
    else
        log_info "HashiCorp repository is already configured"
    fi

    # Install Vagrant
    install_packages "vagrant"

    log_info "Vagrant installation completed"
}

install_vagrant_libvirt_plugin() {
    log_info "Installing Vagrant libvirt plugin..."

    # Enable EPEL repository
    log_info "Installing EPEL repository from network..."
    safe_sudo dnf install -y https://dl.fedoraproject.org/pub/epel/epel-release-latest-9.noarch.rpm || {
        log_error "Failed to install EPEL repository"
        error_exit "Failed to install EPEL repository"
    }

    # Enable CRB repository (skip for RHEL as it's handled in check_rhel_repositories)
    if ! is_rhel_system; then
        log_info "Enabling CRB repository..."
        safe_sudo dnf config-manager --set-enabled crb 2>/dev/null || {
            log_error "Failed to enable CRB repository"
            error_exit "Failed to enable CRB repository"
        }
    else
        log_info "Skipping CRB repository configuration for RHEL (handled in system requirements check)"
    fi

    if vagrant plugin list | grep -q "vagrant-libvirt"; then
        log_info "vagrant-libvirt plugin is already installed"
        vagrant plugin list
        return 0
    fi

    # Install plugin dependencies
    install_packages "$PLUGIN_DEPENDENCIES"

    # Configure proxy for plugin installation
    if [ -n "$HTTP_PROXY" ] || [ -n "$HTTPS_PROXY" ]; then
        log_info "Configuring proxy for vagrant plugin installation..."
        export BUNDLE_HTTP_PROXY="$HTTP_PROXY"
        export BUNDLE_HTTPS_PROXY="$HTTPS_PROXY"
        export GEM_HTTP_PROXY="$HTTP_PROXY"
        export GEM_HTTPS_PROXY="$HTTPS_PROXY"
    else
        log_info "No proxy configuration needed for vagrant plugin installation"
    fi

    # Plugin sources are remote and occasionally reset long-lived TLS
    # connections. Retry only the idempotent install command, with a bounded
    # wait, so a transient source failure does not abort an otherwise valid
    # host bootstrap.
    local max_attempts=3
    local retry_delay=5
    local attempt=1
    while [[ $attempt -le $max_attempts ]]; do
        log_info "Installing vagrant-libvirt plugin (attempt $attempt/$max_attempts)..."
        if vagrant plugin install vagrant-libvirt; then
            log_info "Vagrant libvirt plugin installation completed"
            return 0
        fi

        if [[ $attempt -eq $max_attempts ]]; then
            error_exit "Failed to install vagrant-libvirt plugin after $max_attempts attempts"
        fi

        log_warn "vagrant-libvirt plugin installation failed; retrying in ${retry_delay}s"
        sleep "$retry_delay"
        retry_delay=$((retry_delay * 2))
        attempt=$((attempt + 1))
    done

    return 1
}

setup_python_environment() {
    log_info "Setting up Python environment..."

    # Install pyenv if not present
    if ! command_exists pyenv; then
        install_pyenv
    else
        log_info "pyenv is already installed"
        setup_pyenv_environment
    fi

    # Install Python version
    if ! pyenv versions --bare | grep -q "$PYTHON_VERSION"; then
        log_info "Installing Python $PYTHON_VERSION using pyenv..."
        if ! update_pyenv_with_retry; then
            log_error "Failed to update pyenv"
            exit 1
        fi
        if ! install_python_with_retry; then
            log_error "Failed to install Python $PYTHON_VERSION using pyenv"
            exit 1
        fi
    else
        log_info "Python $PYTHON_VERSION is already installed"
    fi

    log_info "Python environment setup completed"
}

update_pyenv_with_retry() {
    local attempt=1
    local max_attempts=3
    local retry_delay=5

    while ((attempt <= max_attempts)); do
        log_info "Updating pyenv repositories (attempt ${attempt}/${max_attempts})..."
        if pyenv update; then
            return 0
        fi

        if ((attempt == max_attempts)); then
            break
        fi

        log_warn "pyenv update failed; retrying in ${retry_delay}s"
        sleep "$retry_delay"
        retry_delay=$((retry_delay * 2))
        attempt=$((attempt + 1))
    done

    return 1
}

install_python_with_retry() {
    local attempt=1
    local max_attempts=3
    local retry_delay=5

    while ((attempt <= max_attempts)); do
        log_info "Installing Python $PYTHON_VERSION using pyenv (attempt ${attempt}/${max_attempts})..."
        if pyenv install "$PYTHON_VERSION"; then
            return 0
        fi

        if ((attempt == max_attempts)); then
            break
        fi

        log_warn "Python $PYTHON_VERSION installation failed; retrying in ${retry_delay}s"
        sleep "$retry_delay"
        retry_delay=$((retry_delay * 2))
        attempt=$((attempt + 1))
    done

    return 1
}

install_pyenv() {
    # Declare local variables
    local curl_cmd
    local curl_options
    local temp_script
    local attempt=1
    local max_attempts=3
    local retry_delay=5

    log_info "Installing pyenv..."

    # Install pyenv dependencies
    install_packages "$PYENV_DEPENDENCIES"

    # Remove existing pyenv installation
    if [ -d "$HOME/.pyenv" ]; then
        log_info "Removing existing pyenv installation..."
        rm -rf "$HOME/.pyenv"
    fi

    # Install pyenv with error handling and proxy support
    log_info "Downloading and installing pyenv..."

    # Prepare curl command with proxy support
    curl_cmd="curl"
    curl_options="--fail --location --show-error --silent"

    # Add proxy configuration if available
    if [ -n "$HTTP_PROXY" ]; then
        log_info "Using HTTP proxy: $HTTP_PROXY"
        curl_options="$curl_options --proxy $HTTP_PROXY"
    fi

    # Add timeout and retry options
    curl_options="$curl_options --connect-timeout 30 --max-time 300 --retry 3 --retry-delay 5"

    # Download and execute pyenv installer with error handling
    # First download the script to a temporary file
    temp_script="$(mktemp)"
    if ! eval "$curl_cmd $curl_options https://pyenv.run -o '$temp_script'"; then
        rm -f "$temp_script"
        log_error "Failed to download pyenv installer script"
        log_error "This could be due to:"
        log_error "  1. Network connectivity issues"
        log_error "  2. Proxy configuration problems"
        log_error "  3. GitHub/raw.githubusercontent.com access restrictions"
        log_error "  4. Firewall blocking the connection"
        log_error ""
        log_error "Current proxy settings:"
        log_error "  HTTP_PROXY: ${HTTP_PROXY:-Not set}"
        log_error ""
        log_error "Troubleshooting steps:"
        log_error "  1. Check network connectivity: curl -I https://raw.githubusercontent.com"
        log_error "  2. Verify proxy settings if behind corporate firewall"
        log_error "  3. Try manual installation: git clone https://github.com/pyenv/pyenv.git ~/.pyenv"
        error_exit "pyenv installer download failed"
    fi

    # Execute the downloaded script with proxy environment variables
    log_info "Executing pyenv installer script..."

    while ((attempt <= max_attempts)); do
        log_info "Running pyenv installer (attempt ${attempt}/${max_attempts})..."
        if bash "$temp_script" && pyenv_installation_is_valid; then
            break
        fi

        # The upstream installer uses a curl-to-bash pipeline without pipefail,
        # so a failed download can still return success. Treat the installed
        # executables as part of the attempt's success condition.
        rm -rf "$HOME/.pyenv"
        if ((attempt == max_attempts)); then
            break
        fi

        log_warn "pyenv installer did not produce a valid installation; retrying in ${retry_delay}s"
        sleep "$retry_delay"
        retry_delay=$((retry_delay * 2))
        attempt=$((attempt + 1))
    done

    # Clean up temporary script file
    rm -f "$temp_script"

    # Verify pyenv installation
    if ! pyenv_installation_is_valid; then
        log_error "Failed to execute pyenv installer after ${max_attempts} attempts"
        log_error "This could be due to:"
        log_error "  1. Network connectivity issues during script execution"
        log_error "  2. Proxy configuration problems for git/curl operations in script"
        log_error "  3. Missing dependencies for pyenv installation"
        log_error "  4. Insufficient permissions"
        log_error ""
        log_error "Current proxy settings:"
        log_error "  HTTP_PROXY: ${HTTP_PROXY:-Not set}"
        log_error "  HTTPS_PROXY: ${HTTPS_PROXY:-Not set}"
        log_error "  NO_PROXY: ${NO_PROXY:-Not set}"
        log_error ""
        log_error "Troubleshooting steps:"
        log_error "  1. Check network connectivity: curl -I https://raw.githubusercontent.com"
        log_error "  2. Verify proxy settings if behind corporate firewall"
        log_error "  3. Try manual installation: git clone https://github.com/pyenv/pyenv.git ~/.pyenv"
        log_error "  4. Check system dependencies: git, curl, build tools"
        log_error "pyenv installation is incomplete after installation"
        error_exit "pyenv installation failed"
    fi

    # Configure shell environment
    setup_pyenv_environment

    log_info "pyenv installation completed successfully"
}

pyenv_installation_is_valid() {
    [ -x "$HOME/.pyenv/bin/pyenv" ] &&
        [ -x "$HOME/.pyenv/plugins/pyenv-update/bin/pyenv-update" ] &&
        [ -x "$HOME/.pyenv/plugins/pyenv-virtualenv/bin/pyenv-virtualenv" ]
}

setup_pyenv_environment() {
    # Declare local variables
    local shell_rc

    # Determine shell configuration file
    case "$SHELL" in
    "/bin/bash")
        shell_rc="$HOME/.bashrc"
        ;;
    "/bin/zsh" | */usr/bin/zsh)
        shell_rc="$HOME/.zshrc"
        ;;
    *)
        shell_rc="$HOME/.profile"
        ;;
    esac

    # Create shell config file if it doesn't exist
    if [ ! -f "$shell_rc" ]; then
        log_info "Creating shell config file: $shell_rc"
        touch "$shell_rc"
    fi

    # Configure pyenv environment variables
    if ! grep -q "PYENV_ROOT" "$shell_rc" 2>/dev/null; then
        log_info "Configuring pyenv environment variables in $shell_rc..."
        {
            echo "export PYENV_ROOT=\"\$HOME/.pyenv\""
            echo "export PATH=\"\$PYENV_ROOT/bin:\$PATH\""
            echo "eval \"\$(pyenv init --path)\""
        } >>"$shell_rc"
    else
        log_info "pyenv environment variables already configured in $shell_rc"
    fi

    # Export variables for current script
    export PYENV_ROOT="$HOME/.pyenv"
    export PATH="$PYENV_ROOT/bin:$PATH"
    eval "$(pyenv init --path)"
}

setup_virtual_environment() {
    local venv_name="kubespray-venv"

    log_info "Setting up Python virtual environment using pyenv..."

    # Change to kubespray directory
    cd "$KUBESPRAY_DIR" || {
        log_error "Failed to change directory to $KUBESPRAY_DIR"
        exit 1
    }

    # Check if virtual environment already exists
    if pyenv versions --bare | grep -q "$venv_name"; then
        log_info "Virtual environment '$venv_name' already exists"
    else
        log_info "Creating virtual environment: $venv_name"
        if ! pyenv virtualenv "$PYTHON_VERSION" "$venv_name"; then
            log_error "Failed to create virtual environment '$venv_name' with Python $PYTHON_VERSION"
            exit 1
        fi
        log_info "Virtual environment '$venv_name' created successfully"
    fi

    # Set local Python version to use the virtual environment
    log_info "Activating virtual environment..."
    if ! pyenv local "$venv_name"; then
        log_error "Failed to set local Python environment to '$venv_name'"
        exit 1
    fi

    # Upgrade pip
    pip_install_cmd="pip install"
    if [ -n "$PIP_PROXY" ]; then
        pip_install_cmd="$pip_install_cmd --proxy=$PIP_PROXY"
    fi

    log_info "Upgrading pip..."
    $pip_install_cmd --upgrade pip

    # Install dependencies
    if [ -f "$KUBESPRAY_DIR/requirements.txt" ]; then
        log_info "Installing Kubespray dependencies..."
        $pip_install_cmd -r "$KUBESPRAY_DIR/requirements.txt" || {
            log_error "Failed to install Kubespray dependencies"
            error_exit "requirements.txt installation failed"
        }
    else
        log_error "requirements.txt not found in $KUBESPRAY_DIR"
        error_exit "requirements.txt not found"
    fi

    log_info "Virtual environment setup completed"
}

# Calculate the fixed, tested VM resource plan for the requested topology.
calculate_cluster_resource_requirements() {
    local worker_nodes=$((G_NUM_INSTANCES - G_KUBE_MASTER_INSTANCES - G_UPM_CTL_INSTANCES))
    if [[ $worker_nodes -lt 0 ]]; then
        error_exit "VM count is smaller than the fixed control-plane and UPM node count"
    fi

    G_WORKER_NODES="$worker_nodes"
    PLANNED_TOTAL_CPUS=$((
        worker_nodes * G_VM_CPUS +
            G_KUBE_MASTER_INSTANCES * G_KUBE_MASTER_VM_CPUS +
            G_UPM_CTL_INSTANCES * G_UPM_CONTROL_PLANE_VM_CPUS
    ))
    PLANNED_TOTAL_MEMORY_MB=$((
        worker_nodes * G_VM_MEMORY +
            G_KUBE_MASTER_INSTANCES * G_KUBE_MASTER_VM_MEMORY +
            G_UPM_CTL_INSTANCES * G_UPM_CONTROL_PLANE_VM_MEMORY
    ))
}

# Refuse a new deployment that would consume nearly all available memory or use
# excessive CPU overcommit. Existing clusters reuse their installation-time
# resources because MemAvailable already reflects the running guests.
validate_cluster_resource_capacity() {
    if [[ $EXISTING_CLUSTER_CONFIGURATION_LOCKED == "true" ]]; then
        log_info "Existing cluster detected; preserving installation-time VM resources"
        return 0
    fi

    calculate_cluster_resource_requirements

    local memory_limit_mb=$((SYS_MEMORY_MB * 80 / 100))
    local cpu_limit=$((SYS_CPU_CORES * 3))
    if [[ $PLANNED_TOTAL_MEMORY_MB -gt $memory_limit_mb ]]; then
        local required_available_mb=$(((PLANNED_TOTAL_MEMORY_MB * 100 + 79) / 80))
        error_exit "Insufficient available memory for $G_NUM_INSTANCES VMs: plan requires ${PLANNED_TOTAL_MEMORY_MB}MB guest memory and at least ${required_available_mb}MB MemAvailable (20% host reserve), but ${SYS_MEMORY_MB}MB is available"
        return 1
    fi
    if [[ $PLANNED_TOTAL_CPUS -gt $cpu_limit ]]; then
        error_exit "Excessive CPU overcommit for $G_NUM_INSTANCES VMs: plan requires $PLANNED_TOTAL_CPUS vCPUs, limit is $cpu_limit (3x $SYS_CPU_CORES host CPUs)"
        return 1
    fi

    log_info "Cluster resource plan passed: ${PLANNED_TOTAL_CPUS} vCPUs, ${PLANNED_TOTAL_MEMORY_MB}MB guest memory"
}

# Function to configure bridge network settings interactively

configure_vagrant_config() {
    log_info "Configuring Vagrant config.rb ..."

    [[ ! -L $VAGRANT_CONF_DIR ]] || error_exit "Refusing symlink Vagrant config directory: $VAGRANT_CONF_DIR"
    [[ ! -e $VAGRANT_CONF_DIR || -d $VAGRANT_CONF_DIR ]] || error_exit "Vagrant config path is not a directory: $VAGRANT_CONF_DIR"
    [[ ! -L $VAGRANT_CONF_FILE ]] || error_exit "Refusing symlink Vagrant config target: $VAGRANT_CONF_FILE"
    [[ ! -e $VAGRANT_CONF_FILE || -f $VAGRANT_CONF_FILE ]] || error_exit "Vagrant config target is not a regular file: $VAGRANT_CONF_FILE"

    if [[ $EXISTING_CLUSTER_CONFIGURATION_LOCKED == "true" ]]; then
        [[ -f $VAGRANT_CONF_FILE ]] || error_exit "Existing cluster config file not found: $VAGRANT_CONF_FILE"
        log_info "Preserving existing cluster config.rb, including installation-time VM resources"
        return 0
    fi

    # Create vagrant directory if it doesn't exist
    if [ ! -d "$VAGRANT_CONF_DIR" ]; then
        log_info "Creating vagrant directory: $VAGRANT_CONF_DIR"
        mkdir -p "$VAGRANT_CONF_DIR"
    fi

    # Declare local variables
    local temp_file="${VAGRANT_CONF_FILE}.tmp"
    local template_file
    [[ ! -e $temp_file && ! -L $temp_file ]] || error_exit "Refusing existing Vagrant config temporary target: $temp_file"
    template_file="$SCRIPT_DIR/vagrant-config/${NETWORK_TYPE}_network-config.rb"

    # Copy template to config.rb
    log_info "Copying template to $VAGRANT_CONF_FILE"
    [[ -f $template_file && ! -L $template_file ]] || {
        log_error "Template file not found: $template_file"
        error_exit "Template file not found"
    }
    cp "$template_file" "$VAGRANT_CONF_FILE" || {
        log_error "Failed to copy template file to $VAGRANT_CONF_FILE"
        error_exit "Template file copy failed"
    }

    # Configure bridge network settings if using bridge network
    if [[ $NETWORK_TYPE == "bridge" ]]; then
        if [[ -n $BRIDGE_NETWORK_CONFIG ]]; then
            # Parse the bridge network configuration
            IFS='|' read -r bridge_interface subnet netmask gateway dns_server subnet_split4 <<<"$BRIDGE_NETWORK_CONFIG"

            # Validate that all parameters are non-empty
            if [[ -z $bridge_interface || -z $subnet || -z $netmask ||
                -z $gateway || -z $dns_server || -z $subnet_split4 ]]; then
                log_error "All network configuration parameters must be non-empty"
                log_error "Received: bridge_interface='$bridge_interface', subnet='$subnet', netmask='$netmask'"
                log_error "          gateway='$gateway', dns_server='$dns_server', subnet_split4='$subnet_split4'"
                error_exit "Invalid bridge network configuration parameters"
            fi

            log_info "Applying bridge network settings to configuration..."
            log_info "Bridge Interface: $bridge_interface, Subnet: $subnet, Gateway: $gateway, DNS: $dns_server"

            # Apply the configuration to the config file
            awk -v subnet="$subnet" \
                -v netmask="$netmask" \
                -v gateway="$gateway" \
                -v dns_server="$dns_server" \
                -v subnet_split4="$subnet_split4" \
                -v bridge_name="$BRIDGE_NAME" \
                -v bridge_host_interface="$bridge_interface" \
                '{
                if ($0 ~ /^\$subnet = /) {
                    print "$subnet = \"" subnet "\""
                } else if ($0 ~ /^\$netmask = /) {
                    print "$netmask = \"" netmask "\""
                } else if ($0 ~ /^\$gateway = /) {
                    print "$gateway = \"" gateway "\""
                } else if ($0 ~ /^\$dns_server = /) {
                    print "$dns_server = \"" dns_server "\""
                } else if ($0 ~ /^\$subnet_split4 = /) {
                    print "$subnet_split4 = " subnet_split4
                } else if ($0 ~ /^\$bridge_nic = /) {
                    print "$bridge_nic = \"" bridge_name "\""
                } else if ($0 ~ /^\$bridge_host_interface = /) {
                    print "$bridge_host_interface = \"" bridge_host_interface "\""
                } else {
                    print $0
                }
            }' "$VAGRANT_CONF_FILE" >"$temp_file"

            # Replace the original file
            if mv "$temp_file" "$VAGRANT_CONF_FILE"; then
                log_info "Bridge network configuration applied successfully to $VAGRANT_CONF_FILE"
            else
                log_error "Failed to apply configuration to $VAGRANT_CONF_FILE"
                error_exit "Failed to update Vagrant configuration file"
            fi
        else
            error_exit "Bridge network configuration not available. Please run configure_bridge_network_interactive first."
        fi
    elif [[ $NETWORK_TYPE == "nat" ]]; then
        # Update DNS server configuration in config.rb
        awk -v dns_server="$DNS_SERVER" '
        {
            if ($0 ~ /^\$dns_server = /) {
                print "$dns_server = \"" dns_server "\""
            } else {
                print $0
            }
        }' "$VAGRANT_CONF_FILE" >"$temp_file"

        # Replace the original file
        if mv "$temp_file" "$VAGRANT_CONF_FILE"; then
            log_info "DNS server configuration updated in config.rb"
        else
            log_error "Failed to update DNS server configuration in $VAGRANT_CONF_FILE"
            error_exit "Failed to update DNS server configuration"
        fi
    fi

    # Configure proxy settings when either proxy variable is set.
    if [[ -n $HTTP_PROXY || -n $HTTPS_PROXY ]]; then
        log_info "Configuring proxy settings in config.rb"

        # Use awk for safer text replacement
        awk -v http_proxy="$HTTP_PROXY" \
            -v https_proxy="$HTTPS_PROXY" \
            -v no_proxy="$NO_PROXY" \
            -v additional_no_proxy="$NO_PROXY" \
            '{
            if ($0 ~ /^# \$http_proxy = ""/) {
                print "$http_proxy = \"" http_proxy "\""
            } else if ($0 ~ /^# \$https_proxy = ""/) {
                print "$https_proxy = \"" https_proxy "\""
            } else if ($0 ~ /^# \$no_proxy = ""/) {
                print "$no_proxy = \"" no_proxy "\""
            } else if ($0 ~ /^# \$additional_no_proxy = ""/ && additional_no_proxy != "") {
                print "$additional_no_proxy = \"" additional_no_proxy "\""
            } else {
                print $0
            }
        }' "$VAGRANT_CONF_FILE" >"$temp_file"

        # Replace the original file
        if mv "$temp_file" "$VAGRANT_CONF_FILE"; then
            log_info "Proxy configuration completed:"
        else
            log_error "Failed to update proxy configuration in $VAGRANT_CONF_FILE"
            error_exit "Failed to update proxy configuration"
        fi
        log_info "  HTTP_PROXY: $HTTP_PROXY"
        log_info "  HTTPS_PROXY: $HTTPS_PROXY"
        log_info "  NO_PROXY: $NO_PROXY"
        log_info "  ADDITIONAL_NO_PROXY: $NO_PROXY"
    else
        log_info "No HTTP_PROXY or HTTPS_PROXY set, keeping proxy settings commented out"
    fi

    # Configure Kubernetes networking. VM networking (NAT/bridge) and the Kubernetes
    # CNI are independent settings and are written separately.
    awk -v network_plugin="$K8S_NETWORK_PLUGIN" \
        -v cilium_kpr="$CILIUM_KUBE_PROXY_REPLACEMENT" \
        -v cilium_lb="$CILIUM_LOAD_BALANCER_ENABLED" \
        -v cilium_pool_name="$CILIUM_LOAD_BALANCER_POOL_NAME" \
        -v cilium_lb_start="$CILIUM_LOAD_BALANCER_START" \
        -v cilium_lb_stop="$CILIUM_LOAD_BALANCER_STOP" \
        -v cilium_l2_interface="$CILIUM_L2_ANNOUNCEMENT_INTERFACE" '
        {
        if ($0 ~ /^\$network_plugin = /) {
            print "$network_plugin = \"" network_plugin "\""
        } else if ($0 ~ /^\$cilium_kube_proxy_replacement = /) {
            print "$cilium_kube_proxy_replacement = " cilium_kpr
        } else if ($0 ~ /^\$cilium_load_balancer_enabled = /) {
            print "$cilium_load_balancer_enabled = " cilium_lb
        } else if ($0 ~ /^\$cilium_load_balancer_pool_name = /) {
            print "$cilium_load_balancer_pool_name = \"" cilium_pool_name "\""
        } else if ($0 ~ /^\$cilium_load_balancer_start = /) {
            print "$cilium_load_balancer_start = \"" cilium_lb_start "\""
        } else if ($0 ~ /^\$cilium_load_balancer_stop = /) {
            print "$cilium_load_balancer_stop = \"" cilium_lb_stop "\""
        } else if ($0 ~ /^\$cilium_l2_announcement_interface = /) {
            print "$cilium_l2_announcement_interface = \"" cilium_l2_interface "\""
        } else {
            print $0
        }
    }' "$VAGRANT_CONF_FILE" >"$temp_file"

    if mv "$temp_file" "$VAGRANT_CONF_FILE"; then
        log_info "Kubernetes network configuration written to config.rb: CNI=$K8S_NETWORK_PLUGIN"
    else
        error_exit "Failed to update Kubernetes network configuration"
    fi

    # Write the fixed, validated resource profile and instance count.
    log_info "Writing validated VM resource profile to config.rb..."
    if ! awk -v vm_cpus="$G_VM_CPUS" \
        -v vm_memory="$G_VM_MEMORY" \
        -v num_instances="$G_NUM_INSTANCES" \
        '{
        if ($0 ~ /^[[:space:]]*#?[[:space:]]*\$vm_cpus[[:space:]]*=/) {
            print "$vm_cpus = " vm_cpus
            vm_cpus_written = 1
        } else if ($0 ~ /^[[:space:]]*#?[[:space:]]*\$vm_memory[[:space:]]*=/) {
            print "$vm_memory = " vm_memory
            vm_memory_written = 1
        } else if ($0 ~ /^[[:space:]]*\$num_instances[[:space:]]*=/) {
            print "$num_instances = " num_instances
            num_instances_written = 1
        } else {
            print $0
        }
        }
        END {
            if (!vm_cpus_written || !vm_memory_written || !num_instances_written) {
                exit 1
            }
        }' "$VAGRANT_CONF_FILE" >"$temp_file"; then
        rm -f "$temp_file"
        error_exit "VM resource keys are missing from $VAGRANT_CONF_FILE"
    fi

    # Replace the original file
    if mv "$temp_file" "$VAGRANT_CONF_FILE"; then
        local written_instances
        local written_cpus
        local written_memory
        written_instances=$(sed -nE 's/^\$num_instances[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        written_cpus=$(sed -nE 's/^\$vm_cpus[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        written_memory=$(sed -nE 's/^\$vm_memory[[:space:]]*=[[:space:]]*([0-9]+).*/\1/p' "$VAGRANT_CONF_FILE" | head -1)
        if [[ $written_instances != "$G_NUM_INSTANCES" || $written_cpus != "$G_VM_CPUS" || $written_memory != "$G_VM_MEMORY" ]]; then
            error_exit "Generated VM resources do not match the validated plan"
        fi
        log_info "VM configuration written to config.rb: Instances=$G_NUM_INSTANCES, CPUs=$G_VM_CPUS, Memory=${G_VM_MEMORY}MB"
        log_info "Vagrant config.rb configuration completed: $VAGRANT_CONF_FILE"
    else
        log_error "Failed to update VM configuration in $VAGRANT_CONF_FILE"
        error_exit "Failed to update VM configuration"
    fi
}

setup_kubespray_project() {
    log_info "Setting up Kubespray project..."
    [[ ! -L $KUBESPRAY_DIR ]] || error_exit "Refusing symlink Kubespray workspace: $KUBESPRAY_DIR"
    [[ ! -e $KUBESPRAY_DIR || -d $KUBESPRAY_DIR ]] || error_exit "Kubespray workspace path is not a directory: $KUBESPRAY_DIR"

    # Check if KUBESPRAY_DIR already exists
    if [ -d "$KUBESPRAY_DIR" ]; then
        log_info "Kubespray directory already exists, updating..."
        cd "$KUBESPRAY_DIR"
        if ! git pull; then
            log_error "Failed to update Kubespray repository"
            error_exit "Kubespray repository update failed"
        fi
    else
        # Configure git proxy and clone repository
        configure_git_proxy

        log_info "Cloning Kubespray repository..."
        if ! git clone "$KUBESPRAY_REPO_URL" "$KUBESPRAY_DIR"; then
            log_error "Failed to clone Kubespray repository"
            error_exit "Kubespray repository clone failed"
        fi
    fi

    [[ -d $KUBESPRAY_DIR && ! -L $KUBESPRAY_DIR ]] || error_exit "Kubespray clone did not produce a real workspace directory: $KUBESPRAY_DIR"

    # Set up Python environment for project
    cd "$KUBESPRAY_DIR"
    pyenv local "$PYTHON_VERSION"

    # Create and activate virtual environment
    setup_virtual_environment

    # Configure Vagrant config.rb
    configure_vagrant_config

    # Install the deployment assets from the verified companion, never from the
    # mutable repository checkout that supplies the Kubespray base code.
    log_info "Installing packaged deployment assets..."
    local source_vagrantfile="$SCRIPT_DIR/Vagrantfile"
    local source_upm_setup="$SCRIPT_DIR/upm_setup.sh"
    local target_upm_setup="$KUBESPRAY_DIR/vagrant_setup_scripts/upm_setup.sh"
    [[ -f $source_vagrantfile && ! -L $source_vagrantfile ]] || error_exit "Packaged Vagrantfile not found: $source_vagrantfile"
    [[ -f $source_upm_setup && ! -L $source_upm_setup ]] || error_exit "Packaged upm_setup.sh not found: $source_upm_setup"
    [[ ! -L $VAGRANTFILE_PATH ]] || error_exit "Refusing symlink Vagrantfile target: $VAGRANTFILE_PATH"
    [[ ! -e $VAGRANTFILE_PATH || -f $VAGRANTFILE_PATH ]] || error_exit "Vagrantfile target is not a regular file: $VAGRANTFILE_PATH"
    [[ ! -L $KUBESPRAY_DIR/vagrant_setup_scripts ]] || error_exit "Refusing symlink deployment asset directory: $KUBESPRAY_DIR/vagrant_setup_scripts"
    [[ ! -e $KUBESPRAY_DIR/vagrant_setup_scripts || -d $KUBESPRAY_DIR/vagrant_setup_scripts ]] || error_exit "Deployment asset path is not a directory: $KUBESPRAY_DIR/vagrant_setup_scripts"
    mkdir -p "$KUBESPRAY_DIR/vagrant_setup_scripts"
    [[ ! -L $target_upm_setup ]] || error_exit "Refusing symlink upm_setup.sh target: $target_upm_setup"
    [[ ! -e $target_upm_setup || -f $target_upm_setup ]] || error_exit "upm_setup.sh target is not a regular file: $target_upm_setup"
    cp "$source_vagrantfile" "$VAGRANTFILE_PATH" || error_exit "Vagrantfile replacement failed"
    chmod 0644 "$VAGRANTFILE_PATH" || error_exit "Vagrantfile mode update failed"
    cmp -s "$source_vagrantfile" "$VAGRANTFILE_PATH" || error_exit "Vagrantfile content readback failed"
    [[ $(read_file_mode "$VAGRANTFILE_PATH") == "644" ]] || error_exit "Vagrantfile mode readback failed"
    cp "$source_upm_setup" "$target_upm_setup" || error_exit "upm_setup.sh replacement failed"
    chmod 0755 "$target_upm_setup" || error_exit "upm_setup.sh mode update failed"
    cmp -s "$source_upm_setup" "$target_upm_setup" || error_exit "upm_setup.sh content readback failed"
    [[ $(read_file_mode "$target_upm_setup") == "755" ]] || error_exit "upm_setup.sh mode readback failed"
    log_info "Packaged Vagrantfile and upm_setup.sh installed successfully"

    log_info "Kubespray project setup completed"
}

#######################################
# Extract Vagrant configuration variables and set as globals
#######################################
extract_vagrant_config_variables() {
    if [[ ! -f $VAGRANT_CONF_FILE ]]; then
        error_exit "Config file not found: $VAGRANT_CONF_FILE"
    fi

    log_info "Extracting Vagrant configuration variables from: $VAGRANT_CONF_FILE"

    # Extract configuration values from config.rb and set as global variables
    G_NUM_INSTANCES=$(grep "^\$num_instances\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_KUBE_MASTER_INSTANCES=$(grep "^\$kube_master_instances\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_UPM_CTL_INSTANCES=$(grep "^\$upm_ctl_instances\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_VM_CPUS=$(grep "^\$vm_cpus\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_VM_MEMORY=$(grep "^\$vm_memory\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_KUBE_MASTER_VM_CPUS=$(grep "^\$kube_master_vm_cpus\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_KUBE_MASTER_VM_MEMORY=$(grep "^\$kube_master_vm_memory\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_UPM_CONTROL_PLANE_VM_CPUS=$(grep "^\$upm_control_plane_vm_cpus\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_UPM_CONTROL_PLANE_VM_MEMORY=$(grep "^\$upm_control_plane_vm_memory\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_KUBE_VERSION=$(grep "^\$kube_version\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/')
    G_OS=$(grep "^\$os\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/')
    G_NETWORK_PLUGIN=$(grep "^\$network_plugin\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/')
    G_INSTANCE_NAME_PREFIX=$(grep "^\$instance_name_prefix\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/')
    G_SUBNET_SPLIT4=$(grep "^\$subnet_split4\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*([0-9]+).*/\1/')
    G_DNS_SERVER=$(grep "^\$dns_server\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/')

    local resource_value
    for resource_value in \
        "$G_NUM_INSTANCES" "$G_KUBE_MASTER_INSTANCES" "$G_UPM_CTL_INSTANCES" \
        "$G_VM_CPUS" "$G_VM_MEMORY" "$G_KUBE_MASTER_VM_CPUS" \
        "$G_KUBE_MASTER_VM_MEMORY" "$G_UPM_CONTROL_PLANE_VM_CPUS" \
        "$G_UPM_CONTROL_PLANE_VM_MEMORY"; do
        [[ $resource_value =~ ^[1-9][0-9]*$ ]] || error_exit "Invalid or missing VM resource value in $VAGRANT_CONF_FILE"
    done

    # Extract network-specific variables based on network type
    if [[ $NETWORK_TYPE == "bridge" ]]; then
        G_SUBNET=$(grep "^\$subnet\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/' || echo "")
        G_NETMASK=$(grep "^\$netmask\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/' || echo "")
        G_GATEWAY=$(grep "^\$gateway\s*=" "$VAGRANT_CONF_FILE" | sed -E 's/.*[[:space:]]*=[[:space:]]*"([^"]*)".*/\1/' || echo "")
    else
        G_SUBNET="192.168.200"
        G_NETMASK="255.255.255.0"
        G_GATEWAY="192.168.200.1"
    fi

    # Calculate derived values
    G_WORKER_NODES=$((G_NUM_INSTANCES - G_KUBE_MASTER_INSTANCES - G_UPM_CTL_INSTANCES))
    if [[ $G_WORKER_NODES -lt 0 ]]; then
        G_WORKER_NODES=0
    fi

    log_info "Vagrant configuration variables extracted successfully"
    return 0
}

#######################################
# Parse and display Vagrant configuration
#######################################
parse_vagrant_config() {
    log_info "Parsing Vagrant configuration"

    # Calculate total resources
    local total_cpus
    total_cpus=$((G_WORKER_NODES * G_VM_CPUS + G_KUBE_MASTER_INSTANCES * G_KUBE_MASTER_VM_CPUS + G_UPM_CTL_INSTANCES * G_UPM_CONTROL_PLANE_VM_CPUS))
    local total_memory_mb
    total_memory_mb=$((G_WORKER_NODES * G_VM_MEMORY + G_KUBE_MASTER_INSTANCES * G_KUBE_MASTER_VM_MEMORY + G_UPM_CTL_INSTANCES * G_UPM_CONTROL_PLANE_VM_MEMORY))
    local total_memory_gb
    total_memory_gb=$((total_memory_mb / 1024))

    echo -e "\n${GREEN}🎯 Kubernetes Cluster Configuration${NC}\n"

    echo -e "${WHITE}📋 Cluster:${NC}"
    echo -e "   ${GREEN}•${NC} Kubernetes: ${CYAN}$G_KUBE_VERSION${NC}"
    echo -e "   ${GREEN}•${NC} OS: ${CYAN}$G_OS${NC}"
    echo -e "   ${GREEN}•${NC} Network Plugin: ${CYAN}$G_NETWORK_PLUGIN${NC}"
    if [[ $G_NETWORK_PLUGIN == "cilium" ]]; then
        echo -e "   ${GREEN}•${NC} kube-proxy Replacement: ${CYAN}$CILIUM_KUBE_PROXY_REPLACEMENT${NC}"
        echo -e "   ${GREEN}•${NC} Cilium LoadBalancer: ${CYAN}$CILIUM_LOAD_BALANCER_ENABLED${NC}"
        if [[ $CILIUM_LOAD_BALANCER_ENABLED == "true" ]]; then
            echo -e "   ${GREEN}•${NC} LoadBalancer Pool: ${CYAN}$CILIUM_LOAD_BALANCER_START-$CILIUM_LOAD_BALANCER_STOP${NC}"
            echo -e "   ${GREEN}•${NC} L2 Interface: ${CYAN}$CILIUM_L2_ANNOUNCEMENT_INTERFACE${NC}"
        fi
    fi
    echo -e "   ${GREEN}•${NC} Prefix: ${CYAN}$G_INSTANCE_NAME_PREFIX${NC}\n"

    echo -e "${WHITE}🖥️  Nodes:${NC}"
    echo -e "   ${GREEN}•${NC} Masters: ${WHITE}$G_KUBE_MASTER_INSTANCES${NC} × ${CYAN}${G_KUBE_MASTER_VM_CPUS}C/$((G_KUBE_MASTER_VM_MEMORY / 1024))GB${NC}"
    echo -e "   ${GREEN}•${NC} Workers: ${WHITE}$G_WORKER_NODES${NC} × ${CYAN}${G_VM_CPUS}C/$((G_VM_MEMORY / 1024))GB${NC}"
    echo -e "   ${GREEN}•${NC} UPM Control: ${WHITE}$G_UPM_CTL_INSTANCES${NC} × ${CYAN}${G_UPM_CONTROL_PLANE_VM_CPUS}C/$((G_UPM_CONTROL_PLANE_VM_MEMORY / 1024))GB${NC}\n"

    # Display network configuration
    echo -e "${WHITE}🌐 Network Configuration:${NC}"
    echo -e "   ${GREEN}•${NC} Type: ${CYAN}$NETWORK_TYPE${NC}"

    if [[ $NETWORK_TYPE == "bridge" ]]; then
        # BRIDGE_NETWORK information:
        echo -e "   ${GREEN}•${NC} Mode: ${CYAN}Bridge Network${NC}"
        echo -e "${GREEN}✅ Network configuration summary:${NC}"
        echo -e "${GREEN}   ├─ Starting IP:${NC} ${CYAN}$G_SUBNET.${G_SUBNET_SPLIT4}+${NC}"
        echo -e "${GREEN}   ├─ Netmask:${NC} ${WHITE}$G_NETMASK${NC}"
        echo -e "${GREEN}   ├─ Gateway:${NC} ${WHITE}$G_GATEWAY${NC}"
        echo -e "${GREEN}   ├─ DNS Server:${NC} ${WHITE}$G_DNS_SERVER${NC}"
        echo -e "${GREEN}   └─ Bridge Interface:${NC} ${WHITE}$BRIDGE_INTERFACE${NC}"
    else
        # NAT_NETWORK information:
        echo -e "   ${GREEN}•${NC} Mode: ${CYAN}NAT Network${NC}"
        echo -e "   ${GREEN}•${NC} Subnet: ${CYAN}192.168.200.0${NC}"
        echo -e "   ${GREEN}•${NC} Netmask: ${CYAN}255.255.255.0${NC}"
        echo -e "   ${GREEN}•${NC} DNS: ${CYAN}$G_DNS_SERVER${NC}"
    fi

    # Show VM IP address preview
    echo -e "\n${YELLOW}🖥️  Virtual Machine IP Address Preview${NC}"
    echo -e "${WHITE}The following VMs will be created with these IP addresses:${NC}\n"

    # Display VM preview
    for ((i = 1; i <= G_NUM_INSTANCES; i++)); do
        local vm_ip
        vm_ip="$G_SUBNET.$((G_SUBNET_SPLIT4 + i))"
        local vm_name="${G_INSTANCE_NAME_PREFIX}-${i}"
        if [[ $i -eq 1 ]]; then
            echo -e "${GREEN}   ├─ VM $i:${NC} ${WHITE}$vm_name${NC} → ${CYAN}$vm_ip${NC} ${YELLOW}(Master Node)${NC}"
        else
            echo -e "${GREEN}   ├─ VM $i:${NC} ${WHITE}$vm_name${NC} → ${CYAN}$vm_ip${NC} (Worker Node)"
        fi
    done
    echo -e "${GREEN}   └─ Total:${NC} ${WHITE}$G_NUM_INSTANCES VMs${NC} from ${CYAN}$G_SUBNET.$((G_SUBNET_SPLIT4 + 1))${NC} to ${CYAN}$G_SUBNET.$((G_SUBNET_SPLIT4 + G_NUM_INSTANCES))${NC}"

    echo -e "\n${WHITE}📊 Total Resources:${NC}"
    echo -e "   ${GREEN}•${NC} Nodes: ${WHITE}$G_NUM_INSTANCES${NC}"
    echo -e "   ${GREEN}•${NC} CPUs: ${RED}$total_cpus${NC} cores"
    echo -e "   ${GREEN}•${NC} Memory: ${RED}${total_memory_gb}GB${NC}\n"

    echo -e "${WHITE}⚙️  Config: ${CYAN}$VAGRANT_CONF_FILE${NC}"

    return 0
}

#######################################
# Show setup confirmation and proceed with installation
#######################################
show_setup_confirmation() {
    # Installation Preview Mode
    echo -e "\n${GREEN}🚀 Kubespray Libvirt Environment Setup${NC}\n"

    # Key Components
    echo -e "${WHITE}📦 Will Install:${NC}"
    echo -e "   ${GREEN}•${NC} Virtualization: ${CYAN}libvirt + QEMU/KVM${NC}"
    echo -e "   ${GREEN}•${NC} Container: ${CYAN}Vagrant 2.4.7 + libvirt plugin${NC}"
    echo -e "   ${GREEN}•${NC} Python: ${CYAN}pyenv + Python $PYTHON_VERSION${NC}\n"

    # Network Configuration
    echo -e "${WHITE}🌐 Network Setup:${NC}"
    if [[ -n ${BRIDGE_INTERFACE:-} ]]; then
        echo -e "   ${GREEN}•${NC} Bridge: ${CYAN}$BRIDGE_NAME (using interface: ${YELLOW}$BRIDGE_INTERFACE${NC})"
    else
        echo -e "   ${YELLOW}•${NC} Bridge: ${YELLOW}Not configured${NC}"
        echo -e "   ${GREEN}•${NC} NAT: ${CYAN}192.168.200.0/24${NC} (DHCP: Enabled)"
        echo -e "   ${GREEN}•${NC} DNS: ${CYAN}${DNS_SERVER}${NC}"
    fi
    echo -e "   ${GREEN}•${NC} Kubernetes CNI: ${CYAN}${K8S_NETWORK_PLUGIN}${NC}"
    if [[ $K8S_NETWORK_PLUGIN == "cilium" ]]; then
        echo -e "   ${GREEN}•${NC} kube-proxy Replacement: ${CYAN}${CILIUM_KUBE_PROXY_REPLACEMENT}${NC}"
        if [[ $CILIUM_LOAD_BALANCER_ENABLED == "true" ]]; then
            echo -e "   ${GREEN}•${NC} Cilium LB Pool: ${CYAN}${CILIUM_LOAD_BALANCER_START}-${CILIUM_LOAD_BALANCER_STOP}${NC}"
            echo -e "   ${GREEN}•${NC} Cilium L2 Interface: ${CYAN}${CILIUM_L2_ANNOUNCEMENT_INTERFACE}${NC}"
        fi
    fi

    # Proxy Configuration
    if [[ -n ${HTTP_PROXY:-} || -n ${HTTPS_PROXY:-} ]]; then
        if [[ -n ${HTTP_PROXY:-} ]]; then
            echo -e "   ${GREEN}•${NC} HTTP Proxy: ${CYAN}${HTTP_PROXY}${NC}"
        fi
        if [[ -n ${HTTPS_PROXY:-} && ${HTTPS_PROXY} != "${HTTP_PROXY:-}" ]]; then
            echo -e "   ${GREEN}•${NC} HTTPS Proxy: ${CYAN}${HTTPS_PROXY}${NC}"
        fi
        if [[ -n ${NO_PROXY:-} ]]; then
            echo -e "   ${GREEN}•${NC} No Proxy: ${CYAN}${NO_PROXY}${NC}"
        fi
    else
        echo -e "   ${YELLOW}•${NC} Proxy: ${YELLOW}Not configured${NC}"
    fi
    echo

    # Critical Changes
    echo -e "${YELLOW}⚠️  System Changes:${NC}"
    echo -e "   ${RED}•${NC} Security: ${RED}Firewall & SELinux disabled${NC}"
    echo -e "   ${GREEN}•${NC} Services: ${GREEN}libvirtd enabled${NC}"
    echo -e "   ${GREEN}•${NC} User: ${GREEN}Added to libvirt group${NC}\n"

    # Time & Resources
    echo -e "${CYAN}⏱️  Estimates: ${YELLOW}15-25 min, ~1GB download, ~5GB disk${NC}"
    # Important Notes
    echo -e "${RED}⚠️  Requirements: sudo access, stable internet${NC}\n"

    # Confirmation prompt for setup
    if prompt_yes_no "Do you want to proceed with the installation?"; then
        echo -e "\n${GREEN}✅ Installation confirmed. Proceeding...${NC}\n"
        log_info "User confirmed installation. Starting setup process..."
        return 0
    else
        echo -e "\n${RED}❌ Installation cancelled by user.${NC}\n"
        log_info "Installation cancelled by user"
        exit 0
    fi
}

#######################################
# Configure containerd registries and authentication
#######################################
configure_containerd_registries() {
    log_info "Configuring containerd registries and authentication..."

    local containerd_config_file
    containerd_config_file="${SCRIPT_DIR}/containerd.yml"
    local target_containerd_file="${KUBESPRAY_DIR}/inventory/sample/group_vars/all/containerd.yml"

    # Check if local containerd config file exists
    if [[ ! -f $containerd_config_file ]]; then
        log_info "Local containerd config file not found: $containerd_config_file"
        log_info "Skipping containerd registry configuration"
        return 0
    fi

    echo -e "${YELLOW}🔧 Found local containerd configuration file: ${CYAN}$containerd_config_file${NC}"

    # Check if target containerd.yml exists
    if [[ ! -f $target_containerd_file ]]; then
        log_error "Target containerd.yml not found: $target_containerd_file"
        return 1
    fi

    # Check if target file is a symbolic link and remove it
    if [[ -L $target_containerd_file ]]; then
        log_info "Target file is a symbolic link, removing it: $target_containerd_file"
        if rm "$target_containerd_file"; then
            log_info "Successfully removed symbolic link: $target_containerd_file"
        else
            log_error "Failed to remove symbolic link: $target_containerd_file"
            return 1
        fi
    else
        # Create backup of original containerd.yml if it's a regular file
        local backup_file
        backup_file="${SCRIPT_DIR}/containerd.yml.backup.$(date +%Y%m%d_%H%M%S)"
        if cp "$target_containerd_file" "$backup_file"; then
            log_info "Created backup: $backup_file"
        else
            log_error "Failed to create backup of containerd.yml"
            return 1
        fi
    fi
    echo -e "${YELLOW}📝 Overwriting containerd configuration...${NC}"

    # Overwrite target file with local configuration
    if cp "$containerd_config_file" "$target_containerd_file"; then
        echo -e "${GREEN}✅ Successfully overwritten containerd configuration${NC}"
        log_info "Containerd configuration overwritten from $containerd_config_file to $target_containerd_file"
    else
        log_error "Failed to overwrite containerd configuration"
        return 1
    fi

    return 0
}

configure_cilium_load_balancer() {
    if [[ $K8S_NETWORK_PLUGIN != "cilium" || $CILIUM_LOAD_BALANCER_ENABLED != "true" ]]; then
        return 0
    fi

    log_info "Configuring Cilium L2 announcement policy..."

    if ! "$KUBECTL" wait --for=condition=established --timeout=120s \
        crd/ciliumloadbalancerippools.cilium.io; then
        error_exit "CiliumLoadBalancerIPPool CRD is not ready"
    fi
    if ! "$KUBECTL" wait --for=condition=established --timeout=120s \
        crd/ciliuml2announcementpolicies.cilium.io; then
        error_exit "CiliumL2AnnouncementPolicy CRD is not ready"
    fi

    if ! "$KUBECTL" get ciliumloadbalancerippool "$CILIUM_LOAD_BALANCER_POOL_NAME" >/dev/null 2>&1; then
        error_exit "Cilium LoadBalancer pool '$CILIUM_LOAD_BALANCER_POOL_NAME' was not created by Kubespray"
    fi

    local node_data
    node_data=$("$KUBECTL" get nodes -o jsonpath='{range .items[*]}{.metadata.name}{"|"}{.status.addresses[?(@.type=="InternalIP")].address}{"\n"}{end}')
    local node_name
    local node_ip
    while IFS='|' read -r node_name node_ip; do
        [[ -n $node_name && -n $node_ip ]] || continue
        if ! vagrant ssh "$node_name" -c \
            "ip -o -4 addr show dev '$CILIUM_L2_ANNOUNCEMENT_INTERFACE' | grep -F '$node_ip/'" >/dev/null 2>&1; then
            log_error "Node $node_name does not have InternalIP $node_ip on interface $CILIUM_L2_ANNOUNCEMENT_INTERFACE"
            log_error "Inspect the guest with: vagrant ssh $node_name -c 'ip -br addr'"
            error_exit "Cilium L2 announcement interface validation failed"
        fi
    done <<<"$node_data"

    local interface_pattern="${CILIUM_L2_ANNOUNCEMENT_INTERFACE//./[.]}"
    if ! "$KUBECTL" apply -f - <<EOF
apiVersion: cilium.io/v2alpha1
kind: CiliumL2AnnouncementPolicy
metadata:
  name: ${CILIUM_L2_ANNOUNCEMENT_POLICY_NAME}
spec:
  serviceSelector: {}
  nodeSelector: {}
  interfaces:
    - "^${interface_pattern}$"
  externalIPs: false
  loadBalancerIPs: true
EOF
    then
        error_exit "Failed to apply Cilium L2 announcement policy"
    fi

    "$KUBECTL" get ciliumloadbalancerippool "$CILIUM_LOAD_BALANCER_POOL_NAME"
    "$KUBECTL" get ciliuml2announcementpolicy "$CILIUM_L2_ANNOUNCEMENT_POLICY_NAME"
    log_info "Cilium LoadBalancer IPAM and L2 announcement policy configured successfully"
}

destroy_existing_vagrant_environment() {
    log_info "Destroying the existing Vagrant environment..."

    if [[ -d .vagrant ]] && ! vagrant destroy -f; then
        log_warn "vagrant destroy did not remove every VM; using libvirt cleanup for residual domains"
    fi

    local residual_vms
    residual_vms=$(find_existing_libvirt_cluster_vms "$G_INSTANCE_NAME_PREFIX" || true)
    local vm_name
    while IFS= read -r vm_name; do
        [[ -n $vm_name ]] || continue
        log_warn "Removing residual libvirt domain: $vm_name"
        safe_sudo virsh -c qemu:///system destroy "$vm_name" >/dev/null 2>&1 || true
        safe_sudo virsh -c qemu:///system undefine "$vm_name" --remove-all-storage >/dev/null 2>&1 ||
            error_exit "Failed to remove residual libvirt domain $vm_name"
    done <<<"$residual_vms"

    rm -rf .vagrant/machines
    vagrant global-status --prune >/dev/null 2>&1 || true

    if find_existing_libvirt_cluster_vms "$G_INSTANCE_NAME_PREFIX" >/dev/null 2>&1; then
        error_exit "Kubespray libvirt domains remain after cleanup"
    fi
    log_info "Existing Vagrant environment removed successfully"
}

#######################################
# Create VM And Deploy Kubernetes Cluster
#######################################
vagrant_and_run_kubespray() {
    log_info "Starting VM creation and Kubespray deployment"
    # Use global variables extracted from config
    extract_vagrant_config_variables

    # Parse and display configuration
    if ! parse_vagrant_config; then
        log_error "Failed to parse Vagrant configuration"
        return 1
    fi

    echo -e "\n${GREEN}🚀 Ready to Deploy Kubernetes Cluster${NC}"

    # Deployment Commands
    echo -e "\n${WHITE}📋 Commands to Execute:${NC}"
    echo -e "   ${GREEN}1.${NC} ${CYAN}cd $KUBESPRAY_DIR${NC}"
    echo -e "   ${GREEN}3.${NC} ${CYAN}vagrant up --provider=libvirt --no-parallel${NC}"

    # Time Estimate
    echo -e "\n${YELLOW}⏱️  Estimated time: 20-30 minutes${NC}"

    # Confirmation prompt for deployment
    if prompt_yes_no "Continue with deployment?"; then
        echo -e "\n${GREEN}🚀 Starting Kubernetes cluster deployment...${NC}"
        echo -e "\n${YELLOW}⚙️  Starting Vagrant deployment (this may take 15-30 minutes)...${NC}\n"

        # Change to kubespray directory
        echo -e "${YELLOW}📁 Changing to kubespray directory...${NC}"
        cd "$KUBESPRAY_DIR" || error_exit "Failed to change to kubespray directory: $KUBESPRAY_DIR"

        # Configure containerd registries before deployment
        configure_containerd_registries

        # Check vagrant box existence
        # Get Box Name
        local box_name
        # Try to extract box name from Vagrantfile SUPPORTED_OS configuration
        if [[ -f ${VAGRANTFILE_PATH} ]]; then
            # Extract the SUPPORTED_OS hash and find the box name for the given OS
            local supported_os_section
            supported_os_section=$(awk '/SUPPORTED_OS[[:space:]]*=[[:space:]]*{/,/^}/' "${VAGRANTFILE_PATH}" 2>/dev/null)

            if [[ -n $supported_os_section ]]; then
                # Look for the OS entry and extract the box name
                # Format: "rockylinux9" => {box: "rockylinux/9", user: "vagrant"},
                box_name=$(echo "$supported_os_section" | grep "\"$G_OS\"" | grep -o 'box: "[^"]*"' | cut -d'"' -f2 | head -n1)
            else
                log_error "Could not extract box name for OS '$G_OS' from $VAGRANTFILE_PATH"
                error_exit "Failed to extract box name"
            fi
        else
            log_error "Could not find $VAGRANTFILE_PATH"
            error_exit "Failed to find Vagrant configuration file"
        fi

        # Check vagrant box existence with retry mechanism
        echo -e "${YELLOW}🔍 Checking for Vagrant box...${NC}"
        if ! vagrant box list | grep -q "$box_name"; then
            echo -e "${RED}❌ Box not found.${NC}"
            echo -e "${YELLOW}🔄 Adding box with retry mechanism...${NC}"

            local max_retries=3
            local retry_delay=30
            local attempt=1
            local success=false

            while [[ $attempt -le $max_retries ]]; do
                echo -e "${YELLOW}📦 Attempt $attempt/$max_retries: Adding Vagrant box '$box_name'...${NC}"

                if vagrant box add --name "$box_name" "$box_name" --provider libvirt; then
                    echo -e "${GREEN}✅ Successfully added Vagrant box '$box_name'${NC}"
                    success=true
                    break
                else
                    echo -e "${RED}❌ Failed to add Vagrant box (attempt $attempt/$max_retries)${NC}"

                    if [[ $attempt -lt $max_retries ]]; then
                        echo -e "${YELLOW}⏳ Waiting ${retry_delay}s before retry...${NC}"
                        sleep $retry_delay
                        # Increase delay for next attempt (exponential backoff)
                        retry_delay=$((retry_delay * 2))
                    fi
                fi

                ((attempt++))
            done

            if [[ $success != "true" ]]; then
                echo -e "${RED}💥 Failed to add Vagrant box '$box_name' after $max_retries attempts${NC}"
                echo -e "${YELLOW}💡 Troubleshooting suggestions:${NC}"
                echo -e "   ${YELLOW}•${NC} Check internet connection"
                echo -e "   ${YELLOW}•${NC} Verify box name: $box_name"
                echo -e "   ${YELLOW}•${NC} Try manual addition: ${CYAN}vagrant box add $box_name${NC}"
                echo -e "   ${YELLOW}•${NC} Check Vagrant Cloud status: ${CYAN}https://app.vagrantup.com/bento${NC}"
                error_exit "Failed to add Vagrant box: $box_name"
            fi
        else
            echo -e "${GREEN}✅ Box found.${NC}"
        fi

        # Check for existing VMs and handle them intelligently
        echo -e "${YELLOW}🔍 Checking for existing virtual machines...${NC}"
        local vm_status
        # Check for VMs belonging to this Kubespray Vagrant project. libvirt
        # provider names may contain separators between the project and VM name.
        vm_status=$(sudo virsh list --all 2>/dev/null | grep -E "kubespray.*${G_INSTANCE_NAME_PREFIX}.*[0-9]+" || true)

        if [[ -n $vm_status ]]; then
            echo -e "${YELLOW}⚠️  Found existing kubespray virtual machines:${NC}"
            echo "$vm_status"

            # Count existing VMs
            local existing_vm_count
            existing_vm_count=$(echo "$vm_status" | wc -l)

            # Calculate expected total VM count
            echo -e "\n${WHITE}VM Count Analysis:${NC}"
            echo -e "   ${GREEN}•${NC} Found VMs: ${CYAN}$existing_vm_count${NC}"
            echo -e "   ${GREEN}•${NC} Expected VMs: ${CYAN}$G_NUM_INSTANCES${NC}"

            if [[ $existing_vm_count -eq $G_NUM_INSTANCES ]]; then
                echo -e "\n${GREEN}✅ VM count matches expected configuration!${NC}"
                echo -e "${WHITE}You have the following options:${NC}"
                echo -e "   ${GREEN}1.${NC} Keep existing VMs and retry ${CYAN}Kubernetes deployment${NC}"
                echo "      Read-only storage checks run on nodes with managed VGs before Ansible."
                echo -e "      ${GREEN}(recommended after Guest Baseline/storage setup has completed)${NC}"
                echo -e "   ${YELLOW}2.${NC} Keep existing VMs and run ${CYAN}vagrant up --provision${NC}"
                echo -e "      ${YELLOW}(reruns every provisioner; managed data disks must still be clean)${NC}"
                echo -e "   ${RED}3.${NC} Delete all VMs and create fresh ones"
                echo -e "   ${YELLOW}4.${NC} Cancel deployment\n"

                local choice
                while true; do
                    read -r -p "Please select an option (1-4): " choice
                    case $choice in
                    1)
                        echo -e "${GREEN}✅ Checking managed storage and retrying Ansible on existing VMs...${NC}"
                        if vagrant provision --provision-with upm-storage-check,ansible; then
                            echo -e "\n${GREEN}🎉 Provisioning Completed Successfully!${NC}\n"
                            # Configure kubectl for local access
                            echo -e "${YELLOW}🔧 Configuring kubectl for local access...${NC}"
                            if configure_kubectl_access; then
                                echo -e "${GREEN}✅ kubectl configured successfully${NC}\n"
                                configure_cilium_load_balancer
                                display_cluster_info
                            else
                                echo -e "${YELLOW}⚠️  kubectl configuration failed or artifacts not found${NC}\n"
                                error_exit "kubectl configuration failed or artifacts not found"
                            fi
                            return 0
                        else
                            echo -e "\n${RED}❌ Provisioning failed! Check logs above.${NC}\n"
                            return 1
                        fi
                        ;;
                    2)
                        echo -e "${YELLOW}⚠️  Proceeding with full vagrant up --provision; fail-closed storage checks may stop on initialized disks.${NC}"
                        break
                        ;;
                    3)
                        echo -e "${RED}🗑️  Deleting existing VMs...${NC}"
                        destroy_existing_vagrant_environment
                        echo -e "${GREEN}✅ VMs and Vagrant metadata cleaned up successfully${NC}"
                        break
                        ;;
                    4)
                        echo -e "${YELLOW}⏸️  Deployment cancelled by user${NC}"
                        return 0
                        ;;
                    *)
                        echo -e "${RED}❌ Invalid option. Please select 1, 2, 3, or 4.${NC}"
                        ;;
                    esac
                done
            else
                echo -e "\n${RED}❌ VM count mismatch detected!${NC}"
                echo -e "${YELLOW}The existing VMs don't match the expected configuration.${NC}"
                echo -e "${WHITE}You have the following options:${NC}"
                echo -e "   ${RED}1.${NC} Delete all existing VMs and create fresh ones"
                echo -e "   ${YELLOW}2.${NC} Cancel deployment and check configuration\n"

                local choice
                while true; do
                    read -r -p "Please select an option (1-2): " choice
                    case $choice in
                    1)
                        echo -e "${RED}🗑️  Deleting existing VMs...${NC}"
                        destroy_existing_vagrant_environment
                        echo -e "${GREEN}✅ VMs and Vagrant metadata cleaned up successfully${NC}"
                        break
                        ;;
                    2)
                        echo -e "${YELLOW}⏸️  Deployment cancelled by user${NC}"
                        echo -e "${WHITE}Manual cleanup commands:${NC}"
                        echo -e "   ${CYAN}sudo virsh destroy <vm_name>${NC}     # Shutdown VM"
                        echo -e "   ${CYAN}sudo virsh undefine <vm_name> --remove-all-storage${NC}  # Remove VM"
                        echo -e "   ${CYAN}sudo virsh list --all${NC}            # Check VM status"
                        echo -e "\n${WHITE}After cleanup, run this script again.${NC}"
                        return 0
                        ;;
                    *)
                        echo -e "${RED}❌ Invalid option. Please select 1 or 2.${NC}"
                        ;;
                    esac
                done
            fi
        else
            echo -e "${GREEN}✅ No existing kubespray VMs found${NC}"
        fi

        if vagrant up --provider=libvirt --no-parallel --provision; then
            echo -e "\n${GREEN}🎉 Deployment Completed Successfully!${NC}\n"
            # Configure kubectl for local access
            echo -e "${YELLOW}🔧 Configuring kubectl for local access...${NC}"
            if configure_kubectl_access; then
                echo -e "${GREEN}✅ kubectl configured successfully${NC}\n"
                configure_cilium_load_balancer
                display_cluster_info
            else
                echo -e "${YELLOW}⚠️  kubectl configuration failed or artifacts not found${NC}\n"
                error_exit "kubectl configuration failed or artifacts not found"
            fi

            echo -e "${WHITE}🎯 Cluster Access Options:${NC}"
            echo -e "   ${GREEN}Local:${NC}"
            echo -e "     ${GREEN}•${NC} ${CYAN}kubectl get nodes${NC} (if configured above)"
            echo -e "     ${GREEN}•${NC} ${CYAN}kubectl get pods --all-namespaces${NC}\n"

            echo -e "${WHITE}⚙️  Management:${NC}"
            echo -e "   ${RED}•${NC} Stop: ${CYAN}vagrant halt${NC}"
            echo -e "   ${GREEN}•${NC} Start: ${CYAN}vagrant up${NC}"
            echo -e "   ${YELLOW}•${NC} Destroy: ${CYAN}sudo virsh destroy <vm_name> && sudo virsh undefine <vm_name> --remove-all-storage${NC}\n"
        else
            echo -e "\n${RED}❌ Deployment failed! Check logs above.${NC}\n"
            echo -e "${YELLOW}🔄 Retry through this setup script and choose the existing-VM action that matches the completed Guest Baseline evidence.${NC}\n"
            return 1
        fi
    else
        echo -e "\n${YELLOW}⏸️  Deployment cancelled.${NC}\n"
        echo -e "${WHITE}📝 Config: ${CYAN}$VAGRANT_CONF_FILE${NC}\n"
        echo -e "${WHITE}🚀 Manual deploy: ${CYAN}cd $KUBESPRAY_DIR && vagrant up --provider=libvirt --no-parallel --provision${NC}\n"
        return 0
    fi
}

#######################################
# Configure kubectl for local access
#######################################
configure_kubectl_access() {
    log_info "Configuring kubectl for local access..."

    local artifacts_dir="$KUBESPRAY_DIR/inventory/sample/artifacts"
    local kubectl_binary="$artifacts_dir/kubectl"
    local kubeconfig_file="$artifacts_dir/admin.conf"
    local success_count=0
    local total_steps=2

    # Check if artifacts directory exists
    if [[ ! -d $artifacts_dir ]]; then
        log_warn "Artifacts directory not found: $artifacts_dir"
        return 1
    fi

    # Create directories
    mkdir -p "$LOCAL_BIN_DIR" "$KUBE_DIR" || {
        log_error "Failed to create directories"
        return 1
    }

    # Configure kubectl binary with backup and symlink
    if [[ -f $kubectl_binary ]]; then
        local kubectl_target="$LOCAL_BIN_DIR/kubectl"

        # Backup existing kubectl if it exists
        if [[ -f $kubectl_target ]]; then
            local backup_name="${kubectl_target}.backup.$(date +%Y%m%d_%H%M%S)"
            if mv "$kubectl_target" "$backup_name"; then
                log_info "Existing kubectl backed up to: $backup_name"
            else
                log_error "Failed to backup existing kubectl"
                return 1
            fi
        fi

        # Create symlink to kubectl binary
        if ln -s "$kubectl_binary" "$kubectl_target"; then
            ((success_count++))
            log_info "kubectl binary symlink configured successfully"
        else
            log_error "Failed to create kubectl symlink"
        fi
    else
        log_warn "kubectl binary not found: $kubectl_binary"
    fi

    # Configure kubeconfig file with backup and symlink
    if [[ -f $kubeconfig_file ]]; then
        # Backup existing kubeconfig if it exists
        if [[ -f $KUBECONFIG ]]; then
            local backup_name="${KUBECONFIG}.backup.$(date +%Y%m%d_%H%M%S)"
            if mv "$KUBECONFIG" "$backup_name"; then
                log_info "Existing kubeconfig backed up to: $backup_name"
            else
                log_error "Failed to backup existing kubeconfig"
                return 1
            fi
        fi

        # Create symlink to kubeconfig file
        if ln -s "$kubeconfig_file" "$KUBECONFIG"; then
            ((success_count++))
            log_info "kubeconfig symlink configured successfully"
        else
            log_error "Failed to create kubeconfig symlink"
        fi
    else
        log_warn "kubeconfig file not found: $kubeconfig_file"
        return 1
    fi

    # Verify and test configuration
    if [[ $success_count -eq $total_steps ]]; then
        log_info "kubectl configuration completed successfully ($success_count/$total_steps steps)"

        # Test kubectl connection
        if [[ -x $KUBECTL && -f $KUBECONFIG ]]; then
            log_info "Testing kubectl connection..."
            for attempt in {1..4}; do
                log_info "Attempt $attempt/4: Testing kubectl connection..."
                if timeout 10 "$KUBECTL" --kubeconfig="$KUBECONFIG" cluster-info &>/dev/null; then
                    log_info "kubectl connection test successful"
                    break
                elif [[ $attempt -eq 4 ]]; then
                    log_warn "kubectl connection test failed after 4 attempts - cluster may still be starting"
                else
                    log_info "Connection failed, waiting 30s before retry..."
                    sleep 30
                fi
            done
        fi
        return 0
    else
        log_warn "kubectl configuration partially completed ($success_count/$total_steps steps)"
        return 1
    fi
}

#######################################
# Display cluster information
#######################################
display_cluster_info() {
    log_info "Displaying Kubernetes cluster information..."

    echo -e "\n${GREEN}🎯 Kubernetes Cluster Information${NC}\n"

    # Display cluster info
    echo -e "${WHITE}📊 Cluster Status:${NC}"
    if timeout 30 "$KUBECTL" cluster-info 2>/dev/null; then
        echo
    else
        echo -e "   ${RED}•${NC} ${RED}Unable to connect to cluster${NC}"
        return 1
    fi

    # Display nodes
    echo -e "${WHITE}🖥️  Nodes:${NC}"
    if timeout 30 "$KUBECTL" get nodes -o wide 2>/dev/null; then
        echo
    else
        echo -e "   ${RED}•${NC} ${RED}Unable to retrieve node information${NC}\n"
    fi

    # Display namespaces
    echo -e "${WHITE}📦 Namespaces:${NC}"
    if timeout 30 "$KUBECTL" get namespaces 2>/dev/null; then
        echo
    else
        echo -e "   ${RED}•${NC} ${RED}Unable to retrieve namespace information${NC}\n"
    fi

    # Display pods in kube-system
    echo -e "${WHITE}🔧 System Pods (kube-system):${NC}"
    if timeout 30 "$KUBECTL" get pods -n kube-system 2>/dev/null; then
        echo
    else
        echo -e "   ${RED}•${NC} ${RED}Unable to retrieve pod information${NC}\n"
    fi

    # Display kubectl usage instructions
    echo -e "${WHITE}💡 kubectl Usage:${NC}"
    echo -e "   ${GREEN}•${NC} Config: ${CYAN}$KUBECONFIG${NC}"
    echo -e "   ${GREEN}•${NC} Binary: ${CYAN}$KUBECTL${NC}"
    echo -e "   ${GREEN}•${NC} Get nodes: ${CYAN}kubectl get nodes${NC}"
    echo -e "   ${GREEN}•${NC} Get pods: ${CYAN}kubectl get pods --all-namespaces${NC}"
    echo -e "   ${GREEN}•${NC} Get services: ${CYAN}kubectl get services --all-namespaces${NC}\n"

    return 0
}

#######################################
# Version Functions
#######################################

# Display version information
show_version() {
    cat <<EOF
${SCRIPT_NAME} v${SCRIPT_VERSION}

Build Information:
  Version:     ${SCRIPT_VERSION}
  Author:      ${SCRIPT_AUTHOR}
  License:     ${SCRIPT_LICENSE}
  Repository:  ${SCRIPT_REPOSITORY}

System Information:
  Script Path: ${BASH_SOURCE[0]}
  Working Dir: ${SCRIPT_DIR}
  Shell:       ${BASH_VERSION}
  Platform:    $(uname -s) $(uname -r) $(uname -m)
  User:        $(whoami)
  Date:        $(date '+%Y-%m-%d %H:%M:%S %Z')

Component Versions:
  Python:      ${PYTHON_VERSION}
EOF
}

#######################################
# Help Function
#######################################
show_help() {
    cat <<EOF
Kubespray Setup Script v${SCRIPT_VERSION}
Usage: $0 [OPTIONS]

OPTIONS:
  -h, --help                    Show this help message
  -v, --version                 Show version information
  -y                            Use safe defaults for unspecified choices (NAT + Calico)
                                and auto-confirm ordinary yes/no prompts. Bridge host
                                networking and existing-VM decisions remain interactive.
  -c <count>                    Set number of virtual machines (default: 5)
  -n <network_type>             Preselect VM networking: nat|bridge
                                If omitted, the guided workflow asks. Bridge always asks
                                for the host interface, VM CIDR, gateway, and DNS.
  -p, --network-plugin <cni>    Preselect Kubernetes CNI: calico|cilium
                                If omitted, the guided workflow asks.
  --cilium-kube-proxy-replacement
                                Use Cilium eBPF instead of kube-proxy
  --cilium-load-balancer        Enable Cilium LB IPAM/L2 (also enables kube-proxy replacement)
  --cilium-lb-range <start-stop>
                                LoadBalancer IP range, for example 192.168.200.201-192.168.200.220
  --cilium-lb-interface <name>  Guest interface for L2 announcements (default: eth1)

DESCRIPTION:
  This script sets up a complete Kubespray Kubernetes cluster environment with libvirt
  virtualization for RHEL-based distributions. It provides automated installation and
  configuration of all necessary components including libvirt, Vagrant, Python environment,
  and Kubespray project setup.

  The default user experience is a guided network workflow. It explains and collects
  VM networking (NAT/Bridge), Kubernetes CNI (Calico/Cilium), kube-proxy replacement,
  and Cilium LoadBalancer settings before making host changes. CLI network options are
  optional presets for automation and skip only the corresponding questions.

  VM networking and Kubernetes CNI networking are independent choices. Cilium
  LoadBalancer mode configures LB IPAM and creates a CiliumL2AnnouncementPolicy
  after Kubernetes becomes available.

REQUIREMENTS:
  - Operating System: RHEL 9 or a supported RHEL-family distribution
  - Hardware: CPU 12+ cores, 200GB+ root disk available
  - Memory: Calculated from the VM plan; the default 5-VM plan needs about 40GiB MemAvailable, with 64GiB+ recommended
  - Access: sudo privileges required, Internet connectivity essential
  - Network: Virtualization support (Intel VT-x/AMD-V) enabled in BIOS

EXAMPLES:
  # Recommended: guided deployment
  $0
  $0 -c 8

  # Safe automatic defaults: NAT + Calico
  $0 -y

  # Optional presets for repeatable automation
  $0 -y -p calico
  $0 -y -p cilium --cilium-kube-proxy-replacement
  $0 -y -p cilium --cilium-load-balancer \\
    --cilium-lb-range 192.168.200.201-192.168.200.220 \\
    --cilium-lb-interface eth1

EOF
}

#######################################
# Parse Command Line Arguments
#######################################
parse_arguments() {
    # Process arguments in a single pass
    while [[ $# -gt 0 ]]; do
        case $1 in
        -h | --help)
            show_help
            exit 0
            ;;
        -v | --version)
            show_version
            exit 0
            ;;
        -y)
            AUTO_CONFIRM=true
            shift
            ;;
        -c)
            [[ -z $2 || $2 == -* ]] && {
                log_error "Option -c requires a number argument (virtual machine count)"
                show_help
                exit 1
            }
            if [[ $2 =~ ^[0-9]+$ ]] && ((10#$2 >= 3 && 10#$2 <= 50)); then
                G_NUM_INSTANCES="$((10#$2))"
                NUM_INSTANCES_EXPLICIT=true
                log_info "Virtual machine count set to: $G_NUM_INSTANCES"
                shift 2
            else
                log_error "Invalid virtual machine count: $2. Must be a positive integer between 3 and 50"
                exit 1
            fi
            ;;
        -n)
            [[ -z $2 || $2 == -* ]] && {
                log_error "Option -n requires a network type argument (nat|bridge)"
                show_help
                exit 1
            }
            case "$2" in
            nat | bridge)
                NETWORK_TYPE="$2"
                NETWORK_TYPE_EXPLICIT=true
                log_info "Network type set to: $NETWORK_TYPE"
                shift 2
                ;;
            *)
                log_error "Invalid network type: $2. Valid options: nat, bridge"
                exit 1
                ;;
            esac
            ;;
        -p | --network-plugin)
            [[ -z $2 || $2 == -* ]] && {
                log_error "Option $1 requires a network plugin argument (calico|cilium)"
                show_help
                exit 1
            }
            case "$2" in
            calico | cilium)
                K8S_NETWORK_PLUGIN="$2"
                NETWORK_PLUGIN_EXPLICIT=true
                log_info "Kubernetes network plugin set to: $K8S_NETWORK_PLUGIN"
                shift 2
                ;;
            *)
                log_error "Invalid Kubernetes network plugin: $2. Valid options: calico, cilium"
                exit 1
                ;;
            esac
            ;;
        --cilium-kube-proxy-replacement)
            if [[ $NETWORK_PLUGIN_EXPLICIT != "true" ]]; then
                K8S_NETWORK_PLUGIN="cilium"
                NETWORK_PLUGIN_EXPLICIT=true
            fi
            CILIUM_KUBE_PROXY_REPLACEMENT=true
            CILIUM_KUBE_PROXY_REPLACEMENT_EXPLICIT=true
            shift
            ;;
        --cilium-load-balancer)
            if [[ $NETWORK_PLUGIN_EXPLICIT != "true" ]]; then
                K8S_NETWORK_PLUGIN="cilium"
                NETWORK_PLUGIN_EXPLICIT=true
            fi
            CILIUM_LOAD_BALANCER_ENABLED=true
            CILIUM_LOAD_BALANCER_EXPLICIT=true
            shift
            ;;
        --cilium-lb-range)
            [[ -z $2 || $2 == -* ]] && {
                log_error "Option --cilium-lb-range requires START_IP-STOP_IP"
                exit 1
            }
            if [[ $NETWORK_PLUGIN_EXPLICIT != "true" ]]; then
                K8S_NETWORK_PLUGIN="cilium"
                NETWORK_PLUGIN_EXPLICIT=true
            fi
            parse_cilium_load_balancer_range "$2" || exit 1
            CILIUM_LOAD_BALANCER_ENABLED=true
            CILIUM_LOAD_BALANCER_EXPLICIT=true
            CILIUM_LB_RANGE_EXPLICIT=true
            shift 2
            ;;
        --cilium-lb-interface)
            [[ -z $2 || $2 == -* ]] && {
                log_error "Option --cilium-lb-interface requires a guest interface name"
                exit 1
            }
            if ! validate_interface_name "$2"; then
                log_error "Invalid guest interface name: $2"
                exit 1
            fi
            if [[ $NETWORK_PLUGIN_EXPLICIT != "true" ]]; then
                K8S_NETWORK_PLUGIN="cilium"
                NETWORK_PLUGIN_EXPLICIT=true
            fi
            CILIUM_L2_ANNOUNCEMENT_INTERFACE="$2"
            CILIUM_L2_INTERFACE_EXPLICIT=true
            shift 2
            ;;
        *)
            log_error "Unknown argument: $1. This script is dedicated to Kubernetes cluster deployment."
            log_error "For UPM components installation, please use upm_setup.sh script."
            show_help
            exit 1
            ;;
        esac
    done
}

#######################################
# Main Function
#######################################
main() {
    # Display script version and basic info at startup
    echo -e "${CYAN}🚀 ${SCRIPT_NAME} v${SCRIPT_VERSION}${NC}"
    echo -e "${WHITE}🔗 Repository: ${SCRIPT_REPOSITORY}${NC}"

    # Variable validation
    validate_required_variables

    # Parse command line arguments
    parse_arguments "$@"

    log_info "Starting environment setup process..."

    # Network and proxy validation
    validate_network_and_proxy

    # Load and lock installation-time networking before asking any questions.
    # This prevents reruns from silently replacing an existing cluster network.
    load_existing_kubernetes_network_configuration
    if [[ $EXISTING_CLUSTER_CONFIGURATION_LOCKED == "true" ]]; then
        require_interactive_input "Existing VM action selection"
    fi

    # CLI values are optional presets. Missing VM networking choices are
    # collected by the guided workflow (or use NAT as the safe -y default).
    configure_vm_networking_interactive

    # Configure bridge network if needed
    if [[ $NETWORK_TYPE == "bridge" ]]; then
        if [[ $BRIDGE_CONFIGURATION_REUSED == "true" ]]; then
            log_info "Using the persisted bridge network configuration for the existing cluster"
        else
            log_info "Configuring bridge network settings..."
            # The physical interface and addressing are intentionally collected
            # interactively because they must match the current host network.
            if ! configure_bridge_network_interactive || [[ -z $BRIDGE_NETWORK_CONFIG ]]; then
                error_exit "Failed to configure bridge network settings"
            fi
        fi
        log_info "Bridge network configuration captured: $BRIDGE_NETWORK_CONFIG"
    elif [[ $NETWORK_TYPE == "nat" ]]; then
        log_info "Configuring NAT network settings..."
        if [[ $EXISTING_CLUSTER_CONFIGURATION_LOCKED == "true" && -n ${DNS_SERVER:-} ]]; then
            log_info "Using persisted DNS server for the existing NAT cluster: $DNS_SERVER"
        else
            DNS_SERVER=$(grep nameserver /etc/resolv.conf | awk '{print $2}' | head -1)
            if [[ -z $DNS_SERVER ]]; then
                log_warn "No DNS server detected from system configuration. Using default: 8.8.8.8"
                DNS_SERVER="8.8.8.8"
            fi
            log_info "Detected DNS server: $DNS_SERVER"
        fi
    fi

    # Select and validate the Kubernetes CNI independently from the VM network mode.
    configure_kubernetes_networking_interactive

    # Validate the privilege boundary before any system check that may enable a
    # repository, install a package, or start a service. The complete bootstrap
    # must retain the non-root operator's HOME and Vagrant context.
    check_sudo_privileges

    # System validation
    check_system_requirements
    validate_cluster_resource_capacity
    check_ntp_synchronization
    # Pre-installation confirmation
    show_setup_confirmation
    # Installation steps with performance monitoring
    time_function configure_system_security
    time_function install_libvirt
    time_function setup_libvirt
    time_function install_vagrant
    time_function install_vagrant_libvirt_plugin
    time_function setup_python_environment
    time_function setup_kubespray_project
    # Post-installation confirmation with performance monitoring
    time_function vagrant_and_run_kubespray

    log_info "Environment setup completed successfully!"
}

#######################################
# Script Execution Entry Point
#######################################
if [[ ${BASH_SOURCE[0]} == "${0}" ]] || [[ -z ${BASH_SOURCE[*]} ]]; then
    main "$@"
fi
