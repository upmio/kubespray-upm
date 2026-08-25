# upmctl 使用手册

本文面向在测试环境中使用 `upmctl` 的平台工程师、Kubernetes 工程师和运维工程师，说明 M1 当前已交付的观察、规划、审批、执行、验证和报告能力。

> **重要边界**：当前版本提供 legacy 工作区安全接管、配置初始化/校验、VM 与 Kubernetes 节点只读观察、固定拓扑集群生命周期、尾部 Worker 增减、普通 Worker 生命周期、终态失败node Operation的独立恢复Plan，以及 verify/report。cluster deploy/destroy、node add/remove/recovery 和 cluster start/stop/restart 均通过固定执行器串联 Vagrant、Kubespray 和 kubectl；每一步都必须重新观察并写入 Operation journal。`vm.stop` / `vm.restart` 仍只允许受管 libvirt 普通 Worker `k8s-3..k8s-8`，`k8s-1` 和 R3 `k8s-2` 的生命周期严格拒绝。所有变更必须由人类在本机控制 TTY 完成 Approval，再由用户明确请求 Apply；固定 cluster start/stop/restart 支持按持久化 receipt 和 fresh observation 的 action-specific resume，普通Worker lifecycle、node和environment Operation不支持resume。Addon、MCP、任意参数透传和通用 VM create/destroy 仍不支持。Plan 和 Approval 本身仍是控制面工件，不代表目标环境已经发生变更。

## 1. 开始之前

在尚未安装Vagrant、OpenSSH、virsh、kubectl或尚未准备工作区时，可以先使用离线帮助：

```bash
upmctl help
upmctl --help
upmctl -h
upmctl help environment
upmctl help config
upmctl help vm
upmctl help plan
upmctl help approval
upmctl help apply
upmctl help operation
```

这些帮助入口只输出稳定纯文本，不发现或读取工作区，不执行外部命令，不打开控制TTY，也不创建`.upmctl`控制状态。即使传入`--output json`，帮助仍为面向人类的纯文本；默认不写日志，只有显式传入`--log-file`时才写最小化生命周期日志。`help approval`用于确认人类TTY审批边界，`help plan`、`help apply` 和 `help operation`用于确认当前动作的精确执行范围。

完成部署后，先确认二进制可执行并检查当前能力，而不要根据文档或版本号推测命令是否可用：

```bash
command -v upmctl
upmctl version
upmctl capabilities --output json
```

真实环境观察还要求当前用户能够运行环境中的只读依赖命令：

- `vagrant status --machine-readable`；
- 对 running VM 执行 `vagrant ssh-config NODE` 和固定的 `vagrant ssh NODE -c true` 可达性探针；
- `virsh --connect qemu:///system list`、`virsh --connect qemu:///system domstate`、`virsh --connect qemu:///system dominfo` 和 `virsh --connect qemu:///system domblklist`；
- 使用工作区 kubeconfig 执行 Kubernetes API 只读查询；
- 读取工作区中的 `Vagrantfile`、`vagrant/config.rb`、`.vagrant/`、kubeconfig 和 `.upmctl/state.json`。

`environment adopt`及正常Approval的`grant/revoke`要求人类直接使用本机控制终端；管道、后台任务、CI、Skill、MCP或伪造TTY均不能完成这些信任/审批写操作。开发/测试专用的`upmctl_test`候选制品可在精确环境授权、`UPMCTL_TEST_AUTO_APPROVAL=1`和私有`--log-file`同时满足时使用`approval grant --test-auto`，但该Approval会明确标注为自动化审计证据，不适用于生产或普通release binary。

## 2. 核心概念

### 2.1 Deployment Workspace

Workspace 是一个实际部署实例的根目录，至少包含：

```text
<workspace>/
├── Vagrantfile
└── vagrant/
    └── config.rb
```

推荐每次都显式传递绝对路径：

```bash
export WORKSPACE=/absolute/path/to/deployment/workspace
upmctl context discover --workspace "$WORKSPACE" --output json
```

如果未传 `--workspace`，CLI 会按以下顺序发现：

1. 从当前目录向父目录查找 deployment workspace；
2. 找到仓库根目录后，检查标准目录 `vagrant_setup_scripts/kubespray-upm`；
3. 只能发现仓库但找不到 workspace 时，返回 repository-only 上下文；
4. 都无法发现时返回错误。

自动化、Skill 和生产式运维流程应始终显式传递 `--workspace`，防止在错误环境中读取状态。

### 2.2 Managed Environment 与信任状态

`.upmctl/state.json` 把 workspace、关键文件摘要和 VM 的 libvirt UUID 绑定为一个 Managed Environment。

| Trust | 含义 | 允许的行为 |
| --- | --- | --- |
| `MANAGED_VALID` | Managed State 完整，路径和摘要绑定有效 | 可执行完整只读观察；mutation Plan 还要求已发布且与legacy见证一致的typed EnvironmentConfig |
| `LEGACY_UNTRUSTED_READONLY` | 没有 `.upmctl/state.json` | 只允许被动 `context discover`、`config validate` 和有限 `status`；不加载 Ruby、Vagrantfile 或 kubeconfig 执行观察 |
| `INVALID` | Managed State 存在但损坏、摘要漂移或身份不匹配 | 停止目标环境操作，按错误 remediation 修复 |
| `UNKNOWN` | 只找到仓库或上下文不足 | 显式指定正确 workspace |

不要手工编辑 `.upmctl/state.json`、Plan、Approval 或 Admission 文件来绕过校验。

Legacy环境可由人类运行以下命令接管：

```bash
upmctl environment adopt --environment-id env-lab-01 --workspace "$WORKSPACE"
```

Adopt只验证安全完整config和现有libvirt Vagrant metadata并原子创建Managed State；不运行Vagrant、virsh、kubectl，不修改VM或Kubernetes。TTY会显示所有绑定摘要/UUID并读取reason和typed challenge。已有任何`.upmctl`状态、非libvirt/mixed provider、缺失/未知节点、非法/重复UUID或symlink都会被拒绝。

### 2.3 声明式环境配置（Phase 3b）

声明式输入或刚完成Adopt的legacy环境，都必须先在代码审查中准备完整的`EnvironmentConfig`
YAML或JSON，再生成规范化的私有JSON文件。Adopt不会从`config.rb`静默转换typed配置；
接管场景的目标路径必须是`$WORKSPACE/.upmctl/environment-config.json`，且内容必须与
legacy兼容见证完全一致。仅提前准备尚未接管环境的配置时可以选择其他私有目标，但这不会
创建workspace、VM或集群。此命令不读取当前目录、不发现workspace、不检查宿主机资源或网络，也不会调用
Vagrant、virsh、Kubespray、kubectl、Helm 或 Shell：它不是部署命令。

```bash
export CONFIG_SOURCE=/secure/reviewed/environment-source.yaml
export CONFIG_FILE="$WORKSPACE/.upmctl/environment-config.json"

upmctl config init \
  --file "$CONFIG_FILE" \
  --from "$CONFIG_SOURCE" \
  --non-interactive \
  --output json \
  --request-id cfg-init-001

upmctl config validate --file "$CONFIG_FILE" --output json \
  --request-id cfg-validate-001
```

`CONFIG_FILE` 的父目录必须已存在且路径链不能含 symlink；目标文件必须此前不存在。成功后
它是权限恰为 `0600` 的普通文件，输出包含 `configDigest` 与资源摘要。相同的规范化输入会
得到相同摘要。CLI 只显示 secret provider、key 和引用文件名，不显示秘密值或完整引用路径。

显式 `config validate --file` 的 `schema`、`semantics` 为静态结果；`capacity`、`network`、
`secrets` 的 `NOT_CHECKED` 表示尚未检查，绝不能作为部署前置条件已通过。管理员也可在本地
控制 TTY 中运行 `upmctl config init --file "$CONFIG_FILE" --interactive`：向导只读取人工键入
的非秘密配置，显示脱敏摘要，并要求准确输入随机确认 challenge 后才以相同的 `0600`、无覆盖
边界发布文件。非 TTY 返回 `UPMCTL_INTERACTIVE_REQUIRED`；输入 `cancel` 或关闭终端返回
`UPMCTL_INTERRUPTED`。不要通过管道、环境变量或 stdin 模拟向导输入。

对接管环境，SOURCE的`metadata.environmentId`必须等于Adopt的环境ID，并显式匹配`config.rb`
中的provider、拓扑、guest OS、时区、资源、数据盘、网络、Kubernetes版本、CNI和features；
`subnet_split4=N`映射为`nodeAddressStart=N+1`。legacy任一代理字段非空时，typed配置必须包含
`spec.proxy`并只使用`localFile` secret reference，代理值不得写入EnvironmentConfig。应按
安全契约预创建由root或当前操作者拥有、权限为`0600`的秘密JSON文件；当前v0.1.3仍只静态校验
引用形状和legacy代理是否存在，不读取该文件，`secrets=NOT_CHECKED`不能证明值或权限有效。
当前legacy代理值仍由受审阅的`config.rb`提供给既有脚本流程。
缺少目标文件会使mutation Plan返回`UPMCTL_ENVIRONMENT_CONFIG_REQUIRED`，不一致则返回
`UPMCTL_ENVIRONMENT_CONFIG_MISMATCH`。`MANAGED_VALID`只证明环境身份有效，不替代typed绑定。

### 2.4 Observation

`status`、`vm list`、`vm status` 和 `vm inspect` 会关联以下只读事实：

- `vagrant` 机器状态；
- SSH endpoint 元数据和固定 `vagrant ssh NODE -c true` 的可达性结果；
- libvirt domain、UUID、电源状态、CPU、内存和磁盘；
- Kubernetes Node 是否存在、Ready 状态和 Internal IP；
- Vagrant、Managed State、libvirt 和 Kubernetes 之间的身份一致性。

`ssh-config` 只证明 endpoint 已配置，不能证明 SSH 可达。只有固定探针成功后 `sshState` 才是 `reachable`，running VM 才可能成为 `RUNNING_HEALTHY`；失败时为 `unavailable`/`RUNNING_DEGRADED`。该探针不接受用户命令、不读取 Guest 文件、不使用 `sudo`。`RUNNING_HEALTHY` 只表示当前实现覆盖的观察项一致，不等于 CNI、Addon、存储、Ingress 或业务服务已完成端到端验收。

### 2.5 Plan

当前可生成的 Plan 是：

```text
vm.start -> VirtualMachine/k8s-1 ... k8s-8
vm.stop -> VirtualMachine/k8s-1 ... k8s-8 (R2 only for eligible ordinary Workers)
vm.restart -> VirtualMachine/k8s-1 ... k8s-8 (R2 only for eligible ordinary Workers)
cluster deploy|destroy -> fixed Cluster (R3)
cluster start|stop|restart -> fixed Cluster (R3)
node add -> next contiguous tail Worker (R3)
node remove -> current tail Worker (R2)
node recover-add|recover-remove -> one terminal partial/interrupted node Operation (R2)
```

`plan vm start` 生成三种 disposition：

| Disposition | 含义 | 是否保存 Plan | 是否修改 VM |
| --- | --- | --- | --- |
| `NOOP` | VM 已满足 start 目标 | 否 | 否 |
| `BLOCKED` | 安全前置条件不满足 | 否 | 否 |
| `ACTION_REQUIRED` | 需要后续变更 | 是，保存 30 分钟 | 否 |

Plan 包含 Environment、Config、Managed State 和 Observed State 摘要，且绑定创建时间和过期时间。普通 Worker start 为 R1；`k8s-1` 和 `k8s-2` start 为 R2。stop/restart 还绑定最终 Kubespray inventory、Node UID/boot ID 和结构化 Pod/PDB/PV/PVC/StorageClass/VolumeAttachment disruption 证据；普通 Worker 风险为 R2、`k8s-2` 为 R3，`k8s-1` 单节点生命周期固定 BLOCKED。

新生成的 `node.add` Plan 必须固定为以下五步，不能删除、换序或传入其他 provisioner：

```text
VAGRANT_UP_NO_PROVISION
-> VAGRANT_GUEST_BASELINE
-> KUBESPRAY_FACTS
-> KUBESPRAY_SCALE
-> VERIFY_NODE_ADD
```

第二步在 Operation 中记为 `NODE_ADD_GUEST_BASELINE` / `VAGRANT_LIBVIRT_GUEST_BASELINE`。
`node.add` 是 R3。执行器只允许以下固定命名 provisioner，且不执行泛化 `shell` 或 `ansible`
provisioner：

```text
upmctl-rocky-network
upmctl-safe-storage-vg       # 仅 createVolumeGroup=true 时选择
upmctl-disable-swap
upmctl-disable-firewalld
upmctl-set-rtc-utc
upmctl-set-timezone
```

启用数据盘 VG 时，封闭 argv 精确为
`vagrant provision NODE --provision-with upmctl-rocky-network,upmctl-safe-storage-vg,upmctl-disable-swap,upmctl-disable-firewalld,upmctl-set-rtc-utc,upmctl-set-timezone`；
未启用时精确省略 `upmctl-safe-storage-vg`。该 argv 是不可传参的实现契约，不是建议管理员
手工执行的恢复命令。

当 `createVolumeGroup=true` 时，在 provision 命令前先执行固定只读 SSH 观察，并把
`storagePrecondition` 持久化到 `NODE_ADD_GUEST_BASELINE` journal。它只接受声明数量的
`/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-N`（N 从 0 连续编号）映射，
并验证唯一性、精确字节容量、非 root、未挂载、无签名/文件系统、不是已有 PV/VG、目标 VG
尚不存在；缺失、额外或任一不安全结果都以
`ENVIRONMENT_STORAGE_PRECONDITION_FAILED` 和 `PARTIAL/MAY_HAVE_STARTED` 停止，facts/scale
不会执行。Vagrant provisioner 随后对同一 allowlist 做 fail-closed 复核，只对精确设备数组
执行 `pvcreate`/`vgcreate`，不扫描其他非 root 磁盘、不使用 force/wipe。

命名 provisioner receipt 成功后再执行只读 Guest 探针。只有探针同时证明 typed 配置要求的
时区、`LocalRTC=no`、NTP 已启用并同步、chronyd active/enabled、swap 已关闭、firewalld
inactive，以及配置要求的数据盘 VG 已存在，才会进入 Kubespray facts/scale。命令退出 0
不能替代前置存储证据或结构化后置证据。

`vm.stop` / `vm.restart` 的 `ACTION_REQUIRED` 只表示证据和计划已经固定，绝不是立即停机授权。仅当目标是普通Worker `k8s-3..k8s-8`、fresh Preflight为`READY`并且人类在本机控制TTY完成Approval时，才可进入Apply。stop固定执行 `cordon -> drain -> halt`；restart固定执行 `cordon -> drain -> halt -> start -> 验证健康和新boot ID -> uncordon`。用户不能向这些工作流传入额外kubectl、Vagrant或virsh电源参数。

### 2.6 Preflight

`preflight` 会重新执行只读现场观察，并把当前三项 basis 与 Plan 进行比较：

- Config；
- Managed State；
- Observed State。

对受支持的普通Worker `vm.start`（R1）或`vm.stop`/`vm.restart`（R2，限
`k8s-3..k8s-8`）、固定cluster、连续尾Worker node add/remove或满足终态证据约束的独立
node recovery Plan，当全部新鲜检查、Approval和并发条件都满足时，Preflight才可能包含：

```text
preflightStatus=PASSED
applyDecision=READY
executionAvailable=true
```

这仍只是可失效的只读判断；Apply 会在环境锁内重新读取和重新观察。lifecycle Preflight还会重新验证inventory、disruption evidence、Node UID/InternalIP、boot ID和初始可调度状态；cluster/environment/node Preflight还会重新验证固定拓扑、身份、目标电源/拓扑条件。满足Approval及其他门槛的固定workflow可以返回`READY`；`k8s-1`单节点lifecycle以及R3 `k8s-2`单节点lifecycle仍保持 `BLOCKED` / `applyDecision=BLOCKED` / `executionAvailable=false`。

### 2.7 Approval

Approval 是对某个不可变 Plan 的本机人工意图证据。它绑定 Plan 摘要、Environment、action、target、risk、basis、reason、OS actor 观察和 typed challenge。

- 可申请人工审批的范围是普通 Worker R1 `vm.start`、普通 Worker `k8s-3..k8s-8` 的R2 `vm.stop` / `vm.restart`，固定 topology 的 R3 cluster deploy/destroy/start/stop/restart、R3 tail-worker node add、R2 tail-worker node remove，以及满足终态证据约束的R2 node recovery；
- 每个 Plan 最多一个 Approval，不能覆盖、续期或重复批准；
- Approval 有效期最长 10 分钟，且不会超过 Plan 的过期时间；
- Revocation 不修改原 Approval，而是创建独立 Admission 工件；
- TTY 和 OS actor 信息用于审计，不是密码学身份认证；
- `APPROVED` 只表示人工意图；只有 fresh Preflight 为 `READY` 的受支持动作才能 Apply。

## 3. 当前命令树

M1 已实现：

```text
upmctl version
upmctl capabilities
upmctl environment adopt --environment-id ENV_ID --workspace PATH
upmctl context discover
upmctl config init --file FILE --from SOURCE --non-interactive
upmctl config init --file FILE --interactive
upmctl config validate --file FILE
upmctl config validate
upmctl status
upmctl vm list
upmctl vm status [NODE]
upmctl vm inspect NODE
upmctl vm ssh NODE
upmctl node list
upmctl node status [NODE]
upmctl plan vm start|stop|restart --node NODE
upmctl plan cluster deploy|destroy|start|stop|restart
upmctl plan node add|remove [--node NODE]
upmctl plan node recover-add|recover-remove --operation-id OPERATION_ID [--node NODE]
upmctl plan get PLAN_ID
upmctl plan validate PLAN_ID
upmctl preflight --plan-id PLAN_ID
upmctl approval grant --plan-id PLAN_ID
upmctl approval get APPROVAL_ID
upmctl approval list [--plan-id PLAN_ID]
upmctl approval revoke APPROVAL_ID
upmctl apply --plan-id PLAN_ID
upmctl operation get OPERATION_ID
upmctl operation cancel OPERATION_ID
upmctl operation resume OPERATION_ID
upmctl verify
upmctl report generate
```

全局参数：

| 参数 | 默认值 | 用途 |
| --- | --- | --- |
| `--workspace PATH` | 自动发现 | 绑定准确的 deployment workspace |
| `--output text\|json\|jsonl` | `text` | 选择人类或机器输出 |
| `--request-id ID` | 自动生成 | 为一次调用指定可关联的请求 ID |
| `--timeout DURATION` | 无全局超时 | 限制外部只读观察时间，例如 `30s`、`2m` |
| `--log-file PATH` | 关闭 | 将本次调用的最小生命周期事件追加到独立 JSONL 日志 |
| `--no-color` | 无颜色 | 当前 text 本身不使用颜色；保留该开关便于脚本兼容 |

全局参数可以出现在命令参数前后，但为便于审计，建议统一放在业务参数之后。

`--log-file` 必须显式指定，CLI 默认不创建运行日志。它独立于 `--output`：业务结果仍只写 stdout，错误仍只写 stderr，日志不会混入业务 JSON envelope。日志父目录必须由运维人员预先创建为真实目录；新日志文件由 CLI 以 `0600` 创建，已有文件必须是权限恰好为 `0600` 的非 symlink 普通文件。

运行日志只包含 `logVersion`、UTC `timestamp`、`requestId`、规范化命令名、`event`、`exitCode` 和稳定 `errorCode`。它不记录命令参数值、workspace、Plan/Approval ID、完整 Plan/Approval/Admission、审批 reason、typed challenge、TTY 输入、环境快照或外部命令输出。显式请求日志后，如果日志路径不安全、父目录不存在、权限不正确或文件不可写，命令会失败，不会静默退回无日志模式。

## 4. Text、JSON 和 JSONL

### 4.1 Text

Text 面向终端中的人类阅读：

```bash
upmctl vm list --workspace "$WORKSPACE"
```

Text 字段和排版不是自动化兼容契约，不要用 `grep`、`awk` 或固定列位置解析。

### 4.2 JSON

JSON 面向脚本和 Agent。成功输出写入 stdout，并使用统一 envelope：

```json
{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "VMList",
  "requestId": "req-...",
  "timestamp": "2026-07-17T00:00:00Z",
  "data": {}
}
```

错误输出写入 stderr，结构为：

```json
{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "Error",
  "requestId": "req-...",
  "timestamp": "2026-07-17T00:00:00Z",
  "error": {
    "code": "UPMCTL_WORKSPACE_NOT_FOUND",
    "message": "deployment workspace was not found",
    "details": {},
    "remediation": "pass --workspace for the managed deployment"
  }
}
```

自动化必须同时保留 stdout、stderr、退出码和 `requestId`。

### 4.3 JSONL

`jsonl` 将单次调用的 envelope 压缩为一行，便于追加到结构化日志：

```bash
upmctl status \
  --workspace "$WORKSPACE" \
  --output jsonl \
  --request-id "operator-$(date +%Y%m%dT%H%M%S)" \
  >>upmctl-audit.jsonl
```

当前每次调用只输出一个结果对象；`jsonl` 不表示命令提供持续事件流。

这里的 `--output jsonl` 是业务结果格式，与 `--log-file` 的最小运行生命周期日志是两个独立数据流。前者写 stdout，后者只追加到显式指定的日志文件。

## 5. 十分钟快速上手

### 5.1 建立固定变量

```bash
export WORKSPACE=/absolute/path/to/deployment/workspace
export UPMCTL_OUTPUT=json
```

`UPMCTL_OUTPUT` 只是本文示例变量，CLI 不读取该环境变量；调用时仍需显式传 `--output "$UPMCTL_OUTPUT"`。

### 5.2 检查二进制和能力

```bash
upmctl version --output "$UPMCTL_OUTPUT"
upmctl capabilities --output "$UPMCTL_OUTPUT"
```

至少确认以下 capability 为 `available=true`：

```text
context.discover
config.validate
status
vm.observe.basic
vm.observe.full
vm.inspect
plan.vm.start
plan.vm.stop
plan.vm.restart
plan.get
plan.validate
preflight.plan
approval.manage
plan.apply
operation.get
operation.manage
executor.vm.start
vm.mutate
cluster.deploy
node.scale
verify
report.generate
```

同时确认以下能力仍为 `false`：

```text
addon.manage
mcp.server
```

### 5.3 准备可选运行日志

默认情况下可以跳过本节。如果需要把 CLI 调用与工单、测试记录或自动化任务关联，先预创建私有目录和 `0600` 日志文件：

```bash
export UPMCTL_LOG_DIR="$HOME/.local/state/upmctl"
export UPMCTL_LOG_FILE="$UPMCTL_LOG_DIR/runtime.jsonl"

install -d -m 700 "$UPMCTL_LOG_DIR"
touch "$UPMCTL_LOG_FILE"
chmod 600 "$UPMCTL_LOG_FILE"
```

使用同一个非敏感 `requestId` 关联业务输出、stderr 和运行日志：

```bash
REQUEST_ID=INC-20260717-001

upmctl status \
  --workspace "$WORKSPACE" \
  --output json \
  --request-id "$REQUEST_ID" \
  --log-file "$UPMCTL_LOG_FILE" \
  >/tmp/upmctl-status.json \
  2>/tmp/upmctl-status-error.json

jq --arg requestId "$REQUEST_ID" 'select(.requestId == $requestId)' \
  "$UPMCTL_LOG_FILE"
```

日志示例：

```json
{"logVersion":"upmctl.runtime/v1","timestamp":"2026-07-17T01:02:03Z","requestId":"INC-20260717-001","command":"status","event":"start","exitCode":null,"errorCode":null}
{"logVersion":"upmctl.runtime/v1","timestamp":"2026-07-17T01:02:04Z","requestId":"INC-20260717-001","command":"status","event":"complete","exitCode":0,"errorCode":null}
```

不要把 Plan ID、Approval ID、reason、challenge、用户名、凭据或其他敏感信息放入 `--request-id`。运行日志是故障关联线索，不是 Operation journal，也不能替代业务 JSON 和控制状态工件。

如果显式使用 `--log-file`，以下错误会在业务命令执行前或结束写日志时令调用失败：

- `UPMCTL_LOG_OPEN_FAILED`：父目录不存在、路径是 symlink/非普通文件、已有文件不是 `0600` 或当前用户无法打开；
- `UPMCTL_LOG_WRITE_FAILED`：磁盘空间、只读文件系统、配额或运行中写入失败。

修复日志路径后重新运行原命令，不要通过放宽文件权限或使用共享日志目录绕过检查。

### 5.4 发现并确认 workspace

```bash
upmctl context discover \
  --workspace "$WORKSPACE" \
  --output "$UPMCTL_OUTPUT" \
  --request-id onboarding-context
```

检查：

```bash
upmctl context discover --workspace "$WORKSPACE" --output json \
  | jq '.data | {workspace, environmentId, managed, trust, source, findings}'
```

继续 Plan 流程前，应满足：

```text
.data.workspace == $WORKSPACE 的规范化路径
.data.managed == true
.data.trust == "MANAGED_VALID"
.data.environmentId 非空
```

### 5.5 校验配置

```bash
upmctl config validate \
  --file "$WORKSPACE/.upmctl/environment-config.json" \
  --output json \
  | tee /tmp/upmctl-typed-config-validation.json

upmctl config validate --workspace "$WORKSPACE" --output json \
  | tee /tmp/upmctl-config-validation.json
```

对typed结果应确认：

```text
.data.valid == true
.data.findings 为空
.data.checks 中 schema/semantics 为 PASSED
.data.checks 中 capacity/network/secrets 为 NOT_CHECKED
```

`NOT_CHECKED`是明确边界，不得写成已通过。对legacy结果应确认：

```text
.data.validation.safe == true
.data.validation.valid == true
.data.validation.complete == true
```

解析器只接受受限语法 allowlist，不执行 `config.rb` 中的 Ruby 代码。出现 unsupported/unsafe finding 时，应修改配置来源并重新生成受管状态，不要尝试让 CLI 执行 Ruby。

显式`--file`验证typed schema/semantics，`--workspace`验证legacy兼容见证；两者都通过仍不
等于现场capacity/network/secrets已完成检查。Plan会绑定typed摘要并再次比较legacy见证，
fresh Preflight再检查现场事实和Approval。

### 5.6 查看总体状态

```bash
upmctl status \
  --workspace "$WORKSPACE" \
  --output json \
  --timeout 60s \
  | tee /tmp/upmctl-status.json
```

快速查看关键项：

```bash
jq '.data | {
  mode,
  health,
  observationComplete,
  managedState,
  cluster,
  vmSummary,
  findings
}' /tmp/upmctl-status.json
```

`health=HEALTHY` 仍需结合 `observationComplete=true` 和空/可接受的 findings 解读。

### 5.7 查看 VM

```bash
upmctl vm list --workspace "$WORKSPACE" --output text

upmctl vm status k8s-3 \
  --workspace "$WORKSPACE" \
  --output json \
  --timeout 60s

upmctl vm inspect k8s-3 \
  --workspace "$WORKSPACE" \
  --output json \
  --timeout 60s \
  | tee /tmp/upmctl-k8s-3.json
```

重点检查：

```bash
jq '.data | {
  name,
  expected,
  managed,
  health,
  consistency,
  vagrantState,
  libvirtState,
  kubernetesState,
  identity,
  power,
  network,
  resources,
  sources,
  findings
}' /tmp/upmctl-k8s-3.json
```

常见 VM health：

| Health | 处理方式 |
| --- | --- |
| `RUNNING_HEALTHY` | 当前观察项一致，且固定 SSH 探针成功；仍按需要验证业务层 |
| `RUNNING_DEGRADED` | 查看 sources 和 findings；endpoint 已配置但固定 SSH 探针未成功时也属于此状态 |
| `STOPPED` | 可以生成`vm.start` Plan；eligible普通Worker经人类Approval和fresh READY后可由Apply启动，固定角色节点仍受单节点lifecycle边界限制 |
| `MISSING` | 核实配置、Managed State、Vagrant metadata 和 libvirt inventory |
| `ORPHANED` | 存在非预期资源，停止计划流程 |
| `INCONSISTENT` | 身份或多源状态矛盾，停止计划流程 |
| `UNKNOWN` | 观察来源不完整，先恢复依赖可见性 |

## 6. Plan、Preflight 与 Approval 完整示例

以下流程用于真实测试环境。6.1至6.7只创建`.upmctl/plans`、`.upmctl/approvals`或
`.upmctl/admissions`下的控制工件，不修改VM或Kubernetes；6.8只有在明确变更授权、人类
Approval和fresh READY全部成立后才执行真实目标变更。

### 6.1 生成 VM start Plan

```bash
upmctl plan vm start \
  --node k8s-3 \
  --workspace "$WORKSPACE" \
  --output json \
  --timeout 60s \
  --request-id human-plan-k8s-3 \
  | tee /tmp/upmctl-plan.json
```

读取 disposition：

```bash
jq '.data | {
  planId,
  planDigest,
  environmentId,
  action,
  disposition,
  riskLevel,
  target,
  blockers,
  expectedDisruption,
  approvalScope,
  createdAt,
  expiresAt
}' /tmp/upmctl-plan.json
```

只在 `ACTION_REQUIRED` 时提取并继续使用 Plan ID：

```bash
DISPOSITION=$(jq -r '.data.disposition' /tmp/upmctl-plan.json)
PLAN_ID=$(jq -r '.data.planId' /tmp/upmctl-plan.json)

case "$DISPOSITION" in
  ACTION_REQUIRED)
    printf 'continue with Plan %s\n' "$PLAN_ID"
    ;;
  NOOP)
    printf 'target already satisfies vm.start; no Plan file was created\n'
    ;;
  BLOCKED)
    jq '.data.blockers' /tmp/upmctl-plan.json
    exit 3
    ;;
  *)
    printf 'unexpected disposition: %s\n' "$DISPOSITION" >&2
    exit 70
    ;;
esac
```

不要只根据命令退出码推断 Plan disposition，自动化必须读取结构化结果中的 `.data.disposition`。

### 6.2 查看不可变 Plan

```bash
upmctl plan get "$PLAN_ID" \
  --workspace "$WORKSPACE" \
  --output json \
  | tee /tmp/upmctl-plan-inspection.json
```

检查 `.data.expired` 和 `.data.executionAvailable`。Plan 过期后仍可读取用于审计，但不能再批准。

### 6.3 校验本地绑定

```bash
upmctl plan validate "$PLAN_ID" \
  --workspace "$WORKSPACE" \
  --output json \
  | tee /tmp/upmctl-plan-validation.json
```

`plan validate` 校验工件完整性、30 分钟 TTL、时间、Environment、Config 和 Managed State 绑定；它**不会重新观察目标环境**，所以 `observedStateBinding` 为 `NOT_CHECKED`。

应检查：

```bash
jq '.data | {
  planId,
  artifactStatus,
  freshnessStatus,
  environmentBinding,
  configBinding,
  managedStateBinding,
  observedStateBinding,
  executionAvailable,
  blockers
}' /tmp/upmctl-plan-validation.json
```

### 6.4 运行只读 Preflight

Preflight始终是只读操作。对没有Approval、存在drift或不在执行范围内的Plan，它通常返回
exit 3；对已批准且完全符合执行边界的普通Worker R1 `vm.start`、R2 `vm.stop`/`vm.restart`
（限`k8s-3..k8s-8`）、固定cluster、连续尾Worker node add/remove或独立node recovery Plan，
才可能返回exit 0/`READY`。脚本必须解析业务结果，不要把单一退出码误作所有情形的同义词：

```bash
set +e
upmctl preflight \
  --plan-id "$PLAN_ID" \
  --workspace "$WORKSPACE" \
  --output json \
  --timeout 60s \
  --request-id human-preflight-k8s-3 \
  >/tmp/upmctl-preflight.json \
  2>/tmp/upmctl-preflight-error.json
PREFLIGHT_RC=$?
set -e

if [ "$PREFLIGHT_RC" -ne 0 ] && [ "$PREFLIGHT_RC" -ne 3 ]; then
  printf 'unexpected preflight exit code: %s\n' "$PREFLIGHT_RC" >&2
  cat /tmp/upmctl-preflight-error.json >&2
  exit "$PREFLIGHT_RC"
fi

jq '.data | {
  planId,
  planDigest,
  preflightStatus,
  approvalStatus,
  applyDecision,
  executionAvailable,
  basis,
  checks,
  blockers
}' /tmp/upmctl-preflight.json
```

只有以下组合才表示受支持动作的执行前检查通过；之后仍须由用户明确请求 Apply：

```text
preflightStatus == PASSED
applyDecision == READY
executionAvailable == true
```

如果 `preflightStatus=BLOCKED`，按 blockers 和 checks 中的稳定 code 排查，不得继续审批或执行。对`k8s-1` lifecycle Plan，这是固定拒绝；对R3 `k8s-2`，`UPMCTL_PLAN_ONLY_CAPABILITY`是预期产品边界，不能通过修改现场消除。

### 6.5 人工 Grant Approval

先由工程师审阅 Plan 和 Preflight，然后在自己的本地交互终端直接运行：

```bash
upmctl approval grant \
  --plan-id "$PLAN_ID" \
  --workspace "$WORKSPACE" \
  --output json \
  --request-id human-approval-k8s-3 \
  | tee /tmp/upmctl-approval.json
```

CLI 会在控制 TTY 中显示 Plan、action、target、risk、scope 和过期时间，然后：

1. 要求人类输入非空审批原因；
2. 生成随机 challenge；
3. 要求人类逐字准确输入 challenge；
4. 重新运行只读 Preflight 并复核 Plan；
5. 原子创建唯一 Approval。

当前可审批范围包括普通 Worker R1 `vm.start`、`k8s-3..k8s-8` 的 R2 `vm.stop` / `vm.restart`、固定拓扑 cluster deploy/destroy/start/stop/restart、单个尾部 Worker node add/remove，以及符合终态证据约束的 node recovery Plan。审批前必须按 action 检查维护窗口、drain/停机影响和人工恢复责任；`k8s-1`、服务节点 `k8s-2` 的单 VM lifecycle，以及非尾部或漂移目标不能通过审批。

以下做法均不支持：

```bash
# 禁止：标准输入管道不能代替控制 TTY
printf 'yes\n' | upmctl approval grant --plan-id "$PLAN_ID"

# 禁止：CLI 不接受绕过参数
upmctl approval grant --plan-id "$PLAN_ID" --yes
upmctl approval grant --plan-id "$PLAN_ID" --reason maintenance
```

提取 Approval ID：

```bash
APPROVAL_ID=$(jq -r '.data.approvalId' /tmp/upmctl-approval.json)
printf '%s\n' "$APPROVAL_ID"
```

### 6.6 查询 Approval

```bash
upmctl approval get "$APPROVAL_ID" \
  --workspace "$WORKSPACE" \
  --output json \
  | tee /tmp/upmctl-approval-inspection.json

upmctl approval list \
  --plan-id "$PLAN_ID" \
  --workspace "$WORKSPACE" \
  --output json

upmctl approval list \
  --workspace "$WORKSPACE" \
  --output text
```

Approval 状态：

| 状态 | 含义和处理 |
| --- | --- |
| `MISSING` | Preflight 没有找到该 Plan 的 Approval；若接受风险，由人类审批 |
| `APPROVED` | 有效审批证据存在；重新运行 Preflight，只有 `READY` 的受支持动作才能 Apply |
| `CLAIMED` | Approval 已由唯一 Operation 消费；读取该 Operation，不要重复 grant 或 Apply |
| `REVOKED` | 已撤销；停止并生成新 Plan |
| `EXPIRED` | Approval 已过期；生成新 Plan |
| `INVALID` | 工件、摘要、绑定、Admission 或安全文件身份异常；停止并排障 |

### 6.7 人工 Revoke Approval

只能在 Approval 尚有效且未被撤销/消费时，由人类在本地交互终端运行：

```bash
upmctl approval revoke "$APPROVAL_ID" \
  --workspace "$WORKSPACE" \
  --output json \
  --request-id human-revoke-k8s-3 \
  | tee /tmp/upmctl-revocation.json
```

CLI 会要求输入撤销原因和随机 challenge。撤销成功后，原 Approval 保持不可变，查询状态变为 `REVOKED`。

### 6.8 Apply 与 Operation（受支持的固定工作流）

当且仅当用户明确要求变更、Approval 为 `APPROVED`、fresh Preflight 为 `READY` 时，才运行：

```bash
upmctl apply --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json \
  > /tmp/upmctl-apply.json
cat /tmp/upmctl-apply.json
```

Apply 不接受 node、provider、force、provision、reason、challenge 或底层命令参数。它在锁内重新验证 Plan basis，创建不可变 Operation/Claim 后才调用固定命令。R1 `vm.start`固定使用 `vagrant up NODE --provider=libvirt --no-provision`；R2 lifecycle仅限普通Worker `k8s-3..k8s-8`，stop严格执行 `cordon -> drain -> halt`，restart严格执行 `cordon -> drain -> halt -> start -> 验证健康和新boot ID -> uncordon`。固定cluster和连续尾Worker node add/remove只进入各自封闭的Vagrant/Kubespray/kubectl工作流。`recover-add`/`recover-remove`必须来自旧终态PARTIAL/INTERRUPTED node Operation的新Plan和新Approval：前者只清理已证明的partial tail add，后者只修复VM/Node已缺失后的allowlist topology publication；两者都不是旧Operation resume。ApplyResult 的 `data.operation` 是 OperationInspection，真实 Operation 位于下一层；因此检查 `data.operation.operation.operationId` 和 `data.operation.status`，不要仅用 exit 0 判断历史 Operation 成功。

```bash
OPERATION_ID=$(jq -er '.data.operation.operation.operationId | select(test("^operation-[0-9a-f]{64}$"))' /tmp/upmctl-apply.json) &&
upmctl operation get "$OPERATION_ID" --workspace "$WORKSPACE" --output json > /tmp/upmctl-operation.json &&
cat /tmp/upmctl-operation.json &&
jq -e '.data.operation.status == "SUCCEEDED"' /tmp/upmctl-apply.json &&
jq -e --arg operation_id "$OPERATION_ID" '
  .data.operation.operationId == $operation_id and
  .data.status == "SUCCEEDED" and
  .data.phase == "TERMINAL" and
  .data.journal.integrity == "VALID"
' /tmp/upmctl-operation.json
```

对于 `node.add`，还必须从不可变 journal 检查 Guest Baseline 的结构化观察；不能只检查最终
Node Ready，也不能把 runtime JSONL 当作这份证据：

```bash
jq -e '
  [ .data.journal.entries[]
    | select(.type == "OBSERVATION_RECORDED")
    | .payload.target.guestBaseline?
    | select(. != null and .complete == true)
  ] as $b |
  ($b | length) >= 1 and
  $b[-1] as $g |
  ($g.timeZone == $g.expectedTimeZone) and
  ($g.localRTC == "no") and
  ($g.ntp == true) and
  ($g.ntpSynchronized == true) and
  ($g.chronydActive == true) and
  ($g.chronydEnabled == true) and
  ($g.swapDisabled == true) and
  ($g.firewalldInactive == true) and
  (($g.volumeGroupRequired == false) or
    ($g.volumeGroupReady == true and
     ($g.observedVolumeGroups | index($g.expectedVolumeGroup)) != null)) and
  (($g.findings | length) == 0)
' /tmp/upmctl-operation.json
```

若配置要求创建数据盘 VG，还必须检查在命名 provisioner receipt 之前持久化的只读
`STORAGE_PRECONDITION` 证据。下面的查询要求 exactly one complete allowlist witness；实际
验收还应把 `expectedCount`、`expectedSizeBytes` 和 `expectedVolumeGroup` 与 typed 配置逐项核对：

```bash
jq -e '
  [ .data.journal.entries[]
    | select(.type == "OBSERVATION_RECORDED")
    | select(.payload.phase == "STORAGE_PRECONDITION")
    | .payload.target.storagePrecondition?
    | select(. != null and .complete == true)
  ] as $s |
  ($s | length) == 1 and
  $s[0] as $p |
  ($p.expectedCount > 0) and
  ($p.matchedStableIdCount == $p.expectedCount) and
  (($p.devices | length) == $p.expectedCount) and
  ($p.targetVolumeGroupExists == false) and
  (($p.findings | length) == 0) and
  (all($p.devices[];
    (.stableId | test("^/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-[0-7]$")) and
    (.device | test("^/dev/")) and
    (.sizeBytes == $p.expectedSizeBytes) and
    (.rootDevice == false) and
    (.mounted == false) and
    (.hasSignature == false) and
    (.existingPV == false) and
    (.existingVG == "")
  ))
' /tmp/upmctl-operation.json
```

若存储前置、Guest Baseline 命令、结果或结构化观察失败/未知/不完整，Operation 必须终止为
`PARTIAL`/`INTERRUPTED`，不得继续 facts/scale。保留 Plan、Approval、Operation、journal、
requestId 和现场只读证据；不要重复旧 Apply，也不要直接运行 `vagrant provision`、Ansible
或 Kubespray“补齐”。在 Operation 已进入允许恢复的终态且 CLI 只读重观察证明边界满足时，
生成独立恢复 Plan：

```bash
upmctl plan node recover-add --operation-id "$OPERATION_ID" \
  --workspace "$WORKSPACE" --output json
```

该恢复 Plan 需要新的人工 Approval 和 fresh READY，只清理被失败 `node.add` 留下的严格绑定
资源；清理完成后，从当前现场重新生成新的五步 `node.add` Plan。

升级兼容边界：旧版本创建的四步 `node.add` Operation 仍可通过 `operation get` 读取和审计，
但它没有 `NODE_ADD_GUEST_BASELINE` 及 `guestBaseline` 证据，不能据此宣称当前 Guest Baseline
通过，也不能由新二进制重放。升级前尚未 Claim 的旧四步 Plan 必须废弃，并从当前现场重新
生成五步 Plan 和新的 Approval。具体地，`plan get` 保持可读；`plan validate` 和 Preflight
返回 `UPMCTL_PLAN_CONTRACT_STALE`，Approval、Claim 和 Apply 均被阻断。不得手改旧 Plan 的
workflow 或摘要来“升级”它。

`PARTIAL` 或 `INTERRUPTED` 绝不是成功。不要重复 Apply、不要直接运行 Vagrant/virsh/kubectl。普通Worker lifecycle、node和environment Operation会保留现场且不支持 `operation resume`；固定 cluster start/stop/restart 只有在 durable step receipt、fresh identity/topology observation和同一环境fencing都成立时才可通过 action-specific `operation resume`继续，未知回执、漂移或不完整观察必须停止，不得猜测、重放或自动补偿任一步骤。`operation cancel`只在第一个 `STEP_RUNNING` 前可用；Skill 不得自动调用cancel/resume。

#### 普通 node.remove publication 崩溃后的唯一例外

若同一普通`node.remove`已经保存成功的VM destroy receipt，且进程仅在
inventory、`config.rb`、typed EnvironmentConfig、`state.json`四文件的本地
publication期间退出，管理员可以再次执行**同一个**已Claim的Apply：

```bash
upmctl apply --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json \
  --request-id node-remove-publication-continuation-001 \
  --log-file "$LOG_FILE"
```

这不是 `operation resume`，也不能用于任意`RUNNING`、`PARTIAL`或
`INTERRUPTED` Operation。CLI会自行验证同一Plan、Approval、Claim、Operation、
target、fencing、manifest和四份文件摘要；只有精确匹配时才进行本地收敛、fresh只读
三源缺失验证和缺失journal suffix。它不会创建新Plan/Approval/Claim/Operation，
也不会重放Vagrant、Kubespray、Ansible或kubectl mutation。不要再次grant、不生成新
Plan、不手工编辑`.upmctl/publications`或journal。

若返回`UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID`、
`UPMCTL_RECOVERY_PUBLICATION_POSTCONDITION_FAILED`或`UPMCTL_ENVIRONMENT_DRIFT`，
立即停止重试，保存错误envelope、Operation ID、requestId和文件元数据后按故障排除
手册升级；这些错误不是允许直接执行VM destroy的提示。

### 6.9 Lifecycle 执行证据与终态边界

对已授权的普通Worker `k8s-3..k8s-8` R2 `vm.stop` 或 `vm.restart`，保留 Plan、Approval、Preflight、ApplyResult、OperationInspection，以及前后VM UUID、Node UID/InternalIP、boot ID、cordon状态和集群健康证据。stop成功后确认目标仍cordoned；restart只有在新boot ID和完整健康证据成立后才允许uncordon。

```text
workflow=cordon -> drain -> halt [-> start -> health/new-boot-id -> uncordon]
operation resume available=false
```

`k8s-1` lifecycle必须记录固定拒绝；R3 `k8s-2` lifecycle必须记录 `UPMCTL_PLAN_ONLY_CAPABILITY` 和零目标环境副作用。直接 `vm stop/restart` 仍是 `UPMCTL_NOT_IMPLEMENTED`，不得以直接Vagrant、virsh或kubectl绕过受控工作流。

### 6.10 最终确认没有执行变更

仅在没有授权 Apply 的检查中，运行 Preflight 与 VM inspect，并明确记录 `target environment mutation occurred=false`。对于已授权Apply，改为保留 ApplyResult、OperationInspection 和前后 UUID/Node UID/CNI/DaemonSet 证据；lifecycle restart还必须保留新boot ID和最终schedulable状态证据。

## 7. Codex Skill 使用方式

`upmctl-environment` Skill 的安全流程为：

```text
capabilities -> context discover -> config validate/status
-> vm observe -> plan -> preflight -> explain
-> pause for human approval -> approval get/list
-> capability-gated apply -> verify -> report
```

Skill不把自己作为lifecycle执行授权者。Skill不得自动grant/revoke、cancel/resume或模拟TTY；人类必须先在本机控制TTY中完成Approval。之后只有用户明确请求执行、fresh Preflight为`READY`且目标属于受支持普通Worker、固定cluster、尾部node或显式请求的独立node recovery workflow时，Skill才可通过`upmctl apply --plan-id`调用已开放的受控工作流，并立即读取Operation证据。对`k8s-1`/R3 `k8s-2`单节点、范围外、漂移或不安全Plan，Skill只解释拒绝/Plan-only边界并报告没有发生目标环境变更；真实破坏性E2E仍须由维护窗口和人类工程师负责。

在明确授权的隔离开发/测试窗口内，Skill可以使用带`-tags upmctl_test`的候选制品执行上述`approval grant --test-auto`例外；必须保存JSON输出、runtime日志和不可变Approval工件，且不能把该例外带入生产或普通构建。

Agent 可以执行：

- `version`、`capabilities`；
- context、config、status 和 VM 只读观察；
- `plan vm start|stop|restart`、`plan cluster deploy|destroy|start|stop|restart`、
  `plan node add|remove`、显式请求的`plan node recover-add|recover-remove`，以及`plan get/validate`；
- `preflight`；
- `approval get/list`、`operation get`；
- 在上述人类Approval、fresh `READY`和用户明确执行请求均满足时，调用严格的`apply --plan-id`；
- 解释 blocker、remediation 和下一步人工命令。

Agent 不得执行或模拟：

- `approval grant`；
- `approval revoke`；
- `operation cancel/resume`；
- typed challenge 或 reason 输入；
- TTY 模拟、`expect`、标准输入管道或 actor 注入；
- 直接调用 `vagrant`、`virsh`、`ssh`、`kubectl`、`helm`、Ansible 或 legacy Shell 执行变更；
- 直接创建或编辑 `.upmctl` 控制状态。

当 Agent 提示需要审批时，人类应复制其提供的准确命令，在自己的本地终端运行；完成后让 Agent 只通过 `approval get/list` 继续读取。

## 8. 退出码和脚本处理

| 退出码 | 含义 |
| --- | --- |
| `0` | 成功、`NOOP` 或 `ACTION_REQUIRED` |
| `2` | 参数或命令用法错误 |
| `3` | 环境、前置条件、安全策略或当前阶段能力导致 `BLOCKED` |
| `4` | 外部依赖或外部命令失败 |
| `5` | `PARTIAL` |
| `6` | 中断、取消或超时 |
| `70` | CLI 内部错误或输出失败 |

脚本处理原则：

1. 退出码决定控制流；
2. JSON 中的稳定 `error.code`、`disposition`、`preflightStatus`、`approvalStatus` 和 `applyDecision` 决定业务语义；
3. stderr 中的 `remediation` 给出下一步建议；
4. 保存 `requestId`、Plan ID、Plan digest 和 Approval ID 便于审计；
5. 不把 text message 作为稳定解析接口。

特别注意：Preflight 的 exit 0 只代表当前受支持的普通Worker R1/R2动作获得 `READY`，不是可缓存的执行授权；exit 3可能表示drift、安全阻断，或`k8s-1`/R3 `k8s-2` lifecycle边界。不要用 `command || true` 后直接宣称成功；必须解析结果并保留原退出码。

## 9. 控制状态文件

Phase 3a 会使用以下本地控制状态：

```text
<workspace>/.upmctl/
├── state.json
├── plans/
│   └── <planId>.json
├── approvals/
│   └── by-plan/
│       └── <planId>.json
├── admissions/
│   └── <planId>.json
└── operations/
    └── by-id/<operationId>/
```

- `state.json` 描述 Managed Environment；
- `plans` 仅保存 `ACTION_REQUIRED` Plan；
- `approvals` 保存每个 Plan 唯一的不可变 Approval；
- `admissions` 保存 Revocation 或 Plan Claim，两者共享排他槽位；
- `operations` 保存由 Apply 创建的 immutable intent 和 append-only journal。

这些目录和文件使用私有权限、安全路径检查和原子无覆盖发布。运维人员可以按故障排除手册进行只读检查，但不能直接修改、替换、软链接、复制覆盖或“修复”摘要。

## 10. 当前不支持的范围

以下能力在 M1 明确不支持，调用时应返回稳定的 `UPMCTL_NOT_IMPLEMENTED` 或 capability unavailable：

- 直接 VM start、stop、restart；受控 VM 进入/退出通过 Plan + Approval + Apply，`vm ssh` 仅为人类 TTY 观察入口；
- Addon install/upgrade/uninstall；
- `k8s-1`和R3 `k8s-2`的vm.stop/vm.restart执行，以及普通Worker vm.stop/vm.restart、node、environment Operation resume；
- MCP Server 和 MCP 写操作；
- 通用 VM create/destroy、任意 Vagrant/Ansible/kubectl 参数透传，以及超出固定尾部规则的 node scale；
- 回退执行 `libvirt_kubespray_setup.sh`、`upm_setup.sh` 或其他 legacy 脚本。

当命令不受支持时，正确行为是报告边界并停止。不得为了“完成任务”改用直接基础设施命令或 legacy 脚本。

## 11. 工程师交付检查清单

首次接手一个测试环境时，至少完成以下检查：

- [ ] `upmctl version` 能运行，平台和构建信息正确；
- [ ] `capabilities` 与 Phase 3a 范围一致；
- [ ] 使用绝对 `--workspace`，且 `context discover` 返回预期 Environment ID；
- [ ] trust 为 `MANAGED_VALID`；
- [ ] config 为 safe、valid、complete；
- [ ] `status` 和 `vm list` 的 observation sources 可解释；
- [ ] 对至少一个 VM 完成 `vm status` 和 `vm inspect`；
- [ ] 对停止的测试 VM 生成 `ACTION_REQUIRED` Plan，或记录 `NOOP/BLOCKED` 原因；
- [ ] 完成 `plan get`、`plan validate` 和只读 `preflight`；
- [ ] 人类在控制 TTY 完成受支持vm.start或普通Worker R2 lifecycle的grant/get/list/revoke验证；
- [ ] 对R3 `k8s-2` lifecycle记录 `UPMCTL_PLAN_ONLY_CAPABILITY` 和零副作用；
- [ ] 若得到明确维护窗口授权，记录一次受支持Apply/Operation的前后证据；lifecycle restart必须包含boot ID与最终schedulable状态；否则明确标记为未执行；
- [ ] 保存请求 ID、结构化输出、退出码和测试时间作为交付证据。

部署方法参见同目录的[部署手册](deployment-guide.md)；日志采集、常见错误码和恢复方法参见[日志与故障排除手册](operations-troubleshooting.md)。
