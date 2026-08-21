# upmctl V1 CLI Contract

## 全局参数

```text
--workspace PATH
--output text|json|jsonl
--request-id ID
--timeout DURATION
--log-file PATH
--no-color
```

默认输出为 `text`。自动化和 Skill 必须使用 `json` 或 `jsonl`。

以下帮助入口是稳定的纯文本接口：

```text
upmctl help
upmctl --help
upmctl -h
upmctl help approval|plan|vm|environment|apply|operation
```

帮助不发现或读取工作区，不调用Vagrant、virsh、kubectl或其他外部观察，不打开控制TTY，也不创建`.upmctl`状态。帮助始终写纯文本stdout并返回0，即使同时指定`--output json|jsonl`也不生成JSON envelope。默认不创建日志；只有显式指定`--log-file`时，才按本节相同的最小化生命周期日志契约记录规范化的`help`命令路径。未知帮助主题返回`UPMCTL_USAGE`和退出码2，仍不得访问环境。

`--log-file`是显式启用的本地运行生命周期日志；默认不创建日志。它独立于`--output`：业务结果仍只写stdout，错误仍只写stderr，日志以JSONL追加到指定文件，不能混入业务JSON envelope。

日志路径的父目录必须已经存在且是实际目录。CLI创建新日志文件时使用`0600`；已有日志文件必须是权限恰好为`0600`的普通文件。CLI拒绝符号链接、目录、设备、FIFO及其他非普通文件，也不会自动创建父目录或自动放宽/修正已有文件权限。日志初始化失败返回`UPMCTL_LOG_OPEN_FAILED`和退出码70；已经显式请求日志时，不允许静默降级为无日志运行。

每次调用最多写入一个`start`和一个终态事件。终态为`complete`或`error`：返回错误envelope时记录`error`及稳定`errorCode`；Preflight等具有非零策略退出码但成功返回业务envelope的调用仍记录`complete`及真实`exitCode`。

```json
{"logVersion":"upmctl.runtime/v1","timestamp":"2026-07-17T01:02:03Z","requestId":"req-example","command":"preflight","event":"start","exitCode":null,"errorCode":null}
{"logVersion":"upmctl.runtime/v1","timestamp":"2026-07-17T01:02:04Z","requestId":"req-example","command":"preflight","event":"complete","exitCode":3,"errorCode":null}
```

运行日志只允许记录以下字段：`logVersion/timestamp/requestId/command/event/exitCode/errorCode`。`command`必须是规范化命令路径（例如`approval grant`），不得包含参数或参数值。实现不得记录TTY输入、reason、typed challenge、Plan ID、Approval ID、workspace路径、环境快照、完整Plan/Approval/Admission或外部命令输出。该日志是故障关联与本机运行审计线索，不是Operation journal、安全审计日志或强身份认证证据。

## V1命令树

```text
upmctl version
upmctl capabilities
upmctl help
upmctl help approval|apply|operation|plan|vm|node|environment|config|verify|report
upmctl environment adopt --environment-id ENV_ID --workspace PATH
upmctl context discover
upmctl config init --file FILE --from SOURCE --non-interactive
upmctl config validate --file FILE
upmctl config validate
upmctl preflight --plan-id PLAN_ID
upmctl status
upmctl vm list
upmctl vm status [NODE]
upmctl vm inspect NODE
upmctl vm ssh NODE
upmctl node list
upmctl node status [NODE]
upmctl plan cluster deploy|start|stop|restart|destroy
upmctl plan vm start|stop|restart --node NODE
upmctl plan node add
upmctl plan node remove --node NODE
upmctl plan addon install --name NAME
upmctl plan get PLAN_ID
upmctl plan validate PLAN_ID
upmctl approval grant --plan-id PLAN_ID
upmctl approval get APPROVAL_ID
upmctl approval list
upmctl approval revoke APPROVAL_ID
upmctl apply --plan-id PLAN_ID
upmctl operation get OPERATION_ID
upmctl operation cancel OPERATION_ID
upmctl operation resume OPERATION_ID
upmctl verify
upmctl report generate
```

未实现的V1命令必须返回稳定的 `UPMCTL_NOT_IMPLEMENTED`，不能静默执行legacy脚本。

## 当前阶段可用性

当前源代码在既有普通Worker `vm.start` Apply和安全cancel/观察式resume基础上，交付受控的普通Worker `vm.stop` / `vm.restart`、固定拓扑cluster lifecycle/deploy/destroy、尾部Worker node add/remove、绑定终态失败Operation的独立node recovery Plan，以及只读verify/report执行闭环。完整的生命周期边界以[Phase 3a Worker VM Lifecycle](phase-3a-worker-vm-lifecycle.md)、[Phase 3c Cluster Lifecycle](phase-3c-cluster-lifecycle.md)及node-lifecycle.md为准。本阶段完整可用命令为：

```text
help
help approval|plan|vm|environment|apply|operation
version
capabilities
environment adopt --environment-id ENV_ID --workspace PATH
context discover
config validate
config init --file FILE --from SOURCE --non-interactive
config validate --file FILE
status
vm list
vm status [NODE]
vm inspect NODE
plan vm start|stop|restart --node NODE
plan cluster start|stop|restart
plan cluster deploy|destroy
plan node add|remove [--node NODE]
plan node recover-add|recover-remove --operation-id OPERATION_ID [--node NODE]
plan get PLAN_ID
plan validate PLAN_ID
preflight --plan-id PLAN_ID
approval grant --plan-id PLAN_ID
approval get APPROVAL_ID
approval list
approval revoke APPROVAL_ID
apply --plan-id PLAN_ID
operation get OPERATION_ID
operation cancel OPERATION_ID
operation resume OPERATION_ID
verify
report generate
```

可执行范围严格限定为受管libvirt普通Worker `k8s-3`至`k8s-8`的R1/R2 lifecycle、固定M1拓扑的R3 cluster workflow、每次一个尾部普通Worker的R3 node.add与R2 node.remove，以及满足旧Operation与fresh现场证据约束的独立R2 node recovery workflow。所有变更必须先经过本地人类控制TTY的单次Approval、fresh Preflight和Apply锁内Admission；Plan本身仍是只读规划入口。这不是任意Vagrant或kubectl入口；唯一允许的变更命令和顺序由各动作的闭合Plan固定：

```text
<absolute-vagrant-path> up NODE --provider=libvirt --no-provision

<absolute-kubectl-path> --kubeconfig BOUND cordon NODE
<absolute-kubectl-path> --kubeconfig BOUND drain NODE --ignore-daemonsets --delete-emptydir-data --timeout=10m
<absolute-vagrant-path> halt NODE
# restart only, after the stop postcondition:
<absolute-vagrant-path> up NODE --provider=libvirt --no-provision
<absolute-kubectl-path> --kubeconfig BOUND uncordon NODE
```

执行器必须以canonical workspace为`cwd`，使用最小清洁环境、绝对可执行文件路径和固定argv直接启动进程，不得使用shell、PATH解析、用户参数透传或自动运行provision。restart的`uncordon`只能在同一VM UUID、Node UID/InternalIP、新boot ID、Node Ready、CNI和关键DaemonSet健康的fresh observation已写入journal后执行；stop成功后目标保持cordoned。`k8s-1`始终拒绝单节点lifecycle变更；`k8s-2`为R3，只保留只读单节点Plan，不能获批或执行。固定M1 topology的R3 cluster Plan和固定环境/node Plan可获本地human TTY Approval，并在完整executor/Operation协议下Apply。非Worker、非libvirt、Addon、通用create/provision/destroy、force、`vagrant reload`、virsh电源变更和参数透传均不支持且不得产生外部变更。

`plan vm stop --node NODE` 和 `plan vm restart --node NODE`在完整的只读inventory、角色、Pod/PDB/PV/PVC/StorageClass/VolumeAttachment和boot ID证据通过时写入不可变`ACTION_REQUIRED` Plan；Plan创建绝不执行kubectl/Vagrant变更。对于R2普通Worker `k8s-3`至`k8s-8`，它们可进入人类TTY Approval、fresh Preflight、Admission和Apply；对`k8s-1`和R3 `k8s-2`，不得进入Approval、Admission、Apply或Operation。生命周期Preflight在R2执行范围内通过时可返回：

```text
preflightStatus=PASSED
applyDecision=READY
executionAvailable=true
```

`k8s-2` lifecycle Plan请求审批或Apply必须以`UPMCTL_PLAN_ONLY_CAPABILITY`、exit 3拒绝；`k8s-1`生命周期请求必须以其安全/目标能力错误拒绝。任何拒绝都不得回退到legacy Shell、直接`vagrant halt/up`或kubectl。

`config validate`使用有限语法allowlist解析`config.rb`，不执行Ruby。Legacy工作区的validate/status只做被动文件观察，不调用Vagrant或加载kubeconfig。`status`表示上下文、配置和VM观察状态，不等于完整CNI、Addon或业务端点验收。

声明式输入的`config init --file FILE --from SOURCE --non-interactive`、`config init --file FILE --interactive`和`config validate --file FILE`是独立的离线命令：只接触显式普通文件或本地控制TTY输入，绝不发现或访问workspace，绝不调用Vagrant、virsh、Kubespray、kubectl、Helm或Shell。init只发布此前不存在的0600规范化JSON目标；validate只完成schema/semantics静态检查，capacity、network和secrets固定为`NOT_CHECKED`。秘密值和完整秘密引用路径不得写入业务输出或运行日志。交互向导只读取人工键入的非秘密字段，显示脱敏摘要并要求随机challenge；非TTY返回`UPMCTL_INTERACTIVE_REQUIRED`，取消或关闭终端返回`UPMCTL_INTERRUPTED`，不得从stdin、环境变量或现场状态静默补值。完整边界见[Phase 3b](phase-3b-declarative-config.md)。

### Environment adopt契约

`environment adopt --environment-id ENV_ID`要求显式`--workspace`，且只能由本地人类控制TTY运行。`ENV_ID`必须匹配`env-[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?`。命令先进行完全被动检查并在TTY展示canonical workspace、Vagrantfile/config和存在的受支持kubeconfig摘要，以及每个预期`k8s-N`的libvirt UUID；reason和随机typed challenge只从`/dev/tty`读取，UID、用户名和主机名由操作系统观察。Skill、MCP、pipe、CI和后台任务不得调用或模拟该命令。

接管仅支持安全完整`config.rb`声明的现有3-8节点libvirt Vagrant workspace。每个预期节点必须且只能存在`.vagrant/machines/k8s-N/libvirt/id` provider目录，UUID必须合法且全局唯一；缺失节点、未知节点、parallels/其他或混合provider、非法/重复UUID、symlink、路径逃逸、超限文件和不安全Ruby全部拒绝。命令不得运行Ruby、Vagrant、virsh、kubectl或修改VM、Guest、Kubernetes和Vagrant metadata。

成功时唯一持久变更是原子无覆盖创建`<workspace>/.upmctl/state.json`，目录/文件权限分别为`0700/0600`。状态绑定canonical workspace、Vagrantfile、config、所有存在的受支持kubeconfig、机器UUID，并记录`adoptedAt/actor/humanPresence/reason/requestId/cliVersion`。已有`state.json`或任意Plan、Approval、Admission、Operation、lock等控制状态时拒绝，绝不覆盖、合并或迁移。发布后严格readback失败时，只在文件仍是本次精确私有工件时安全回滚。

`plan vm start|stop|restart --node NODE`、`plan cluster deploy|start|stop|restart|destroy`、`plan node add|remove`和`plan node recover-add|recover-remove --operation-id OPERATION_ID [--node NODE]`都是只读规划入口，本身不执行目标环境变更。recovery命令要求合法Operation ID；可选node必须与旧Operation和当前或已移除尾部精确一致。recovery创建新Plan和新Operation，绝不是`operation resume`。可执行范围包括受管libvirt普通Worker `k8s-3`至`k8s-8`的R1 `vm.start`和R2 `vm.stop`/`vm.restart`、固定M1 topology的R3 cluster workflow、每次一个尾部普通Worker的R3 node.add与R2 node.remove，以及满足node-lifecycle recovery约束的R2独立恢复workflow：

- `NOOP`：目标已满足该动作的目标状态，只返回包含 `planId/planDigest` 的审计结果。
- `BLOCKED`：安全规划条件不满足，只返回包含 `planId/planDigest` 的拒绝结果。
- `ACTION_REQUIRED`：返回规划结果，并将30分钟TTL的不可变Plan原子写入 `<workspace>/.upmctl/plans/<planId>.json`。

只有 `ACTION_REQUIRED` 写Plan文件。该写入属于CLI控制面状态，不改变宿主机、VM、Guest或Kubernetes。普通Worker start标记R1，`k8s-1`/`k8s-2` start标记R2；普通Worker stop/restart、node remove和node recovery标记R2，node add及cluster deploy/start/stop/restart/destroy标记R3。R2/R3固定workflow可由本地人类控制TTY审批并执行；`k8s-1`始终拒绝单节点lifecycle，R3 `k8s-2`仍只能被读取、校验和预检，不能获批或执行单节点动作。

`plan get PLAN_ID`安全读取并完整校验已持久化Plan，返回`PlanInspection`。`expired`表示检查时Plan是否已经到期；`executionAvailable=false`表示这一离线读取结果本身不构成执行授权，不代表当前二进制缺少Apply能力。该命令不执行任何外部命令，也不写控制面状态。

`plan validate PLAN_ID`返回`PlanValidation`，检查Plan工件、严格30分钟TTL、当前时间、Environment、Config和Managed State绑定。它不重新观察目标环境，因此`observedStateBinding`固定为`NOT_CHECKED`且`executionAvailable=false`；真正执行资格只由fresh Preflight和Apply锁内Admission决定。篡改的Plan不返回部分校验结果，而是稳定错误。

历史四步node.add Plan是兼容读取的唯一例外：只要其Schema、摘要、ID和不可变内容完整，
`plan get`仍返回原工件以供审计；但该workflow缺少Guest Baseline，已不属于当前可执行合同。
`plan validate`和Preflight必须包含`UPMCTL_PLAN_CONTRACT_STALE`，后者固定为
`preflightStatus=BLOCKED`、`applyDecision=BLOCKED`、`executionAvailable=false`。无论该Plan
是否仍在TTL内或已有旧Approval，都不得产生新的Approval、Claim、Operation或目标副作用，
也不得静默升级/改写旧Plan；管理员必须重新观察并生成新的五步Plan。

`preflight --plan-id PLAN_ID`返回`PreflightResult`并重新执行只读现场观察。它比较Config、Managed State和Observed State的expected/current摘要，输出固定十项检查和稳定排序blockers。受支持的普通Worker R1 `vm.start`、R2 `vm.stop`/`vm.restart`、固定cluster workflow、尾部node workflow和独立node recovery workflow在全部检查通过、Approval状态为`APPROVED`且Admission槽为空时，才可返回：

```text
applyDecision=READY
executionAvailable=true
```

其他结果固定为`applyDecision=BLOCKED`；不受支持的执行范围固定`executionAvailable=false`。R2 lifecycle Preflight还必须重新验证锁定inventory、disruption evidence、Node UID/InternalIP、boot ID和初始可调度状态；任一漂移、未知或不安全结果均阻断。R3 cluster/environment Preflight还必须重新验证固定inventory topology、完整VM identity和与动作相符的统一初始电源/拓扑状态；满足Approval及其他门槛时可以返回`READY`/`executionAvailable=true`，否则阻断并给出稳定finding。`k8s-1`和R3 `k8s-2` lifecycle Plan不得以`PASSED`作为单节点Apply前置基线，也不能返回`READY`或`RETURN_EXISTING`。`approvalStatus`为`MISSING|APPROVED|REVOKED|EXPIRED|INVALID|CLAIMED`。Preflight保持只读，不得创建或修改Approval、Admission、Operation、journal、lock、Claim或Plan，也不得执行任何变更命令。`READY`只是一次可失效的只读判断；`apply`仍必须在锁内重新读取、重新观察并重新校验，调用方不得把Preflight结果当作执行授权或锁。

## Approval命令契约

`approval grant`和`approval revoke`是仅限本地人类控制TTY的控制面写操作。`grant`唯一的命令参数是`--plan-id PLAN_ID`，`revoke`唯一的业务参数是位置参数`APPROVAL_ID`；两者不得接受`--subject`、`--reason`、actor或其他身份参数。全局参数仍按全局契约处理。

开发/测试流水线可使用单独的`approval grant --plan-id PLAN_ID --test-auto`入口，但它不是普通发布能力：只有`upmctl_test`编译标签的候选制品、`UPMCTL_TEST_AUTO_APPROVAL=1`、与Managed Environment完全相等的`UPMCTL_TEST_ENVIRONMENT_ID`以及显式`--log-file`同时满足时才允许。该入口不读取或伪造TTY，不接受reason/actor参数，由应用服务生成固定测试reason和确定性审计challenge digest，并将Approval标记为`test-auto-approval-v1`、`test-automation`、`non-interactive-test`和`automated-audit`。普通构建必须返回`UPMCTL_TEST_AUTO_APPROVAL_DISABLED`，环境或日志门槛不满足必须在写入Approval前拒绝。

CLI必须通过控制TTY展示Plan/Approval摘要，从控制TTY读取非空reason和typed challenge，并从操作系统观察UID、用户名、主机名及终端。Approval记录`approver.source=human-cli`、`approver.authMethod=interactive-tty`和`humanPresence.method=typed-challenge`；Revocation记录同等的actor与humanPresence证据。上述证据用于审计，但不是独立强认证，text和JSON输出不得将其描述为现实身份的密码学证明。

`approval grant`要求工作区为`MANAGED_VALID`，Plan完整、属于当前Environment、未过期，并且属于当前可审批的`ACTION_REQUIRED`能力集：普通Worker `k8s-3`至`k8s-8`的R1 `vm.start`或R2 `vm.stop`/`vm.restart`、固定M1 topology的R3 `cluster.deploy|start|stop|restart|destroy`、尾部普通Worker的R3 `node.add`与R2 `node.remove`，以及满足旧Operation/fresh边界的R2 `node.add.recover|node.remove.recover`。cluster/environment/recovery grant前的fresh Preflight必须重新证明固定拓扑、全体VM identity、旧Operation绑定和与动作相符的现场状态；Approval记录人工意图，Apply再以同一锁和一次性Claim释放对应固定executor。`k8s-1`、R3 `k8s-2`单节点动作及其他未开放动作必须在读取TTY之前以相应能力错误拒绝，不得创建Approval。对允许的Plan，命令原子创建唯一Approval，TTL为10分钟但不得超过Plan的`expiresAt`。如果`<workspace>/.upmctl/approvals/by-plan/<planId>.json`已经存在，命令必须拒绝，不能覆盖、续期或重新批准。

`approval revoke APPROVAL_ID`必须先安全解析并验证对应Approval及Plan。它不修改Approval，而是在`<workspace>/.upmctl/admissions/<planId>.json`原子创建Revocation。如果Admission槽已存在，命令必须拒绝，不能覆盖。Apply可在同一槽原子创建`PlanClaim`；Claim与Revocation只能有一个成功。Claim成功后Approval被永久单次消费，不得撤销、复用或重新批准。

`approval get APPROVAL_ID`返回单个`ApprovalInspection`，其中包含完整不可变Approval、检查时间、状态和可选Admission；`approval list`按`planId`稳定排序返回`ApprovalInspectionList`。两者只读，可供Skill使用。已存在Approval的状态规范化为`APPROVED|REVOKED|EXPIRED|INVALID|CLAIMED`；`MISSING`用于按Plan执行的Preflight，因为按Approval ID无法查询一个不存在的工件。损坏、摘要错误、绑定错误、未知Admission或不安全文件身份必须报告`INVALID`，不能隐藏为不存在。

## Apply契约

`apply --plan-id PLAN_ID`只接受一个`--plan-id`，不得接受node、provider、force、provision、额外Vagrant参数、reason或challenge。它是同步入口，但Operation是durable事实来源。执行前必须依次完成：获取单Environment互斥锁；严格读取Plan、Approval和Admission；检查本阶段能力边界；重新观察现场并校验Plan中的Config、Managed State、Observed State三个basis；先持久化immutable Operation intent；再把`PlanClaim`原子写入Admission槽；持久化`STEP_RUNNING`后，才允许执行固定命令。任何外部副作用发生前，durable Operation和Claim必须同时可安全读取并通过完整性校验。

R2 lifecycle Apply只接受普通Worker `k8s-3`至`k8s-8`的`vm.stop`或`vm.restart`；固定R3 cluster deploy/start/stop/restart/destroy、R3尾部Worker node add、R2尾部Worker node remove和R2独立node recovery分别消费各自闭合Plan与专用executor。recovery Apply必须重新验证旧Operation、fresh basis、target和固定步骤：recover-add只按Node当前存在性决定是否执行remove-node，再destroy partial tail并发布低拓扑；recover-remove只在VM/Node已缺失时发布allowlist内的本地topology状态，不得调用目标mutation。stop的唯一工作流是`cordon -> drain -> halt`；restart必须在stop三步全部完成后追加`start -> health/new boot ID verification -> uncordon`。每一步均须先持久化`STEP_RUNNING`、再保存有界命令回执、再做fresh postcondition observation；只有零退出且后置条件满足时才能写`STEP_COMPLETED`。stop成功必须保留cordon；restart只能在同VM UUID、同Node UID/InternalIP、新boot ID、Node Ready、CNI和关键DaemonSet健康均得到fresh证据后uncordon。`k8s-1`和R3 `k8s-2`单节点生命周期Plan绝不可创建Operation或触发外部变更；Addon和任意未闭合动作同样拒绝。

node.add的唯一当前workflow是：

```text
VAGRANT_UP_NO_PROVISION
-> VAGRANT_GUEST_BASELINE
-> KUBESPRAY_FACTS
-> KUBESPRAY_SCALE
-> VERIFY_NODE_ADD
```

第二步固定以参数数组执行绝对Vagrant路径，以`--provision-with`精确选择
`upmctl-rocky-network`、配置要求VG时的`upmctl-safe-storage-vg`、`upmctl-disable-swap`、
`upmctl-disable-firewalld`、`upmctl-set-rtc-utc`、`upmctl-set-timezone`，并明确排除泛化
`shell`、`ansible`和其他provisioner。配置要求VG时，命令前必须先通过固定只读Vagrant SSH
探针持久化`phase=STORAGE_PRECONDITION` / `TargetObservation.storagePrecondition`，证明连续
受管QEMU by-id映射数量和唯一性、逐字节容量、非root、未挂载、无签名、无已有PV/VG且目标
VG不存在。失败固定为`ENVIRONMENT_STORAGE_PRECONDITION_FAILED`、`PARTIAL/MAY_HAVE_STARTED`。
Vagrantfile复核同一allowlist后只对精确设备数组执行`pvcreate`/`vgcreate`，禁止扫描其他
非root磁盘、force、wipe、复用或扩展VG。命令receipt后必须执行独立只读Vagrant SSH探针，并在
`TargetObservation.guestBaseline`保存有界结构化证据：expected/observed timezone、LocalRTC、
NTP/NTPSynchronized、chronyd active/enabled、swap disabled、firewalld inactive、VG要求、
期望/已观察VG及稳定findings。只有证据完整、timezone同时匹配typed/legacy配置、
`LocalRTC=no`、时间同步和chronyd均健康、swap/firewalld满足基线且所需VG存在时，才能写
`STEP_COMPLETED`并进入facts。命令exit 0不能替代该fresh观察。

VM创建已经成功后，Guest Baseline命令或观察失败必须保存已有receipt和结构化失败证据，
终结为`PARTIAL`、`sideEffectState=MAY_HAVE_STARTED`，不得执行facts、scale或verify，也不得
自动补偿、resume、重放或调用legacy脚本。历史四步node.add Operation仍可通过
`operation get`验证不可变摘要和journal，但它只属于历史完整性合同；当前二进制不得新建、
发布或继续这种Operation，新执行必须来自新五步Plan。

Plan和Approval必须在Claim原子提交时仍有效。Claim成功后，Plan或Approval TTL到期不终止该Operation，也不允许产生第二个Operation。锁只提供Environment级互斥，不能替代Admission的单次消费语义。

`apply`机器可读成功结果固定为`kind=ApplyResult`，其`data`包含：

```json
{
  "disposition": "CREATED|IN_PROGRESS|REUSED_TERMINAL",
  "operation": {
    "operation": {
      "operationId": "operation-...",
      "planBinding": {
        "planId": "plan-..."
      }
    },
    "status": "CREATED|RUNNING|SUCCEEDED|FAILED|PARTIAL|INTERRUPTED|BLOCKED|CANCELLED"
  }
}
```

`CREATED`表示本次调用创建了Operation；同步执行结束后仍保持`CREATED`，最终结果只从`operation.status`读取，Operation ID从`operation.operation.operationId`读取，Plan ID从`operation.operation.planBinding.planId`读取。外层`operation`必须是对应Operation journal严格重建并完整校验后的完整OperationInspection projection，不只限于示例字段。输出不得包含原始外部命令stdout/stderr、环境变量、凭据、完整路径或未脱敏Guest数据；只能包含Schema允许的有界、脱敏诊断码和摘要。

同一Plan的重复`apply`是幂等查询，不是重放：

- 已存在`CREATED` durable intent，且Claim和journal均未发布时，说明可能在intent/Claim边界崩溃。本阶段没有安全续接契约：重复Apply固定返回同一Operation和`disposition=IN_PROGRESS`，但`operation.recovery.ordinaryApplyAllowed=false`；不得重新构造Claim、继续提交、创建第二个Operation或调用Vagrant。Preflight保持Approval=`APPROVED`、Admission=`OPEN`、Operation=`CREATED`并返回`BLOCKED`，不得把孤儿intent误报为`CLAIMED`。
- 已存在合法Claim和`RUNNING` Operation时，默认返回同一Operation，`disposition=IN_PROGRESS`，退出码0，不等待、不调用Vagrant。唯一例外是普通`node.remove`的固定四文件 publication 崩溃窗口：已保存成功 VM-destroy receipt，且同一Plan/Approval/Claim/Operation/target/原始fencing精确绑定`PREPARED|ACTIVE|COMMITTED|COMMITTED_ACTIVE` manifest 时，重复相同`apply --plan-id`可作**内部**本地续接。它不是`operation resume`，不创建新Plan/Approval/Claim/Operation/attempt，不重放Vagrant、Kubespray、Ansible或kubectl mutation；只允许收敛四个allowlist文件、重新进行只读三源缺失证明、追加缺失journal suffix和只读最终verify。destroy `POST_EXECUTION`已经携带publication fencing时不得再次推进该token；任何绑定/marker/digest/observability异常返回`UPMCTL_PENDING_NODE_REMOVE_PUBLICATION_INVALID`或可重试的本地publication错误，绝不降级为通用执行。
- 已存在合法Claim和终态Operation时，返回同一Operation，`disposition=REUSED_TERMINAL`，退出码0，不调用Vagrant；调用方必须读取`operation.status`，不能把退出码0解释为该历史Operation成功。
- Claim、Operation header或journal之间不一致、缺失或损坏时fail closed，禁止重建授权、创建第二个Operation或调用Vagrant。
- `PARTIAL`和`INTERRUPTED`不得由普通`apply`自动恢复或重放，也不得自动stop VM。

首次Apply在Operation创建前被拒绝时返回`kind=Error`；Operation intent创建后发生的外部失败、超时、信号、观察失败或后置条件失败必须先写入终态journal，再返回`kind=ApplyResult`和对应Operation。外部命令非零后重新观察：可证明目标仍`STOPPED`时为`FAILED`；VM可能已启动但未满足健康后置条件时为`PARTIAL`；无法确定状态时为`INTERRUPTED`。目标健康时为`SUCCEEDED`。`vm.start`不会自动uncordon；生命周期restart仅按上述固定步骤uncordon。任何`PARTIAL`或`INTERRUPTED` lifecycle Operation保留已完成的cordon/驱逐现场，不执行自动补偿、rollback或命令重放；UUID或Node UID漂移必须fail closed。

## Operation查询契约

`operation get OPERATION_ID`仅从当前Managed Environment的Operation header和append-only journal重建projection，返回`kind=OperationInspection`。它严格校验ID、文件身份、权限、大小、事件顺序、摘要链、Plan/Approval/Claim/Environment绑定和终态唯一性；未知、缺失、截断、重复、乱序或篡改事件不得返回部分可信结果。该命令不获取执行权、不调用Vagrant/virsh/kubectl/SSH、不重新观察目标环境，也不写状态。只要合法Operation存在，无论其状态如何，查询退出码均为0；业务结果由`data.status`表达。

下列命令仍必须返回 `UPMCTL_NOT_IMPLEMENTED`：

```text
plan addon install
```

任何未开放命令不得创建对应状态或回退执行legacy脚本。

### Phase 3a Operation控制契约

两个命令只接受一个位置参数，不接受`--force`、底层命令、attempt、
reason、challenge或目标覆盖：

```text
upmctl operation cancel OPERATION_ID
upmctl operation resume OPERATION_ID
```

`operation cancel`取得Operation绑定的Environment排他锁并重新读取完整journal。只有journal
尚无`STEP_RUNNING`时才能追加`CANCELLED`终态，且`sideEffectState`固定为
`NOT_STARTED`。步骤已开始时返回稳定冲突错误，不发送信号、不运行补偿命令、不删除资源，
也不追加`CANCELLED`。终态幂等查询返回原投影。

`operation resume`支持两类受控恢复：`vm.start`的`PARTIAL`、`INTERRUPTED`或journal证明步骤已开始但进程在可信终态前崩溃的stale `RUNNING`，以及固定`cluster.start/stop/restart`的同类未完成step边界。两者都取得同一锁、严格验证Operation/Claim及环境绑定后，以更高fencing token的`attempt=N+1`追加`RECOVERY`观察。`vm.start`恢复不再次调用Vagrant：已满足全部后置条件则收敛`SUCCEEDED`；运行但未健康时只做产品固定上限的有界等待；STOPPED、漂移、观察不足或超时不得重放命令，保守保持`PARTIAL/INTERRUPTED`或返回安全阻断。Cluster恢复必须依据每个step的durable command receipt和fresh VM/libvirt/SSH/Kubernetes/inventory观察：已证明完成的step只追加`STEP_COMPLETED`，仅第一个未证明step允许继续固定Vagrant命令；未知回执、身份/拓扑漂移、并发fencing或观察不足均不重放并保持安全终态。新attempt禁止以`STEP_RUNNING`开始。`vm.stop`和`vm.restart`的lifecycle Operation、node及environment Operation不支持resume，必须返回capability-unavailable；实现绝不猜测、重放或补偿`cordon`、`drain`、`halt`、`start`、`uncordon`或环境步骤边界。

两个成功响应均返回`kind=OperationInspection`。合法幂等终态查询退出0；cancel冲突退出3；
恢复后`SUCCEEDED`退出0、`PARTIAL`退出5、`INTERRUPTED`退出6；存储、完整性或观察基础设施
错误使用稳定错误码，不得以0掩盖未知状态。

## JSON Envelope

```json
{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "VMList",
  "requestId": "req-...",
  "timestamp": "2026-07-17T00:00:00Z",
  "data": {}
}
```

## 错误

```json
{
  "apiVersion": "upmctl.upm.io/v1alpha1",
  "kind": "Error",
  "requestId": "req-...",
  "timestamp": "2026-07-17T00:00:00Z",
  "error": {
    "code": "UPMCTL_CONTEXT_NOT_FOUND",
    "message": "deployment workspace was not found",
    "details": {},
    "remediation": "pass --workspace or run context discover"
  }
}
```

## 退出码

| Code | Meaning |
| --- | --- |
| 0 | 命令成功；包括SUCCEEDED/NOOP/ACTION_REQUIRED、Operation查询、重复Apply的IN_PROGRESS或REUSED_TERMINAL |
| 2 | 参数或用法错误 |
| 3 | BLOCKED：环境、前置条件或安全策略拒绝 |
| 4 | 外部依赖或外部命令失败 |
| 5 | PARTIAL |
| 6 | INTERRUPTED或操作仍在进行，需要显式查询/恢复 |
| 70 | 内部错误 |

首次`apply`创建Operation后，`SUCCEEDED`返回0、`FAILED`返回4、`PARTIAL`返回5、`INTERRUPTED`返回6、`BLOCKED`返回3。重复Apply返回既有Operation时固定返回0，历史终态由`operation.status`表达。`operation get`对任何合法状态固定返回0。`operation cancel`在请求被接受并返回可信终态时返回0，包括幂等读取既有终态；`CANCELLED`是Operation状态，不使用退出码6表达。

## Phase 3a稳定错误码

下列错误码是机器可读契约；message和remediation可改进，自动化只能依赖code、退出码及结构化details：

| Code | Exit | 条件 |
| --- | ---: | --- |
| `UPMCTL_PLAN_NOT_FOUND` | 3 | Plan不存在 |
| `UPMCTL_PLAN_INVALID` | 3 | Plan格式、摘要、绑定或文件身份无效 |
| `UPMCTL_PLAN_EXPIRED` | 3 | Claim提交前Plan已过期 |
| `UPMCTL_PLAN_NOT_ACTIONABLE` | 3 | Plan不是ACTION_REQUIRED |
| `UPMCTL_PLAN_ONLY_CAPABILITY` | 3 | 普通VM生命周期Plan目标位于Phase 3a执行范围外（包括R3 `k8s-2`）；cluster Apply 不使用该错误码 |
| `UPMCTL_APPROVAL_MISSING` | 3 | 缺少当前Plan的Approval |
| `UPMCTL_APPROVAL_INVALID` | 3 | Approval格式、摘要、绑定或文件身份无效 |
| `UPMCTL_APPROVAL_EXPIRED` | 3 | Claim提交前Approval已过期 |
| `UPMCTL_APPROVAL_REVOKED` | 3 | Admission槽包含合法Revocation |
| `UPMCTL_APPLY_UNSUPPORTED_ACTION` | 3 | action不属于当前受支持的固定VM、cluster或node workflow能力集 |
| `UPMCTL_APPLY_UNSUPPORTED_TARGET` | 3 | 目标不符合固定cluster或尾部普通Worker拓扑边界 |
| `UPMCTL_APPLY_UNSUPPORTED_RISK` | 3 | riskLevel与固定VM、cluster或node workflow不匹配 |
| `UPMCTL_APPLY_UNSUPPORTED_PROVIDER` | 3 | provider不是libvirt |
| `UPMCTL_APPLY_BASIS_DRIFT` | 3 | Config、Managed State或Observed State与Plan不一致 |
| `UPMCTL_ENVIRONMENT_BUSY` | 3 | 当前Environment锁由另一个有效执行持有 |
| `UPMCTL_VAGRANT_BUSY` | 3 | 同一workspace上的另一个upmctl Vagrant访问尚未完成；等待后重试，或使用`--timeout`显式限制等待 |
| `UPMCTL_OPERATION_NOT_FOUND` | 3 | 指定Operation不存在 |
| `UPMCTL_OPERATION_INVALID` | 70 | Operation、Claim或journal损坏、缺失或相互不一致 |
| `UPMCTL_NOT_IMPLEMENTED` | 3 | 命令已保留但本阶段不可用 |

同一Plan已被合法Claim不是错误；必须按幂等规则返回既有Operation。若Admission槽存在未知内容，必须返回`UPMCTL_APPROVAL_INVALID`或`UPMCTL_OPERATION_INVALID`，不得当作MISSING重试。

## 兼容策略

- Phase 3a继续使用`upmctl.upm.io/v1alpha1`。这是产品V1冻结前、RC阶段的一次明确兼容例外：Preflight的`applyDecision`和`executionAvailable`不再是固定常量、Approval状态新增`CLAIMED`，并新增R2 lifecycle Apply/Operation持久状态语义。消费者必须同时校验CLI版本/capabilities，不能仅凭`apiVersion`推断可执行范围。
- 该例外只允许在V1冻结前扩展当前`v1alpha1`，不得删除或重命名既有字段。V1冻结后，任何字段删除、重命名或既有枚举/字段语义变化都必须升级`apiVersion`；对应ADR记录本次例外及结束条件。
- 新增可选字段不要求升级版本。
- text 输出面向人类，不作为自动化解析契约。
