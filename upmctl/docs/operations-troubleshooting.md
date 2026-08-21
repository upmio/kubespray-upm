# upmctl 日志与故障排除手册

本手册面向运行和支持 `upmctl` M1 的工程师。当前版本提供环境发现、配置初始化/校验、VM 与 Kubernetes 节点观察、Plan、Preflight、本地人工 Approval，以及 VM、cluster 和 node 的固定执行器 Apply/Operation 闭环，同时提供 verify/report 只读结果。R2 Worker lifecycle 仅面向受管 libvirt 普通 Worker `k8s-3..k8s-8`；`k8s-1`始终拒绝，R3 `k8s-2`、范围外、漂移或不安全目标不执行。Addon、MCP 和任意参数透传仍不支持。

> 重要：`preflightStatus=PASSED` 或 `approvalStatus=APPROVED` 本身都不表示可以执行变更。只有受支持普通Worker R1 `vm.start`或R2 `vm.stop`/`vm.restart`、固定R3 cluster workflow、连续尾Worker R3 node add、R2 node remove或满足终态证据约束的R2 node recovery workflow，同时满足fresh Preflight `applyDecision=READY` / `executionAvailable=true`、有效人类Approval和明确用户请求时才可Apply。固定工作流不得被参数、底层命令或重试替代；`UPMCTL_PLAN_ONLY_CAPABILITY`只适用于R3 `k8s-2`等范围外lifecycle Plan。

## 1. 运行时记录模型

`upmctl` 是短进程 CLI，不是后台服务。当前实现：

- 不创建默认日志文件，也没有默认日志目录。只有显式传入 `--log-file PATH` 时才启用本地结构化运行日志。
- 成功结果写入 stdout；错误写入 stderr。
- `environment adopt`及`approval grant/revoke`的摘要、reason提示和typed challenge直接通过控制终端`/dev/tty`读写，不经由stdin/stdout/stderr。
- `--output json` 和 `--output jsonl` 输出稳定 envelope。当前 `jsonl` 每次命令也只输出一个 envelope，不是持续日志流。
- `--log-file` 日志独立追加到指定文件，不会混入 stdout 的 JSON/JSONL 业务 envelope，也不改变 stderr 错误契约。
- 外部命令的原始 stderr 不会被完整透传；不可用时通常在 `sources`、`findings` 或稳定错误码中表示。需要原始依赖输出时，应使用本手册给出的等价只读命令复现。

### 1.1 requestId 与关联查询

每次命令都有 `requestId`。未显式指定时，CLI 会生成 `req-...`；为了把工单、命令输出和支持包关联起来，生产运维建议显式指定。

```bash
REQUEST_ID="req-ticket-20260717-001"
upmctl --request-id "$REQUEST_ID" --workspace "$WORKSPACE" --output json status \
  >"status.${REQUEST_ID}.json" \
  2>"status.${REQUEST_ID}.error.json"
rc=$?
printf 'requestId=%s exitCode=%s\n' "$REQUEST_ID" "$rc"
```

注意：

- text 错误只显示 `code/message/remediation`，不显示 `requestId`。需要关联诊断时使用 JSON/JSONL。
- 要进入 Approval 工件的 `requestId` 建议使用简短可打印 ASCII，不超过 128 字符，且不包含换行、Tab 等控制字符。
- `requestId` 会同时出现在业务/错误 envelope 和显式启用的运行日志中，可用于本机关联。它不是分布式跟踪 ID，当前不会自动注入 Vagrant、libvirt 或 Kubernetes API 日志。

### 1.2 JSON 成功与错误 envelope

成功结果的顶层字段是：

```json
{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "EnvironmentStatus",
  "requestId": "req-ticket-20260717-001",
  "timestamp": "2026-07-17T00:00:00Z",
  "data": {}
}
```

错误 envelope 的顶层 `kind` 固定为 `Error`：

```json
{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "Error",
  "requestId": "req-ticket-20260717-001",
  "timestamp": "2026-07-17T00:00:00Z",
  "error": {
    "code": "UPMCTL_CONTEXT_NOT_FOUND",
    "message": "deployment workspace was not found",
    "details": {},
    "remediation": "pass --workspace or run context discover"
  }
}
```

自动化应优先判断进程退出码，再解析 `kind`、`error.code`、`data.blockers` 和具体状态字段；不要解析 text 列对齐。

### 1.3 可选结构化运行日志

需要关联一次 CLI 调用、工单或自动化任务时，先创建专用私有目录，再显式传入日志文件：

```bash
LOG_DIR="$HOME/.local/state/upmctl"
LOG_FILE="$LOG_DIR/runtime.jsonl"
install -d -m 700 "$LOG_DIR"

upmctl --request-id "$REQUEST_ID" \
  --workspace "$WORKSPACE" \
  --output json \
  --log-file "$LOG_FILE" \
  status
```

父目录必须预先存在、是真实目录且不是 symlink；CLI 不会自动创建父目录。日志文件不存在时以 `0600` 创建。已存在的目标必须是真实普通文件且权限恰好为 `0600`；CLI 拒绝 symlink、目录、设备、FIFO、其他非普通文件和已有非 `0600` 文件，不会自动放宽或修正已有权限。

每次调用最多追加一个 `start` 和一个终态事件：

- `start`：命令进入 CLI，`exitCode=null`、`errorCode=null`。
- `complete`：命令返回业务 envelope；`exitCode` 记录真实退出码，`errorCode=null`。Preflight 等即使因策略返回非零 exit code，仍记录为 `complete`。
- `error`：命令返回错误 envelope，同时记录真实 `exitCode` 和稳定 `errorCode`。

```json
{"logVersion":"upmctl.runtime/v1","timestamp":"2026-07-17T01:02:03Z","requestId":"req-example","command":"preflight","event":"start","exitCode":null,"errorCode":null}
{"logVersion":"upmctl.runtime/v1","timestamp":"2026-07-17T01:02:04Z","requestId":"req-example","command":"preflight","event":"complete","exitCode":3,"errorCode":null}
```

日志只允许包含以下七个字段：

```text
logVersion
timestamp
requestId
command
event
exitCode
errorCode
```

`command` 是不含参数和参数值的规范化命令路径，例如 `approval grant`。运行日志明确不记录：

- 命令参数或 workspace 路径。
- Plan ID、Approval ID 或完整 Plan/Approval/Admission。
- TTY 输入、reason 或 typed challenge。
- 环境快照、VM/Kubernetes 状态或外部命令输出。

因此，该文件只是隐私最小化的故障关联和本机运行审计线索，不是 Operation journal、安全审计日志、强身份认证证据或完整执行记录。已创建的 Operation journal 位于受管工作区 `.upmctl/operations/`，必须通过 `upmctl operation get` 读取，不能手工编辑或用 runtime JSONL 替代。

日志安全检查：

```bash
ls -ld "$LOG_DIR"
ls -l "$LOG_FILE"
find "$LOG_DIR" -maxdepth 1 -type l -print
tail -n 20 "$LOG_FILE"
```

### 1.4 Operation 命令失败摘要

每一个已经越过外部命令边界的 Operation 都会先写入不可变 `COMMAND_COMPLETED` receipt，再决定 `FAILED`、`PARTIAL` 或 `INTERRUPTED`。receipt 始终保留 stdout/stderr 的摘要、长度和截断标记；**绝不**保存原始 stdout、stderr、argv、工作区路径或环境变量。

新产生的失败 receipt 还会带可选的 `failureSummary`，方便管理员先做安全诊断。它只有稳定 `code` 和不超过 256 个 ASCII 字符的 canonical `message`；不接受 `KUBECONFIG`、password、token、secret、键值对或其他可能泄漏凭据的文本。历史 Operation 可能没有该可选字段，不能据此判断 journal 损坏。

```bash
upmctl --workspace "$WORKSPACE" operation get "$OPERATION_ID"

upmctl --workspace "$WORKSPACE" --output json operation get "$OPERATION_ID" \
  | jq '.data.journal.entries[]
        | select(.payload.type == "COMMAND_COMPLETED" and .payload.failureSummary != null)
        | {stepId: .payload.stepId, outcome: .payload.outcome, exitCode: .payload.exitCode,
           failureSummary: .payload.failureSummary}'
```

text 输出会显示最新的一条 `Command error`/`Diagnostic`；JSON 则保留每条 receipt 的完整受限摘要。当前稳定分类为：

| `failureSummary.code` | 含义 | 处理边界 |
| --- | --- | --- |
| `COMMAND_EXIT_NONZERO` | 固定命令已启动但返回非零 | 检查该 Operation 的 terminal 状态与 postcondition；不得直接重放 Vagrant、Kubespray 或 kubectl |
| `COMMAND_START_ERROR` | 固定命令在启动前失败 | 修复本机依赖、路径或权限后，重新从 Plan 开始；不要编辑 Operation |
| `COMMAND_TIMED_OUT` / `COMMAND_SIGNALED` | 命令超时或被中断，最终副作用未知 | 保留现场，读取 Operation、重新观察；不得猜测或自动补偿 |
| `COMMAND_OUTCOME_UNKNOWN` | 无法确定进程结果 | 按不确定结果处理，先恢复只读观察能力 |

例如 `unable to connect to libvirt daemon` 是一个已知的安全基础设施诊断；它不是原始 libvirt 输出，也不替代 Vagrant/libvirt 的人工只读复现。Operation 的 terminal 状态、receipt 和后置观察三者共同决定下一步，任何单个摘要都不能授权重试或绕过审批。

### 1.5 Operation get 与 Apply 并发时的瞬时无效

Operation journal 使用不可变 hard-link 发布。Apply 正在追加一条 journal 时，目录中会
短暂存在 upmctl 自己的 `.controlstate-*.tmp` 文件。修复制品会对该 writer-owned
临时文件进行有界等待，然后读取完整 committed view；持续存在的临时文件、未知文件、
symlink、权限异常或 hash-chain 错误仍会立即/最终 fail-closed。

如果旧制品在 Apply 期间返回 `UPMCTL_OPERATION_INVALID`：

1. 不要重复 Apply、删除 `.upmctl` 或手工编辑 journal；
2. 等待当前命令完成后，用同一个 Operation ID 重新执行 `operation get`；
3. 若重试仍失败，保存错误 envelope、requestId、`runtime.jsonl` 片段和 `.upmctl` 文件
   元数据，检查是否存在持续的 `.controlstate-*.tmp` 或其他不安全条目；
4. 以 `operation get` 返回的 `status/phase/journal.integrity/terminal` 和最终
   `verify/report` 为事实来源，不以一次 CLI 退出码推断目标是否成功。

远端真实运行中曾记录一次该竞态，重试后恢复；bounded-retry 修复制品的只读回归记录见
[`../doc/test-run-192.168.21.95-20260803-controlstate-retry-readonly.md`](../doc/test-run-192.168.21.95-20260803-controlstate-retry-readonly.md)。
真实追加期间的远端写读回归仍需独立维护窗口，不能用手工创建临时文件伪造业务证据。

## 2. 标准诊断流程

按以下顺序定位问题，不要在还未确认工作区身份时直接运行 Vagrant 或 `kubectl`：

```bash
upmctl --output json version
upmctl --output json capabilities
upmctl --workspace "$WORKSPACE" --output json context discover
upmctl --workspace "$WORKSPACE" --output json config validate
upmctl --workspace "$WORKSPACE" --timeout 2m --output json status
upmctl --workspace "$WORKSPACE" --timeout 2m --output json vm list
```

解读要点：

1. `context discover` 必须指向预期工作区，关注 `workspace/environmentId/trust/managed/findings`。
2. `config validate` 必须是 `safe=true`、`valid=true`、`complete=true`。解析器不执行 Ruby，仅接受当前 allowlist 语法。
3. `status` 在 legacy/untrusted 工作区仅做被动文件观察，不调用 Vagrant 或加载 kubeconfig。
4. `vm list/status/inspect`、Plan 和 Preflight 只在 digest-bound `MANAGED_VALID` 工作区中运行外部只读观察。
5. `status` 成功不等于 CNI、Addon 或业务端点验收成功；继续检查 VM `health/consistency`、`sources` 和 `findings`。

## 3. 工作区、Managed State 与路径安全

### 3.1 工作区最低结构

`--workspace` 必须是目录，且至少包含：

```text
Vagrantfile
vagrant/config.rb
```

一个可执行观察和规划的 Managed Environment 还必须有有效的：

```text
.upmctl/state.json
```

`state.json` 绑定 `environmentId`、工作区真实路径、受管文件摘要和可选 VM/libvirt UUID。该文件不能是 symlink，不能超过 1 MiB，不能有重复 JSON key、未知字段或尾随 JSON。受管 `Vagrantfile`、`vagrant/config.rb` 和已绑定 kubeconfig 也必须是工作区内的真实普通文件，且摘要匹配。

不要手工修改 `state.json` 中的 digest 来“消除”错误。应先确认文件为什么变更，再使用受控的环境管理/迁移流程重建 Managed State。

### 3.2 安全检查命令

```bash
WORKSPACE="/absolute/path/to/workspace"

pwd -P
realpath "$WORKSPACE"
ls -ld "$WORKSPACE" "$WORKSPACE/.upmctl"
find "$WORKSPACE/.upmctl" -maxdepth 3 -type l -print
find "$WORKSPACE/.upmctl" -maxdepth 3 -type d -exec stat -f '%Sp %N' {} \; 2>/dev/null || \
  find "$WORKSPACE/.upmctl" -maxdepth 3 -type d -exec stat -c '%A %n' {} \;
find "$WORKSPACE/.upmctl" -maxdepth 3 -type f -exec stat -f '%Sp %N' {} \; 2>/dev/null || \
  find "$WORKSPACE/.upmctl" -maxdepth 3 -type f -exec stat -c '%A %n' {} \;
```

Plan/Approval/Admission 控制状态的安全要求：

- `.upmctl`、`.upmctl/plans`、`.upmctl/approvals/by-plan` 和 `.upmctl/admissions` 等存在的控制目录必须是真实目录，权限为 `0700`。
- 持久化 Plan、Approval 和 Admission 必须是真实普通文件，权限为 `0600`，大小不超过 1 MiB。
- 任何 symlink、路径逃逸、文件身份竞态、非普通文件、错误权限或未知目录条目都应当作不安全状态处理。
- 工件是不可变证据，CLI 创建时原子发布且不覆盖已有文件。不要就地编辑 Plan、Approval 或 Revocation，也不要通过重命名/链接绕过唯一性。

如果发现意外 symlink、身份替换或内容篡改，先停止 Approval 操作，保留文件元数据和摘要并按安全事件处理。不建议在未保留证据时直接 `chmod`、删除或重写。

## 4. Vagrant、OpenSSH、libvirt 和 kubectl 依赖

### 4.1 CLI 实际使用的只读命令

`upmctl` 从当前进程 `PATH` 查找依赖，并继承当前环境。VM 观察实际使用：

```text
vagrant status --machine-readable
vagrant ssh-config NODE
vagrant ssh NODE -c true
virsh --connect qemu:///system list --all --name
virsh --connect qemu:///system domuuid DOMAIN
virsh --connect qemu:///system domstate UUID
virsh --connect qemu:///system dominfo UUID
virsh --connect qemu:///system domblklist UUID --details
kubectl --kubeconfig KUBECONFIG get nodes -o json
```

对 Vagrant 和 libvirt 均为 running 的 VM，`ssh-config` 仅提供 endpoint 元数据；只有固定 `vagrant ssh NODE -c true` 成功后，CLI 才设置 `sshState=reachable`，该 VM 才可能判定为 `RUNNING_HEALTHY`。探针参数不可由用户替换，不读取 Guest 文件，不使用 `sudo`，也不执行其他 Guest 命令。

每次 `ssh-config` 或固定 SSH 探针都有 30 秒的单调用上限。超时只把该 VM 的 SSH
来源标记为不可用并继续保留其它只读证据，不会把一次无响应的 Guest 探针变成永久挂起；
通常会附带 `SSH_CONFIG_TIMEOUT` 或 `SSH_PROBE_TIMEOUT` finding。父级 `--timeout` 仍然
控制整次观察，父级被取消时命令返回 `UPMCTL_INTERRUPTED`。遇到超时应先检查测试主机
负载、libvirt/Vagrant 锁和 Guest SSH 服务，不要绕过固定探针执行任意 SSH 命令。

当某个依赖不存在、连接失败或输出不可解析时，命令不一定整体失败；它可能成功返回但将数据源标为 `unavailable`，并附带 `VAGRANT_*`、`SSH_*`、`LIBVIRT_*` 或 `KUBERNETES_*` finding。这些 finding 会使 Preflight 的观察安全检查无法通过。

同一workspace上并发运行的`upmctl`命令会自动串行化其Vagrant访问。不要为了“加速”同时从多个终端运行`vm list`、`verify`、生命周期Apply或`vm ssh`；后来的命令会等待。若超过只读等待窗口，CLI返回`UPMCTL_VAGRANT_BUSY`（exit 3），可等待前一个命令结束后重试，或使用`--timeout`将等待显式限制为可取消的`UPMCTL_INTERRUPTED`。该协调不创建`.upmctl`工件，也不改变VM或Kubernetes状态。

### 4.2 依赖预检

```bash
command -v vagrant
command -v ssh
command -v virsh
command -v kubectl
command -v ansible-playbook

vagrant --version
ssh -V
virsh --version
kubectl version --client
ansible-playbook --version
```

只读观察依赖从启动 upmctl 的当前 `PATH` 解析。所有 mutation 则使用不包含用户可写目录的
固定 clean `PATH`；不得把 `~/.pyenv/shims` 加入该受信路径。`cluster.deploy` 会在创建
Operation 前要求 canonical `ansible-playbook` 可用并摘要绑定，然后通过专用内部环境字段
把该绝对路径交给 Vagrant host Ansible provisioner。该字段不是 CLI 输入，也不会继承调用者
同名环境变量。

如果 deploy Operation 已经返回 `FAILED/PARTIAL/INTERRUPTED`，即使 VM 已出现，也不要直接
运行 `vagrant provision` 或 Ansible 补偿。先读取 Operation terminal/receipt 和三源只读现场；
只有新的受支持 recovery/destroy Plan 可以清理失败 deploy 的严格绑定残留，原 Plan、Approval
和固定命令都不得重放。

使用与 `upmctl` 相同的用户、shell、`PATH` 和工作区，并显式使用 M1 固定的 `qemu:///system` 连接复现：

```bash
cd "$WORKSPACE"
vagrant status --machine-readable
vagrant ssh-config NODE
vagrant ssh NODE -c true
virsh --connect qemu:///system uri
virsh --connect qemu:///system list --all --name

# KUBECONFIG 必须使用 context discover 返回的精确路径
kubectl --kubeconfig "$KUBECONFIG" get nodes -o json
```

排查方向：

- `VAGRANT_STATUS_UNAVAILABLE`：检查 Vagrant 安装、provider/plugin、工作目录和当前用户权限。
- `UPMCTL_VAGRANT_BUSY`：已有`upmctl`正在同一workspace执行Vagrant访问。先读取其Operation或等待命令结束，再重试；不要用直接Vagrant命令绕过串行化。
- `VAGRANT_STATUS_INVALID`：保存 `vagrant status --machine-readable` 原始输出；当前解析要求至少有一条 machine state。
- `SSH_PROBE_FAILED`：先确认 `ssh-config` endpoint，再以相同用户在同一工作区复现固定 `vagrant ssh NODE -c true`；检查本机 OpenSSH、Vagrant SSH 密钥/权限、网络和 Guest SSH 服务。不要改成其他命令来规避探针。
- `LIBVIRT_INVENTORY_UNAVAILABLE`：检查 `virsh --connect qemu:///system uri` 和 `virsh --connect qemu:///system list --all --name`；M1 不会回退到当前非 root 用户默认的 `qemu:///session`，也不支持远程 URI。
- `LIBVIRT_DOMAIN_UUID_UNAVAILABLE`：针对具体 domain 运行 `virsh --connect qemu:///system domuuid DOMAIN`。
- `KUBECONFIG_NOT_FOUND`：当前只发现 `inventory/sample/artifacts/admin.conf` 或 `artifacts/admin.conf`；确认文件存在且已进入 Managed State 绑定。
- `KUBERNETES_API_TIMEOUT`：单次只读 Node 观察已达到固定 30 秒上限。它不会取消父 Operation，而是把该次 Kubernetes 来源标记为不可用；检查 API 地址、路由、防火墙和证书后重新观察。
- `KUBERNETES_API_UNAVAILABLE`：使用发现到的 kubeconfig 直接运行上述 `kubectl` 命令，检查 API 可达性、证书和认证。
- `KUBERNETES_NODE_OUTPUT_INVALID`：保存原始 JSON，确认命令没有被 wrapper/alias 改写且输出是 Kubernetes NodeList。

### 4.3 node.add Guest Baseline

当前 `node.add` 的唯一有效顺序是：

```text
NODE_ADD_VM
-> NODE_ADD_GUEST_BASELINE
-> NODE_ADD_FACTS
-> NODE_ADD_SCALE
-> ENVIRONMENT_VERIFY
```

`NODE_ADD_GUEST_BASELINE` 只选择受管 Vagrantfile 中的固定命名 provisioner：
`upmctl-rocky-network`、按配置可选的 `upmctl-safe-storage-vg`、`upmctl-disable-swap`、
`upmctl-disable-firewalld`、`upmctl-set-rtc-utc`、`upmctl-set-timezone`，随后通过独立只读探针
记录结构化后置证据。它不运行泛化 `shell` 或 Vagrant `ansible` provisioner，也不接受用户
提供的 provisioner、argv 或 shell。journal 中的 receipt 必须绑定这组精确名称；argv 只用于
审计，不能作为手工恢复命令。先读取 Operation；以下查询必须至少返回一份 `complete=true`
的 Guest Baseline 观察：

```bash
upmctl operation get "$OPERATION_ID" --workspace "$WORKSPACE" --output json \
  > /tmp/upmctl-operation.json

jq '
  .data.journal.entries[]
  | select(.type == "OBSERVATION_RECORDED")
  | .payload.target.guestBaseline?
  | select(. != null)
' /tmp/upmctl-operation.json
```

完整证据必须满足：观察时区等于 `expectedTimeZone`、`localRTC=no`、`ntp=true`、
`ntpSynchronized=true`、`chronydActive=true`、`chronydEnabled=true`、`swapDisabled=true`、
`firewalldInactive=true`；当 `volumeGroupRequired=true` 时还必须有
`volumeGroupReady=true`，且 `expectedVolumeGroup` 出现在 `observedVolumeGroups`。
`findings` 必须为空。runtime JSONL、Vagrant 退出 0、VM running 或 Node Ready 均不能替代
这些字段。

配置要求创建数据盘 VG 时，命名 provisioner 运行前还必须存在一份
`phase=STORAGE_PRECONDITION` 的只读 journal 观察：

```bash
jq '
  .data.journal.entries[]
  | select(.type == "OBSERVATION_RECORDED")
  | select(.payload.phase == "STORAGE_PRECONDITION")
  | .payload.target.storagePrecondition?
  | select(. != null)
' /tmp/upmctl-operation.json
```

完整证据要求 `complete=true`、`matchedStableIdCount=expectedCount`、devices 数量等于
`expectedCount`、`targetVolumeGroupExists=false` 且 findings 为空。每个 device 的 stableId
必须属于连续的
`/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-N` allowlist，真实 device
必须存在且唯一，`sizeBytes=expectedSizeBytes`，并且 `rootDevice`、`mounted`、`hasSignature`、
`existingPV` 都为 false、`existingVG` 为空。expected count/size/VG 还必须与 typed 配置一致。

出现 `ENVIRONMENT_STORAGE_PRECONDITION_FAILED` 时不要手工运行 pvcreate/vgcreate、wipefs、
泛化 Vagrant provision 或扫描其他磁盘。保存 journal 后只读核对 by-id 链接、blockdev 字节
容量、findmnt/lsblk、wipefs、pvs/vgs 和 libvirt disk alias；修复 companion/config/VM 磁盘
声明后通过独立 recover-add 清理 partial tail，再从 fresh 现场生成新的 R3 node.add Plan。

若要区分 Vagrant shell 配置失败与结构化观察不满足，可由工程师使用同一非 root 用户在同一
工作区执行下列**只读**诊断；不要运行 `vagrant provision`：

```bash
cd "$WORKSPACE"
vagrant ssh "$NODE" -c \
  'timedatectl show -p Timezone -p LocalRTC -p NTP -p NTPSynchronized; \
   systemctl is-active chronyd; systemctl is-enabled chronyd; \
   swapon --noheadings; systemctl is-active firewalld; \
   sudo vgs --noheadings -o vg_name'
```

处理规则：

1. 若 shell command receipt 失败或结果未知，按 `PARTIAL`/`INTERRUPTED` 和
   `MAY_HAVE_STARTED` 处理；不得假定 provision 没有产生副作用。
2. 若 receipt 成功但 `guestBaseline.complete=false`，Operation 应以
   `ENVIRONMENT_GUEST_BASELINE_FAILED` 终止；facts/scale 不得开始。
3. 保存 Plan、Approval、Operation、完整 journal、requestId、typed 配置摘要、companion
   archive/commit 摘要和上述只读输出；不要手工编辑 `.upmctl`、inventory 或 `config.rb`。
4. 不重复原 Apply，不直接执行 Vagrant/Ansible/Kubespray 补偿。对已进入允许恢复终态、且
   现场仍严格匹配的 partial add，使用 `plan node recover-add --operation-id` 创建新 Plan，
   重新完成 TTY Approval 和 fresh Preflight，只清理失败残留；然后重新生成新的五步 add Plan。

旧四步 `node.add` Operation 仍可读取，以保留历史审计，但其中没有 Guest Baseline receipt 和
结构化观察。它不是新版本验收证据，也不能 resume/replay；升级前未 Claim 的四步 Plan 必须
从当前现场重新生成。`plan get` 仍可读取原工件；`plan validate` 和 Preflight 固定返回
`UPMCTL_PLAN_CONTRACT_STALE`，Approval、Claim 和 Apply 均阻断。不要编辑旧 Plan workflow、
planDigest 或文件内容；从 fresh 现场生成新五步 Plan 并重新进行人工审批。

Guest Baseline 对 NTP/chronyd 等可能短暂收敛的状态采用有界轮询；每次轮询只重复固定的
只读 `vagrant ssh NODE -c <probe>` 观察，绝不重放 `vagrant provision`。最终观察中的 finding
code 对应以下处置：

| finding | 含义 | 首选处置 |
| --- | --- | --- |
| `STORAGE_PRECONDITION_DEVICE_COUNT_INVALID` | 期望设备记录数量不符 | 核对 typed count 和连续 by-id allowlist，不扫描或纳入其他磁盘 |
| `STORAGE_PRECONDITION_OBSERVATION_FAILED` | 只读探针、必需命令或权限边界失败，无法形成可信证据 | 保留 Operation 和 runtime 日志，修复 guest 内 `sudo`/LVM/util-linux 可用性后通过新的 recovery/Plan 处理；不得把“无法观察”解释为“磁盘为空” |
| `STORAGE_PRECONDITION_EXPECTED_SIZE_INVALID` | 探针回显的声明字节容量与受管配置不一致 | 视为配置或执行边界漂移；废弃当前 Plan，从 fresh 配置重新生成，不接受近似容量 |
| `STORAGE_PRECONDITION_STABLE_ID_MAPPING_INVALID` | 实际稳定映射数不等于声明数 | 核对 libvirt alias/serial 与 guest by-id；缺失或额外都拒绝 |
| `STORAGE_PRECONDITION_STABLE_ID_MISSING_OR_UNEXPECTED` | 声明槽位缺失或映射越界 | 修复 companion/VM 磁盘声明后重新创建候选，不使用 `/dev/sdX` 绕过 |
| `STORAGE_PRECONDITION_DUPLICATE_DEVICE` | 多个 stable ID 指向同一设备 | 停止扩容，修复 libvirt 磁盘映射 |
| `STORAGE_PRECONDITION_DEVICE_SIZE_MISMATCH` | 设备字节容量与声明不符 | 核对 typed size 与 libvirt volume，禁止接受近似容量 |
| `STORAGE_PRECONDITION_ROOT_DEVICE` | allowlist 错误指向 root 设备 | 立即停止，修复磁盘 alias；不得 force |
| `STORAGE_PRECONDITION_DEVICE_MOUNTED` | 设备或子设备已挂载 | 视为已有数据，停止并由存储负责人调查 |
| `STORAGE_PRECONDITION_DEVICE_SIGNATURE_PRESENT` | 设备含已有签名/文件系统 | 视为已有数据，停止；upmctl 不 wipe |
| `STORAGE_PRECONDITION_FOREIGN_LVM_PRESENT` | 设备已是 PV 或属于 VG | 视为已有数据，停止；upmctl 不复用/扩展 VG |
| `STORAGE_PRECONDITION_TARGET_VG_EXISTS` | 目标 VG 已存在 | 停止并调查现场漂移，不自动 vgextend |
| `GUEST_BASELINE_TIMEZONE_MISMATCH` | Guest 时区不等于 typed 配置 | 核对配置与命名 provisioner，不手工改 Guest 后冒充验收 |
| `GUEST_BASELINE_LOCAL_RTC_INVALID` | RTC 不是 UTC (`LocalRTC=no`) | 检查时钟 provisioner 和 companion 版本绑定 |
| `GUEST_BASELINE_NTP_INACTIVE` | timedatectl 报告 NTP 未启用 | 检查 chronyd/timedatectl 状态并保留最终探针 |
| `GUEST_BASELINE_NTP_UNSYNCHRONIZED` | NTP 尚未同步 | 等待有界只读轮询；超时后按 partial add 恢复，不重放 provision |
| `GUEST_BASELINE_CHRONYD_INACTIVE` | chronyd 未运行 | 检查命名 provisioner receipt 和 guest systemd 日志 |
| `GUEST_BASELINE_CHRONYD_DISABLED` | chronyd 未启用开机启动 | 修复 companion/source 后重新生成候选，不手工修补验收现场 |
| `GUEST_BASELINE_SWAP_ACTIVE` | Guest 仍有 swap | 停止扩容并检查 baseline provisioner |
| `GUEST_BASELINE_FIREWALLD_ACTIVE` | firewalld 仍处于 active | 停止扩容并检查 baseline provisioner |
| `GUEST_BASELINE_VOLUME_GROUP_MISSING` | 配置要求的数据盘 VG 不存在 | 核对数据盘/VG typed 配置、allowlist 和 safe-storage provisioner；不得继续 scale |

## 5. 超时、中断和时钟

固定 cluster stop/restart 同时存在三层有界窗口：kubelet graceful node shutdown 为 60 秒，
bootstrap Vagrantfile 的 guest graceful halt 为 180 秒，upmctl 对单台 halt 的外层执行边界为
300 秒。三者必须保持严格递增。若本地 Vagrantfile缺少 180 秒配置，或运维人员使用
`virsh destroy`/强制断电，停止继续测试并重新部署与候选 commit 匹配的 bootstrap companion。

libvirt domain 使用 UTC RTC；guest 应显示 `Timezone=Asia/Shanghai` 且 `LocalRTC=no`。如果
`LocalRTC=yes`，开机时 chronyd 可能产生约 8 小时时钟修正，Operation、kubelet和containerd
日志会难以关联。排查时必须先确认 kubelet真实启动参数，再读取其 `--config` 指向的文件：

```bash
vagrant ssh k8s-1 -c 'timedatectl show -p Timezone -p LocalRTC'
vagrant ssh k8s-1 -c 'sudo systemctl show kubelet -p ExecStart'
vagrant ssh k8s-1 -c \
  "sudo awk '/^shutdownGracePeriod(CriticalPods)?:/' /etc/kubernetes/kubelet-config.yaml"
```

若 cluster start/restart 的 Vagrant receipt 为 exit 0，但 Operation 因 Pod
`CreateContainerError` 或 `failed to reserve container name` 进入 `PARTIAL`，不要重复 Apply。
保存 Operation journal、Pod events 以及目标节点 kubelet/containerd日志；只在受控测试环境和
单独维护授权下处理精确 CRI ID，恢复健康后对原 Operation执行 `operation resume`，并验证
journal 中 Vagrant `COMMAND_COMPLETED` 数量没有增加。

`--timeout` 接受 Go duration，且必须大于 0，例如 `30s`、`2m`。它主要限制 `status`、VM 观察、Plan 生成和 Preflight 中的外部只读命令。
Kubernetes Node inventory 另有每次 30 秒的内部子上限，避免失败或已销毁集群的不可达 API
在一次 Apply 的多个 fresh observation 边界重复消耗整个父超时。

```bash
upmctl --workspace "$WORKSPACE" --timeout 2m --output json vm list
upmctl --workspace "$WORKSPACE" --timeout 5m --output json preflight --plan-id "$PLAN_ID"
```

- 非正数或无法解析的 duration 返回 `UPMCTL_USAGE` / exit 2。
- 超时或 context 取消返回 `UPMCTL_INTERRUPTED` / exit 6。
- 请先直接测量慢的底层只读命令，然后在不超过 Plan 生命周期的前提下适当增加 timeout；不要无限放大。
- Plan 固定 30 分钟后过期。Approval 默认有效 10 分钟，且不能晚于 Plan 过期时间。
- `approval grant` 在人工输入前准备 Preflight，在实际发布前再做新鲜 Preflight 和时间绑定校验。人工停留太久可能导致 timeout 或 Plan 过期，这是预期的保守失败。
- 出现时间相关错误时，运行 `date -u`，并检查宿主机时钟同步；不要手工改写工件时间字段。

## 6. Plan 与漂移

### 6.1 两类校验

```bash
upmctl --workspace "$WORKSPACE" --output json plan validate "$PLAN_ID"
upmctl --workspace "$WORKSPACE" --timeout 5m --output json preflight --plan-id "$PLAN_ID"
```

- `plan validate` 只检查 Plan 工件、TTL、Environment、Config 和 Managed State 本地绑定；不调用 Vagrant/libvirt/kubectl，`observedStateBinding=NOT_CHECKED`。
- `preflight` 会重新读取 Context、Config、Managed State 和 Plan，再执行现场只读观察。它比较 `basis.config`、`basis.managedState` 和 `basis.observedState` 中的 `expected/current/status`。
- Config 或 Managed State 文件变更、VM/domain/Node 状态变化、身份不一致、orphan、重复 UUID 或依赖不可观察都可能阻止 Preflight。

漂移的正确处理：

1. 保留原 Plan ID、Plan digest、requestId 和 Preflight JSON。
2. 根据 `basis` 和 `blockers` 确认是 Config、Managed State 还是 Observed State 变化。
3. 确认现场变化的来源，并在必要时修复依赖/身份不一致。
4. 不修改原 Plan；使用当前已验证现场重新生成 Plan。
5. 新 Plan 需要新的人工 Approval。旧 Approval 不能迁移到新 Plan。

### 6.2 Preflight 的退出码

对未批准、drift、或范围外Plan，Preflight会以exit 3返回结构化阻断结果；符合全部受支持VM、固定cluster、连续尾Worker node或独立node recovery workflow条件时才会以exit 0返回READY。这不是CLI崩溃；应同时检查：

```text
preflightStatus
applyDecision
executionAvailable
approvalStatus
checks
blockers
```

不要仅依据 exit 3 将所有 Preflight 归类为同一种故障。

## 7. Approval 五态与 TTY 问题

### 7.1 Approval 五态

| 状态 | 含义 | 运维处理 |
| --- | --- | --- |
| `MISSING` | 该 Plan 没有 Approval 证据 | 先确认只读 Preflight 基线可接受，再由人类在控制 TTY 直接运行 `approval grant` |
| `APPROVED` | 存在当前有效、与 Plan 完整绑定的 Approval | 重新运行 Preflight；仅 `READY` 的受支持 VM、固定 cluster、连续尾 Worker node 或独立 node recovery Plan 可 Apply |
| `CLAIMED` | Approval 已被唯一 Operation 消费 | 使用 `operation get` 查看，不要重复 grant 或 Apply |
| `REVOKED` | Admission 槽中存在有效 Revocation | 不能重新批准同一 Plan；重新生成 Plan |
| `EXPIRED` | Approval TTL 已到期 | 不能续期或覆盖；重新生成 Plan 并重新批准 |
| `INVALID` | Approval/Admission/Plan 绑定、摘要、Schema 或存储安全无法被证明 | 停止变更流程，收集元数据和脱敏证据；不编辑原工件，在确认原因后生成新 Plan |

`approval get/list` 是只读命令，可以在自动化中查询。正常的`approval grant/revoke` 是人类专用写操作；Skill、MCP、pipe、`expect` 和任何伪造 TTY 的方式都不受支持。开发/测试流水线只有在使用`upmctl_test`标签候选制品、设置精确环境授权变量，并同时传入`--test-auto --log-file`时，才能使用独立的自动批准路径；该路径会写入明确的`test-auto-approval-v1`审计标签，不改变生产/普通构建的人类边界。

`environment adopt`同样是人类专用信任边界写操作。出现拒绝时先检查config、`.vagrant/machines/k8s-N/libvirt/id`闭合集合、UUID唯一性、provider目录和`.upmctl`是否已存在；不要手工创建`state.json`或用自动化模拟TTY。

### 7.2 `UPMCTL_HUMAN_TTY_REQUIRED`

常见原因：

- 进程在 CI、后台 job、cron 或无 PTY 的 SSH session 中运行。
- `/dev/tty` 不可打开，或输入/输出端点不是支持 terminal ioctl 的字符设备。
- 命令被容器、IDE task runner 或自动化 wrapper 启动，没有控制终端。

诊断：

```bash
tty
test -r /dev/tty && test -w /dev/tty
ls -l /dev/tty
```

处理：在运行 `upmctl` 的那台主机上，由工程师直接进入交互式终端后重试。不要将 reason/challenge 管道输入。远程操作时必须由终端会话正常分配控制 TTY，而不是由 agent 代替人类输入。

另外：

- reason 必须非空；challenge 必须大小写完全一致。
- 单行交互输入上限为 4096 bytes。
- 通过 `sudo` 运行时，记录的 actor 是实际 effective UID 对应用户。除非这是期望的审计身份，否则不要为了绕过文件权限而使用 `sudo`。
- 本地 OS/TTY 观察是审计证据，不是密码学强身份认证。

## 8. 常见错误码

CLI 退出码契约为：`0` 表示 SUCCEEDED/NOOP/ACTION_REQUIRED 或可信的 Operation 查询，`2` 表示用法错误，`3` 表示环境/前置条件/安全策略 BLOCKED，`4` 表示外部依赖失败，`5` 表示 PARTIAL，`6` 表示 INTERRUPTED 或仍在进行，`70` 表示内部错误。

### 8.1 CLI 错误 envelope

| 错误码 | exit | 常见原因 | 首选处理 |
| --- | ---: | --- | --- |
| `UPMCTL_USAGE` | 2 | 命令树、ID、`--node`、输出格式或 timeout 不合法 | 检查 `capabilities`和 CLI 契约；Plan ID 必须是 `plan-` + 64 位小写 hex，Approval ID 类似 |
| `UPMCTL_LOG_OPEN_FAILED` | 70 | `--log-file` 父目录不存在/是 symlink，目标是 symlink、非普通文件、已有非 `0600` 文件，或打开权限不足 | 核对父目录和文件身份；新文件由 CLI 以 `0600` 创建，已有文件必须预先是安全 `0600` 普通文件 |
| `UPMCTL_LOG_WRITE_FAILED` | 70 | JSONL 事件追加、短写或同步到文件失败 | 检查可写性、磁盘空间、inode/配额、只读文件系统和 I/O 错误；不要将显式日志请求静默降级为无日志运行 |
| `UPMCTL_NOT_IMPLEMENTED` | 3 | 调用直接 VM 生命周期、Addon、MCP 或其他当前未开放命令 | 运行 `capabilities`；不要回退到 legacy 脚本由 agent 自动执行 |
| `UPMCTL_PLAN_ONLY_CAPABILITY` | 3 | 尝试 Approval 或 Apply 一个不在 M1 精确执行范围内的 `vm.stop` / `vm.restart` Plan（例如 R3 `k8s-2`） | 保存安全 Plan、Approval 和 Preflight；不得以底层命令绕过范围边界 |
| `UPMCTL_PLAN_CONTRACT_STALE` | 3 | 升级前遗留的未 Claim 四步 `node.add` Plan 缺少 Guest Baseline，已不属于当前执行合同 | `plan get` 仅用于审计；重新观察现场并生成新五步 Plan、新的人类 Approval，不编辑或复用旧工件 |
| `UPMCTL_ENVIRONMENT_COMMAND_OUTCOME_UNKNOWN` / `UPMCTL_ENVIRONMENT_POSTCONDITION_UNKNOWN` | 6/5 | cluster/node 固定命令超时、被取消或执行后现场无法证明 | 读取 `operation get`；保留 `PARTIAL`/`INTERRUPTED` 现场，不重放命令，按 Operation journal 进行人工恢复 |
| `UPMCTL_NODE_ADD_PRECONDITION_FAILED` | 3 | 新 VM receipt/身份/SSH 不完整，或 facts/scale 试图绕过 Guest Baseline receipt | 停止当前动作并读取 Operation；不得直接 provision/scale，按 partial node.add 的独立 recovery Plan 处理 |
| Operation terminal reason `ENVIRONMENT_GUEST_BASELINE_FAILED` | 5 | Guest Baseline 命令失败、超时、被信号终止、结果未知，或命令成功但时区/RTC/NTP/chronyd/swap/firewalld/VG 的结构化后置证据不完整；终态必须为 `PARTIAL/MAY_HAVE_STARTED` | 先检查 journal 的 Guest Baseline `COMMAND_COMPLETED` outcome；仅当命令 exit 0 时才会有 `target.guestBaseline` 后置证据。不得进入 facts/scale，使用新的 recover-add Plan 清理后重新规划 |
| `UPMCTL_LIFECYCLE_RESUME_UNAVAILABLE` | 3 | 对已开始或终态的普通Worker vm.stop/vm.restart、node 或 environment Operation 请求resume | 读取immutable Operation journal；不得重放或补偿cordon、drain、halt、start、uncordon或环境步骤 |
| `UPMCTL_LIFECYCLE_SCHEDULING_STATE_UNSUPPORTED` / `UPMCTL_LIFECYCLE_BOOT_ID_UNAVAILABLE` | 3 | 节点已cordoned，或fresh Node boot ID不足以安全执行 | 保留现场并修复观察/选择新的维护窗口；不要自动uncordon或重复Apply |
| `UPMCTL_KUBECONFIG_INVALID` | 3 | 绑定 kubeconfig 缺失、不是安全普通文件，或在 canonicalization 中身份变化 | 恢复 digest-bound kubeconfig；不要手工改写 Plan 或绕过到裸 kubectl |
| `UPMCTL_CONTEXT_NOT_FOUND` | 3 | 当前目录无法发现仓库/工作区 | 传递工作区绝对路径，运行 `context discover` |
| `UPMCTL_WORKSPACE_NOT_FOUND` | 3 | 没有找到部署工作区或 `config.rb` | 检查 `Vagrantfile` 和 `vagrant/config.rb` |
| `UPMCTL_HUMAN_TTY_REQUIRED` | 3 | adopt/grant/revoke不在本地控制TTY运行 | 由人类在本机交互终端直接运行；禁止pipe、CI、Skill、MCP和伪造TTY |
| `UPMCTL_TEST_AUTO_APPROVAL_DISABLED` | 3 | 普通发布构建尝试使用`approval grant --test-auto` | 使用显式`upmctl_test`候选制品；生产构建不支持自动批准 |
| `UPMCTL_TEST_AUTO_APPROVAL_NOT_AUTHORIZED` / `UPMCTL_TEST_AUTO_APPROVAL_ENVIRONMENT_MISMATCH` | 3 | 测试自动批准开关缺失，或环境ID不等于精确授权值 | 仅在一次性测试任务中设置`UPMCTL_TEST_AUTO_APPROVAL=1`和`UPMCTL_TEST_ENVIRONMENT_ID`；核对工作区后重试 |
| `UPMCTL_TEST_AUTO_APPROVAL_LOG_REQUIRED` | 2 | 自动批准未指定私有审计日志 | 使用`--log-file`，父目录存在且日志文件为0600普通文件 |
| `UPMCTL_ENVIRONMENT_ALREADY_CONTROLLED` | 3 | workspace已有state或其他`.upmctl`控制状态 | 检查现有状态；Adopt不覆盖、合并或迁移任何控制工件 |
| `UPMCTL_PROVIDER_UNSUPPORTED` / `UPMCTL_VAGRANT_METADATA_INVALID` | 3 | provider不是纯libvirt，或节点/UUID metadata不闭合 | 修复legacy Vagrant metadata，确保仅有config声明节点、每节点单一libvirt provider和唯一合法UUID |
| `UPMCTL_WORKSPACE_UNTRUSTED` | 3 | 工作区是 legacy read-only 或 Managed State 无效 | 检查 `context.data.trust/findings`；按受控流程迁移/修复 Managed Environment |
| `UPMCTL_CONFIG_INVALID` | 3 | `config.rb` 不安全、不完整、不合法或 digest 漂移 | 运行 `config validate --output json`，处理 findings；不执行未支持 Ruby |
| `UPMCTL_CONFIG_SOURCE_UNSAFE` | 3 | 声明式source/target含symlink、非普通文件、路径身份变化、超限或不存在的父目录 | 使用现有真实目录中的明确普通文件；不要使用`/var`等逻辑路径或`-`/FIFO/设备 |
| `UPMCTL_CONFIG_EXISTS` | 3 | `config init`目标已存在，或并发调用已先成功发布 | 不覆盖或手工替换；先运行`config validate --file FILE`审阅已有文件，需新配置时选择新路径 |
| `UPMCTL_SECRET_REFERENCE_INVALID` | 3 | 声明式配置中的secret reference形状不受支持 | 仅使用支持的`localFile`引用形状；不要在配置中放入秘密值 |
| `UPMCTL_ENVIRONMENT_CONFIG_REQUIRED` | 3 | 已接管workspace缺少`.upmctl/environment-config.json`，或Plan没有typed配置摘要绑定 | 评审与legacy见证一致的EnvironmentConfig，并用`config init`发布固定目标后重新生成Plan |
| `UPMCTL_ENVIRONMENT_CONFIG_UNSAFE` | 3 | typed配置不是稳定普通非symlink文件，父路径/文件身份变化，或文件超限等安全读取条件不满足 | 修复真实路径链、文件类型、大小和稳定性；`config init`生成目标时固定使用`0600`，但现有source读取不会以属主/模式错误单独产生本错误；不要手工替换已绑定Plan的文件 |
| `UPMCTL_ENVIRONMENT_CONFIG_INVALID` | 3 | typed配置无法严格解码、规范化或通过语义校验 | 对source运行`config validate --file`并修复findings，再发布新目标和生成新Plan |
| `UPMCTL_ENVIRONMENT_CONFIG_MISMATCH` | 3 | environmentId或provider/topology/virtualization/network/Kubernetes/data-disk/proxy presence与Managed Environment或legacy `config.rb`不一致 | 同时审阅state、typed配置和legacy见证；保持三者同一环境后生成新Plan |
| `UPMCTL_ENVIRONMENT_CONFIG_DRIFT` | 3 | typed配置在Plan生成后发生变化 | 保留旧Plan证据，不覆盖配置或Plan；审阅当前配置并生成新Plan和新Approval |
| `UPMCTL_MANAGED_STATE_INVALID` | 3 | `.upmctl/state.json` 不是安全普通文件、身份/摘要无效或读取期间变化 | 停止规划，核对 Managed State 和受管文件；不手工伪造 digest |
| `UPMCTL_VM_NOT_FOUND` | 3 | NODE 不在联合观察结果中 | 先运行 `vm list`，使用列出的精确名称 |
| `UPMCTL_STATUS_FAILED` / `UPMCTL_VM_OBSERVE_FAILED` | 4 | 外部只读观察返回未被容错的失败 | 分别直接复现 Vagrant、virsh、kubectl 命令，检查用户和环境 |
| `UPMCTL_INTERRUPTED` | 6 | timeout 或 context 取消 | 定位慢依赖，在可控范围内增加正 timeout |
| `UPMCTL_PLAN_NOT_FOUND` | 3 | 当前工作区下没有该 Plan | 确认工作区和 Plan ID；必要时生成新 `ACTION_REQUIRED` Plan |
| `UPMCTL_PLAN_INVALID` | 3 | Plan Schema、摘要、ID、TTL、封闭 step 模板或绑定被破坏 | 保留证据，不编辑原 Plan，重新生成 |
| `UPMCTL_PLAN_STORE_UNSAFE` | 3 | Plan 目录/文件的权限、symlink、路径或身份不安全 | 检查 `.upmctl/plans` 的 0700/0600 和真实路径；警惕篡改 |
| `UPMCTL_PLAN_STORE_FAILED` / `UPMCTL_PLAN_FAILED` / `UPMCTL_PREFLIGHT_FAILED` | 4/70 | 存储 I/O、摘要或内部生成失败 | 保留 requestId、完整 JSON、版本、磁盘/文件系统信息并升级支持 |
| `UPMCTL_PREFLIGHT_BLOCKED` | 3 | Approval 要求的前置 Preflight 不是 `PASSED` | 处理 `details.blockers`；若 basis 改变则重新生成 Plan |
| `UPMCTL_HUMAN_TTY_REQUIRED` | 3 | 没有可用控制 TTY | 由人类在当地交互终端直接运行 |
| `UPMCTL_HUMAN_INTERACTION_FAILED` | 3 | reason/challenge 读写失败、空 reason、输入关闭或超限 | 检查 TTY，使用非空简短单行 reason 重试 |
| `UPMCTL_APPROVAL_NOT_CONFIRMED` / `UPMCTL_REVOCATION_NOT_CONFIRMED` | 3 | challenge 未精确匹配 | 重新阅读摘要，由同一人在 TTY 中精确输入 |
| `UPMCTL_ACTOR_OBSERVE_FAILED` | 4 | effective UID 无法解析为本地账号，或 hostname 获取失败 | 修复本地账号/NSS 或主机名解析后重试 |
| `UPMCTL_APPROVAL_NOT_FOUND` | 3 | Approval ID 不存在于当前工作区 | 运行 `approval list`，检查工作区和 ID |
| `UPMCTL_APPROVAL_EXISTS` | 3 | 同一 Plan 已有不可变 Approval | 查看已有 Approval；不能覆盖、续期或重新批准 |
| `UPMCTL_APPROVAL_REVOKED` / `UPMCTL_APPROVAL_EXPIRED` | 3 | 该 Plan 的 Approval 已撤销/过期 | 生成新 Plan 并重新批准 |
| `UPMCTL_APPROVAL_INVALID` | 3 | Approval 内容、摘要或 Plan 绑定无效 | 保留证据并停止使用该工件；生成新 Plan |
| `UPMCTL_APPROVAL_STORE_UNSAFE` / `UPMCTL_ADMISSION_STORE_UNSAFE` | 3 | 控制状态路径、类型、权限或身份不安全 | 检查 0700/0600、symlink 和路径逃逸；保留可疑证据 |
| `UPMCTL_APPROVAL_STORE_FAILED` / `UPMCTL_ADMISSION_STORE_FAILED` | 4 | 控制状态 I/O 或原子发布失败 | 检查磁盘空间、文件系统和工作区可写性，保留完整错误 |
| `UPMCTL_ADMISSION_INVALID` | 3 | Admission 存储 key、kind、Plan 绑定或工件内容无效 | 停止使用该工件，保留证据并升级支持 |
| `UPMCTL_ADMISSION_CONFLICT` | 3 | 同一 Plan 的唯一 Admission 槽已有不可变工件 | 查看现有 Revocation/Claim，不覆盖 |
| `UPMCTL_PLAN_ALREADY_CLAIMED` | 3 | Admission 中存在有效 Plan Claim | 查看关联 Operation；Claim 已单次消费 Approval，不能撤销或重新批准 |
| `UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID` | 3 | 普通`node.remove`的四文件publication与Plan、Approval、Claim、Operation、target、fencing、marker或摘要不能精确绑定 | 立即停止；不得新建Plan/Approval、删除工件或重放底层命令。保留Operation、manifest/marker元数据和runtime日志，按支持流程升级 |
| `UPMCTL_RECOVERY_PUBLICATION_PENDING` | 6 | 精确publication存在，但本地文件尚未能安全收敛或锁暂时不可用 | 仅在同一已Claim的普通`node.remove` Plan 上重试同一`apply --plan-id`；不得替换Plan/Approval或执行Vagrant/Kubespray/kubectl mutation |
| `UPMCTL_RECOVERY_PUBLICATION_POSTCONDITION_FAILED` | 3 | fresh Vagrant/libvirt/Kubernetes只读观察无法证明已destroy节点缺失 | 停止重试并恢复三源只读观察；不得把减少后的config当作缺失证明，也不得重放destroy |

### 8.2 Preflight blocker 代码

Preflight 的 `data.blockers` 不是顶层错误 envelope，但同样是稳定诊断代码。常用分组：

- Plan：严格读取损坏工件时使用顶层`UPMCTL_PLAN_INVALID`；对已安全解码的内存校验投影可使用`UPMCTL_PLAN_TAMPERED` blocker；时间类为`UPMCTL_PLAN_EXPIRED`、`UPMCTL_PLAN_TIME_INVALID`。
- Environment：`UPMCTL_ENVIRONMENT_MISMATCH`、`UPMCTL_ENVIRONMENT_UNKNOWN`。
- Config：`UPMCTL_CONFIG_DRIFT`、`UPMCTL_CONFIG_INVALID`、`UPMCTL_CONFIG_UNAVAILABLE`。
- Managed State：`UPMCTL_MANAGED_STATE_DRIFT`、`UPMCTL_MANAGED_STATE_INVALID`、`UPMCTL_MANAGED_STATE_UNAVAILABLE`。
- Observed State：`UPMCTL_OBSERVED_STATE_UNSAFE`、`UPMCTL_OBSERVED_STATE_DRIFT`、`UPMCTL_OBSERVED_STATE_INVALID`、`UPMCTL_OBSERVED_STATE_UNAVAILABLE`。
- 生命周期范围：R3 `k8s-2`、`k8s-1`、非 allowlist 或其他不满足 M1 门槛的目标返回相应 lifecycle blocker 或 `UPMCTL_PLAN_ONLY_CAPABILITY`；普通 Worker `k8s-3..k8s-8` 的 R2 Plan 可在 Approval 和 fresh READY 后执行。cluster/node 环境 Plan 还必须满足固定拓扑和尾部规则。
- Approval：`UPMCTL_APPROVAL_MISSING`、`UPMCTL_APPROVAL_REVOKED`、`UPMCTL_APPROVAL_EXPIRED`、`UPMCTL_APPROVAL_INVALID`。

`UPMCTL_PLAN_ONLY_CAPABILITY`不能通过修改环境消除：它明确表示目标不在当前 M1 lifecycle 执行范围内，而不是普通 Worker stop/restart 能力整体未发布。对所有受支持 Apply，环境锁和并发控制都是协议的一部分；若返回相关错误，应检查当前 Operation 和 lock，而不是绕过 CLI。`PARTIAL`/`INTERRUPTED` Operation 必须保留现场，不能重复 Apply。普通Worker vm.stop/vm.restart、node和environment Operation不支持resume；固定cluster start/stop/restart只允许通过其持久化step receipt和fresh观察执行action-specific resume，遇到未知回执、身份/拓扑漂移或并发fencing失败必须停止，不得重放命令。

### 8.3 普通 node.remove 四文件 publication 中断

此路径只适用于已存在同一Claim和成功VM-destroy receipt的普通`node.remove`。它不是
故障通用修复或公开`operation resume`。先收集只读证据：

```bash
upmctl operation get "$OPERATION_ID" --workspace "$WORKSPACE" --output json
upmctl context discover --workspace "$WORKSPACE" --output json
find "$WORKSPACE/.upmctl/publications" -maxdepth 3 -exec ls -ld {} \;
```

不要读取或修改blob内容，不要删除`active.json`、`committed`、manifest、Plan、Approval、
Claim或journal。若CLI给出`UPMCTL_RECOVERY_PUBLICATION_PENDING`且其错误details仍指向同一
Operation，可使用同一`PLAN_ID`重复`apply`；CLI会重新取得Environment锁并自行决定是否能
继续。若返回INVALID、DRIFT或POSTCONDITION_FAILED，停止重试并升级支持。无论哪种结果，
禁止手工运行`vagrant destroy`、Kubespray `remove_node.yml`、Ansible或kubectl mutation。

## 9. 支持包收集

### 9.1 默认低敏支持包

下面的示例不复制 `.upmctl` 原始工件，不运行 Plan/Approval 写操作，也不包含 kubeconfig 内容。`status` 和 `vm list` 会调用只读观察依赖。

```bash
WORKSPACE="/absolute/path/to/workspace"
BUNDLE="upmctl-support-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir -m 700 "$BUNDLE"
RUNTIME_LOG="$BUNDLE/runtime.jsonl"

upmctl --log-file "$RUNTIME_LOG" --output json version \
  >"$BUNDLE/version.json" 2>"$BUNDLE/version.error.json"
upmctl --log-file "$RUNTIME_LOG" --output json capabilities \
  >"$BUNDLE/capabilities.json" 2>"$BUNDLE/capabilities.error.json"
upmctl --log-file "$RUNTIME_LOG" --workspace "$WORKSPACE" --output json context discover \
  >"$BUNDLE/context.json" 2>"$BUNDLE/context.error.json"
upmctl --log-file "$RUNTIME_LOG" --workspace "$WORKSPACE" --output json config validate \
  >"$BUNDLE/config-validation.json" 2>"$BUNDLE/config-validation.error.json"
upmctl --log-file "$RUNTIME_LOG" --workspace "$WORKSPACE" --timeout 2m --output json status \
  >"$BUNDLE/status.json" 2>"$BUNDLE/status.error.json"
upmctl --log-file "$RUNTIME_LOG" --workspace "$WORKSPACE" --timeout 2m --output json vm list \
  >"$BUNDLE/vm-list.json" 2>"$BUNDLE/vm-list.error.json"

command -v vagrant virsh kubectl >"$BUNDLE/dependency-paths.txt" 2>&1
vagrant --version >"$BUNDLE/vagrant-version.txt" 2>&1
virsh --version >"$BUNDLE/virsh-version.txt" 2>&1
kubectl version --client >"$BUNDLE/kubectl-client-version.txt" 2>&1
date -u >"$BUNDLE/time-utc.txt"
uname -a >"$BUNDLE/uname.txt"

find "$WORKSPACE/.upmctl" -maxdepth 3 -type l -print \
  >"$BUNDLE/control-state-symlinks.txt" 2>&1
find "$WORKSPACE/.upmctl" -maxdepth 3 -exec ls -ld {} \; \
  >"$BUNDLE/control-state-metadata.txt" 2>&1
```

`runtime.jsonl` 只包含七个允许字段，可用 `requestId` 与各 JSON envelope 关联；它不包含底层命令原始输出，不能代替上述诊断附件。打包前必须人工检查每个文件。确认可分享后：

```bash
tar -czf "${BUNDLE}.tar.gz" "$BUNDLE"
```

### 9.2 指定 Plan 的诊断附件

仅在工单需要时增加：

```bash
upmctl --workspace "$WORKSPACE" --output json plan get "$PLAN_ID" \
  >"$BUNDLE/plan-inspection.json" 2>"$BUNDLE/plan-inspection.error.json"
upmctl --workspace "$WORKSPACE" --output json plan validate "$PLAN_ID" \
  >"$BUNDLE/plan-validation.json" 2>"$BUNDLE/plan-validation.error.json"
upmctl --workspace "$WORKSPACE" --timeout 5m --output json preflight --plan-id "$PLAN_ID" \
  >"$BUNDLE/preflight.json" 2>"$BUNDLE/preflight.error.json"
upmctl --workspace "$WORKSPACE" --output text approval list --plan-id "$PLAN_ID" \
  >"$BUNDLE/approval-status.txt" 2>"$BUNDLE/approval-status.error.txt"
```

此处故意使用 text `approval list`，因为 JSON 列表包含完整 Approval 工件，可能泄露 reason、用户名、主机名和其他审计字段。如果支持人员确实需要完整工件，必须经授权后使用 JSON，再脱敏。

### 9.3 敏感信息脱敏

支持包中可能包含：

- 工作区绝对路径、本地用户名和主机名。
- VM/domain UUID、Kubernetes Node UID、IP、SSH host/port 和磁盘源路径。
- `environmentId`、Plan/Approval/Revocation ID 及摘要。
- Approval/revocation reason、actor 和 human-presence 元数据。
- kubeconfig 中的 API endpoint、client certificate/key/token（不应收集原文）。

脱敏原则：

1. 不把 kubeconfig、SSH private key、token、证书私钥或 `.vagrant` 全量目录放入支持包。
2. 优先删除字段，不用另一个看似真实的值替换。如果必须保留相同对象的关联性，使用工单内稳定假名，例如 `node-A`、`host-A`。
3. 不修改工作区内的原工件；只对支持包副本脱敏。
4. 如果需要验证摘要/绑定问题，脱敏会破坏内容摘要。此时应在受控渠道中传递原始工件，或由支持人员在环境内远程观察，不要将脱敏副本冒充为可校验原件。
5. 传输前再次扫描常见秘密字段：

```bash
rg -n -i 'token|password|secret|private.?key|client-key-data|authorization|bearer' "$BUNDLE"
```

## 10. 升级支持的最小信息

向开发/平台团队升级时，至少提供：

- 问题发生时间及时区，以及 `date -u` 输出。
- 完整命令形式（脱敏路径）、exit code、requestId。
- `upmctl version` 和 `capabilities` 输出。
- 完整 JSON 错误 envelope，包括 `details` 和 `remediation`。
- `context discover`、`config validate` 以及相关 `status/vm list/plan validate/preflight` 输出。
- 底层依赖版本，以及用相同用户和环境复现的只读命令结果。
- 是否存在 symlink、权限异常、磁盘满、只读文件系统或工件被手工修改。
- 对 Plan/Approval 问题，提供 ID、状态、过期时间和脱敏后的 blocker/basis；不默认提供 reason 或完整 actor 信息。

如果出现 exit 70、同一工件在无现场变化时摘要不稳定、原子发布后读回失败、文件身份竞态或无法解释的 `INVALID`，应停止 Approval 和后续变更准备，保留现场并立即升级。
