#!/usr/bin/env bash

set -euo pipefail

TEST_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPOSITORY_ROOT="$(cd "${TEST_DIR}/../.." && pwd)"
DOWNLOAD_TASK="${REPOSITORY_ROOT}/roles/download/tasks/download_container.yml"

if [[ ! -f $DOWNLOAD_TASK || -L $DOWNLOAD_TASK ]]; then
    printf 'not ok - required Kubespray download task is missing: %s\n' "$DOWNLOAD_TASK" >&2
    exit 1
fi

save_task=$(awk '
    /^    - name: Download_container \| Save and compress image$/ { in_save_task = 1 }
    in_save_task && /^    - name:/ && $0 !~ /Save and compress image$/ { exit }
    in_save_task { print }
' "$DOWNLOAD_TASK")

if ! grep -Fq 'environment: "{{ proxy_env if container_manager == '\''containerd'\'' else omit }}"' <<<"$save_task"; then
    printf '%s\n' 'not ok - containerd image save does not receive proxy_env' >&2
    exit 1
fi

printf '%s\n' 'ok - containerd image save receives proxy_env'
printf '%s\n' '1..1'
