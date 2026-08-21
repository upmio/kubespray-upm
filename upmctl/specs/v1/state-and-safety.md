# State, Plan and Safety

## 风险等级

| Level | Examples | Approval |
| --- | --- | --- |
| R0 | discover/status/inspect/verify/report | 不需要 |
| R1 | 启动已停止的普通Worker VM | 人工批准 |
| R2 | `k8s-1`/`k8s-2` start、Worker stop/restart、node remove/recovery、Addon install | 人工批准 |
| R3 | cluster deploy/start/stop/restart/destroy、node add（含可选数据盘初始化）、Bridge、`k8s-2` stop/restart | 明确人工批准 |

> 当前源代码交付阶段为M1 environment lifecycle：受管libvirt普通Worker `k8s-3..k8s-8`的R2 `vm.stop`/`vm.restart`、固定拓扑R3 cluster deploy/start/stop/restart/destroy、尾部Worker R3 node add和R2 node remove已可在本地人类TTY Approval、fresh Preflight和Apply门禁后执行固定workflow；`verify`/`report`为只读能力。R3 node.add只允许固定命名Guest provisioner；配置要求VG时先持久化受管QEMU by-id allowlist的mutation前证据，禁止扫描其他磁盘或force/wipe。`k8s-1`始终拒绝单节点lifecycle，R3 `k8s-2`单节点和非allowlist目标仍不能进入执行；固定cluster start/stop/restart支持按durable step receipt和fresh identity/topology observation执行action-specific resume，普通Worker lifecycle、node和environment Operation不支持resume。真实破坏性E2E与正式Release证据仍待完成。下列Phase 2小节保留为历史演进记录；若与Phase 3a/3c及`cli-contract.md`冲突，以后者为准。

从Phase 2b2a开始，所有会改变目标环境的R1、R2、R3 Plan均必须由人类批准。不存在“低风险自动批准”；Skill、MCP、后台进程和非交互调用都不能创建或撤销审批。

## Legacy Environment Adoption

Legacy工作区默认只能被动读取，因为Vagrant观察会执行Vagrantfile，Kubernetes观察可能执行kubeconfig credential plugin。把它升级为`MANAGED_VALID`属于信任边界变更，必须由本地人类控制TTY执行`environment adopt`，并记录OS actor、reason、typed challenge、request ID、CLI版本和UTC时间；PTY证据用于审计，不是现实身份的强认证。

接管前必须安全解析完整config，并闭合集合验证`.vagrant/machines`：节点只允许config声明的`k8s-1..N`，每个节点只能有真实`libvirt` provider目录和单一合法唯一UUID。拒绝其他provider、未知/缺失节点、symlink、路径逃逸和任何既有`.upmctl`状态。接管不得执行任何外部命令或修改目标环境。

接管状态以`.upmctl/state.json`原子无覆盖发布，绑定canonical workspace、Vagrantfile/config、存在的受支持kubeconfig及全部机器UUID。目录和文件固定`0700/0600`。发布失败清理本次新建空目录；readback失败只删除仍与本次内容和文件身份完全相同的工件，不触碰替换文件或并发创建的其他控制状态。

## Plan

### Phase 2a：Plan-only

Phase 2a只开放：

```text
upmctl plan vm start --node NODE
```

该命令只在 `MANAGED_VALID` 工作区中基于安全完整的当前观察生成规划结果。它不得执行Vagrant、virsh、kubectl、SSH或其他会改变宿主机、VM、Guest或Kubernetes状态的命令，也不得创建Operation或审批记录。

规划结果为以下三种之一：

| Result | Meaning | Persistence |
| --- | --- | --- |
| `NOOP` | 目标VM已经处于满足start目标的健康状态 | 只返回审计结果，不写Plan文件 |
| `BLOCKED` | 上下文、配置、观察完整性、身份一致性或安全前置条件不满足 | 只返回拒绝原因，不写Plan文件 |
| `ACTION_REQUIRED` | 目标尚未运行且允许规划start步骤 | 原子写入不可执行Plan |

三种结果都必须返回格式稳定的 `planId` 和语义稳定的 `planDigest` 以便审计；时间变化可以产生新的Plan实例ID，但不能改变相同语义输入的 `planDigest`。只有 `ACTION_REQUIRED` 的Plan会保存到 `<workspace>/.upmctl/plans/<planId>.json`。该目录是 `upmctl` 控制面状态，不是目标环境；这是Phase 2a唯一允许的持久写入，不能被解释为对VM或集群的修改。

持久化必须拒绝symlink、非普通目录、路径逃逸和覆盖已有同名Plan，并使用同目录排他临时文件、文件同步和原子无覆盖发布。Plan创建后30分钟过期，即 `expiresAt = createdAt + 30m`；过期Plan仍可用于审计，但未来Apply不得执行。

普通Worker start为R1；`k8s-1`或`k8s-2` start为R2。Phase 2a没有审批或执行能力，因此风险等级只用于Plan披露，不能让Plan变为可执行。

`plan vm stop/restart`、所有 `plan cluster/node/addon`、approval、`apply` 和 `operation` 在Phase 2a均必须返回稳定的 `UPMCTL_NOT_IMPLEMENTED`。

### Plan内容

Plan必须包含：

- planId、createdAt、expiresAt、riskLevel。
- ConfigDigest、ManagedStateDigest、ObservedStateDigest。
- 目标、受影响资源、前置条件和拒绝条件。
- 不可逆动作、数据影响和预计中断。
- 有序步骤、每步后置条件和验收引用。
- 所需 approval scope。

除上述 `.upmctl/plans/` 控制面状态外，`plan`阶段禁止任何持久写入；临时数据只能写入临时目录且不能改变目标系统。

## Phase 2b1：Plan审计与只读Preflight（历史）

Phase 2b1只在Phase 2a基础上开放：

```text
upmctl plan get PLAN_ID
upmctl plan validate PLAN_ID
upmctl preflight --plan-id PLAN_ID
```

`plan get`从当前Managed Environment的`.upmctl/plans/`安全读取Plan，严格校验Plan ID、文件身份、大小、JSON结构、Plan Schema、`planDigest`和`planId`内容绑定，返回原Plan、检查时间、过期标志和固定的`executionAvailable=false`。它不得运行外部命令或写入任何文件。

`plan validate`只检查本地控制面工件以及当前工作区的Environment、Config和Managed State绑定；它不重新观察Vagrant、libvirt或Kubernetes，因此`observedStateBinding`固定为`NOT_CHECKED`。Plan在`now == expiresAt`时已经过期。校验结果不能被解释为批准或可执行。

`preflight`必须重新读取Context、Config、Managed State和Plan，并通过现有只读观察适配器重新观察Vagrant、libvirt和Kubernetes。它比较Plan中三个basis摘要与当前摘要，拒绝过期、环境不匹配、配置或Managed State漂移、现场漂移、身份冲突、orphan和观察不完整。检查期间到期的Plan最终也必须被拒绝；不得重写Plan或自动扩大其步骤。

Preflight固定输出以下十项有序检查：

```text
PLAN_INTEGRITY
PLAN_TIME_VALID
ENVIRONMENT_MATCH
CONFIG_MATCH
MANAGED_STATE_MATCH
OBSERVATION_SAFE
OBSERVED_STATE_MATCH
EXECUTOR_CAPABILITY
CONCURRENCY_CONTROL
APPROVAL_SUBSYSTEM
```

前七项报告Plan和现场是否满足只读检查；后三项明确本阶段的执行器、并发控制和审批子系统均未开放。即使前七项全部通过，结果也必须是：

```text
preflightStatus=PASSED
applyDecision=BLOCKED
executionAvailable=false
approvalStatus=NOT_AVAILABLE
```

Phase 2b2a开始该字段扩展为五态。审批状态不改变`preflightStatus`的现场安全语义，也不解除固定的`applyDecision=BLOCKED`。

`PASSED`只表示已实现的只读检查通过，不表示`READY_TO_APPLY`。Phase 2b1不得创建或修改Approval、Operation、journal、lock、Plan或其他控制面状态；也不得执行Vagrant/virsh/Kubernetes/SSH变更命令。

`apply`、所有approval和operation命令，以及Phase 2a未开放的Plan生成命令，在Phase 2b1继续返回稳定的`UPMCTL_NOT_IMPLEMENTED`，不得创建状态或回退到legacy脚本。

## Phase 2b2a：人工Approval控制面（历史）

Phase 2b2a只新增以下命令：

```text
upmctl approval grant --plan-id PLAN_ID
upmctl approval get APPROVAL_ID
upmctl approval list
upmctl approval revoke APPROVAL_ID
```

`grant`和`revoke`只接受本地控制终端TTY上的直接人类调用。CLI从操作系统观察UID、用户名、主机名和终端，形成`approver/actor`审计上下文；这些字段以及reason都不能通过CLI参数、环境变量、配置文件、stdin管道、Skill或MCP传入。Reason和typed challenge必须从控制TTY同步读取。

```text
approver.source=human-cli
approver.authMethod=interactive-tty
humanPresence.method=typed-challenge
```

这是一条可审计的人机边界，不是强身份认证或授权系统；操作系统观察值不能证明对应现实身份。无控制TTY、Skill、MCP和其他自动化写审批调用必须被拒绝；重定向stdin不能成为reason或challenge输入源。`approval get/list`是只读接口，可由Skill调用来解释当前状态；它们不得改变Approval、Admission、Plan或目标环境。

每个Plan最多创建一个Approval，保存为`<workspace>/.upmctl/approvals/by-plan/<planId>.json`。Approval必须完整复制并绑定Plan的ID、摘要、Environment、action、target、riskLevel、approvalScope和basis，并记录`policyVersion=human-approval-v1`（或仅测试候选制品可用的`test-auto-approval-v1`）、`requestId`及`cliVersion`。产品目标允许完整、未过期、`ACTION_REQUIRED`且风险为R1/R2/R3的受支持 Plan 被本地人类批准；在该历史发布中实际只批准普通Worker R1 `vm.start`，M1 `vm.stop` / `vm.restart`的R2/R3 Plan当时是仅规划工件。Phase 3a已替换该范围：R2普通Worker `k8s-3..k8s-8` lifecycle Plan可被本地人类批准，R3 `k8s-2`仍须在TTY读取前以 `UPMCTL_PLAN_ONLY_CAPABILITY`拒绝。测试自动Approval必须同时受`upmctl_test`构建、精确环境ID、显式环境变量和私有运行日志约束，且其自动化presence标签不能被解释为人类确认。Approval有效期为：

```text
min(approvedAt + 10m, plan.expiresAt)
```

`humanPresence.confirmedAt`必须等于`approvedAt`，`expiresAt`必须严格晚于`approvedAt`。已有Approval无论当前为APPROVED、REVOKED、EXPIRED或INVALID，都不能被覆盖或重新授予；需要重新规划并批准新Plan。Approval文件必须使用与Plan相同的路径身份、防symlink、大小、重复key、未知字段、摘要绑定和原子无覆盖发布规则。

撤销不是修改Approval。`revoke`在`<workspace>/.upmctl/admissions/<planId>.json`原子无覆盖写入`ApprovalRevocation`。Phase 2b2b1的Apply将在同一Admission槽写入`PlanClaim`；同一Plan的Revocation和Claim互斥，从而避免“撤销”和“开始执行”并发成功。Phase 2b2a只定义并校验PlanClaim Schema，不开放任何Claim命令，也不得创建PlanClaim。

Approval状态规范化为：

| Status | Meaning |
| --- | --- |
| `MISSING` | 没有Approval文件 |
| `APPROVED` | Approval完整、绑定正确、未过期，且Admission槽不存在 |
| `REVOKED` | Admission槽包含与Approval和Plan正确绑定的ApprovalRevocation |
| `EXPIRED` | Approval完整但`now >= expiresAt` |
| `INVALID` | 文件身份、Schema、摘要、时间边界、Plan绑定或Admission内容无效 |

状态判定必须保守：无法安全证明时返回`INVALID`，不能降级为`MISSING`或`APPROVED`。`preflight`继续重新观察现场，并把`approvalStatus`扩展为上述五态；因为Executor、锁、Operation journal和Claim仍未开放，任何状态下都固定：

```text
applyDecision=BLOCKED
executionAvailable=false
```

Phase 2b2a仍不支持`apply`、Operation、Executor、环境锁、Plan Claim或目标环境变更。这些命令和内部能力必须保持关闭，不得创建`operations/`、lock或Claim，也不得回退调用legacy脚本。

## Phase 2b2b1：普通Worker `vm.start`执行闭环（历史）

Phase 2b2b1只开放以下执行接口：

```text
upmctl apply --plan-id PLAN_ID
upmctl operation get OPERATION_ID
```

Apply只接受action为`vm.start`、target为`k8s-3`至`k8s-8`、role为普通Worker、riskLevel为R1、provider为libvirt的完整`ACTION_REQUIRED` Plan。`k8s-1`、`k8s-2`、未知节点、控制面节点、R2/R3 Plan以及stop、restart、cluster、node、addon、create、provision和destroy都必须在执行器调用前拒绝。Apply不能运行Plan之外的步骤、接受`force`或任意参数透传，也不能回退调用legacy脚本。

### M1 lifecycle planning-only boundary（历史）

在该历史阶段，`plan vm stop`与`plan vm restart`可以生成包含锁定inventory角色、Kubernetes disruption摘要、Node UID和boot ID的不可变Plan，但没有执行路径。即使这些证据、Config、Managed State和普通Observed State比较均成功，Preflight也必须增加`UPMCTL_PLAN_ONLY_CAPABILITY` blocker。Phase 3a已替换这一全局规则，仅对范围外lifecycle Plan保留该阻断。

```text
preflightStatus=BLOCKED
applyDecision=BLOCKED
executionAvailable=false
```

这条规则专门阻止 Approval 的 `PrepareApproval/GrantApproval` 路径：生命周期 Plan 不得得到可作为人工审批基线的 `PASSED`，不得创建Approval、PlanClaim、Operation、lock或journal，也不得调用kubectl、Vagrant、virsh或legacy Shell。若收到不应存在的 lifecycle Approval、Claim 或Operation投影，当前版本必须按无效控制面状态fail-closed，绝不能返回`RETURN_EXISTING`。

`operation get`只安全读取并校验Operation header、journal和关联Plan/Claim，重建投影视图；它不得执行目标环境命令、补写事件、修复文件或隐式恢复Operation。`operation cancel`和`operation resume`的命令名及数据契约保留，但Phase 2b2b1必须稳定返回`UPMCTL_NOT_IMPLEMENTED`。本阶段没有取消、重试、恢复或回滚兼容路径。

### 单环境锁与持久化边界

每次Apply必须以canonical workspace标识Environment，并在读取执行工件前取得该Environment的排他锁。锁覆盖严格读取、重新观察、Operation/Claim发布、外部命令、后置观察和终态journal发布的完整区间。同一Environment的不同Plan、进程和request必须互斥；不同Environment可以并行。锁必须使用本机进程可回收的排他锁语义，不能把遗留锁文件本身当成持锁证明；进程崩溃后锁可以释放，但已发布工件不得删除或覆盖。

Phase 2b2b1只支持单主机管理明确allowlist中的本地持久文件系统：Linux仅`ext2/ext3/ext4`、`XFS`、`Btrfs`，Darwin仅`APFS`、`HFS`。所有未知类型以及网络、分布式、FUSE、overlay、tmpfs和其他伪文件系统均fail closed；不得用“未命中已知denylist”推断安全。多个主机共同管理同一工作区、无法证明排他锁语义或canonical workspace发生变化时也必须拒绝Apply。锁等待必须有界；超时只返回并发冲突，不得创建Claim或调用执行器。

Operation使用不可变header和连续编号、不可变、原子无覆盖发布的journal事件；读取时从header和全部事件重建projection。header、事件和Claim必须绑定Environment、Plan、Approval、action、target、riskLevel、basis摘要、request、CLI版本和彼此的ID/摘要。目录/文件仍遵循`0700/0600`、拒绝symlink和路径逃逸、同目录临时文件、fsync和原子无覆盖发布规则。事件缺号、重号、未知类型、非法状态转换、摘要不匹配、超限或被替换均视为tamper/INVALID，不得据此继续执行。

### Apply提交顺序

取得锁后，Apply必须按以下顺序执行，不得交换使外部副作用早于durable状态：

```text
1. 严格读取并校验Environment、Config、Managed State、Plan、Approval和Admission槽
2. 验证普通Worker-only执行能力，并重新观察Vagrant、libvirt和Kubernetes
3. 比较ConfigDigest、ManagedStateDigest和ObservedStateDigest，确认Plan和Approval此刻仍有效
4. 原子发布durable Operation intent
5. 在共享Admission槽原子无覆盖发布PlanClaim
6. 原子发布STEP_RUNNING journal事件
7. 执行唯一允许的vagrant命令
8. 对目标VM执行新的只读后置条件观察
9. 发布一个与事实相符的terminal journal事件
10. 释放Environment锁
```

任何目标环境副作用发生前，durable Operation intent、PlanClaim和`STEP_RUNNING`事件必须同时已安全落盘且readback验证成功。步骤4失败不能创建Claim；步骤5失败必须把已创建的Operation记录为`BLOCKED`且执行器调用次数为零；步骤6失败同样不得执行外部命令。发布失败、磁盘满、fsync失败或readback失败不能通过内存状态继续。

Apply必须在Claim提交时再次确认Plan未过期、Approval状态为`APPROVED`并且所有绑定仍一致。PlanClaim和ApprovalRevocation竞争同一个Admission槽，原子无覆盖发布保证并发Apply/revoke只有一方成功：Revocation先成功则Apply为`BLOCKED`且零副作用；Claim先成功则revoke必须拒绝。Claim一旦成功即单次消费该Approval；之后Plan或Approval TTL到期不终止同一个Operation，也不能授权第二个Operation。

### 幂等与崩溃一致性

一个Plan最多绑定一个Operation和一个PlanClaim。相同Plan的重复或并发Apply必须先安全定位既有Operation，而不是创建新ID或重放命令：

- Operation处于`CREATED`且Claim和journal均尚未发布，表示进程可能在intent与Claim之间崩溃。即使能证明执行器调用次数为零，Phase 2b2b1也不得从可变进程状态重新构造或发布该Claim；该Operation永久`ordinaryApplyAllowed=false`，重复Apply只返回同一`CREATED`投影，不得创建第二个Operation、发布Claim或调用执行器。管理员只能只读保留并检查工件，等待后续独立恢复Spec。
- 已有合法Claim、`RUNNING`状态或journal显示步骤正在进行时，返回同一Operation的in-progress结果，不得并行执行或继续到新的Vagrant调用。唯一窄例外是普通`node.remove`成功VM-destroy receipt之后的四文件本地publication：同一重复Apply必须先精确验证Plan、Approval、Claim、Operation、target、原始fencing、manifest、marker和before/after摘要；只有该证明成立，才可在同一lock ID、更高token下收敛本地文件并追加缺失的只读journal suffix。它不得创建新授权或attempt，亦不得重放任何外部mutation。
- 已有`SUCCEEDED`终态时，返回同一Operation并成功退出，执行器调用次数不增加。
- 已有`BLOCKED`或`FAILED`终态时，返回同一Operation和原失败，不得重新执行；再次尝试需要新观察、新Plan和新Approval。
- 已有`PARTIAL`或`INTERRUPTED`，或journal在`STEP_RUNNING`后缺少可证明的终态时，返回同一Operation并明确状态未知或需要恢复，绝不能由普通Apply盲目重放。由于Phase 2b2b1尚未开放resume，管理员只能只读检查现场并等待后续恢复能力或按独立人工故障流程处理。
- Operation、Claim或journal之间存在孤儿、冲突、错误绑定或无法证明的落盘边界时，按永久阻断、`INTERRUPTED`或INVALID保守处理，不得删除工件后重试。intent已落盘但Claim缺失是唯一可安全识别的零journal孤儿态：Approval仍投影为`APPROVED`、Admission为`OPEN`，Preflight为`BLOCKED`并返回既有`CREATED` Operation；不得误报`CLAIMED`。

进程退出、主机重启或锁意外释放不会使Claim和journal失效。后续调用不得依据“当前没有进程持锁”推断命令没有执行，也不得依据Vagrant进程退出码单独推断目标状态。

### 失败分类与恢复约束

在可能的外部副作用前发现安全前置条件不满足，结果为`BLOCKED`；内部持久化或执行准备故障且能证明执行器未调用时为`FAILED`。外部命令一旦开始，最终分类必须结合命令结果与一次新的目标观察：

| 可证明事实 | Terminal status | 行为 |
| --- | --- | --- |
| 所有start后置条件满足且身份未漂移 | `SUCCEEDED` | 保留完整journal |
| 能证明VM仍为原受管实例且仍是`STOPPED` | `FAILED` | 不自动重试 |
| VM已running/可能已启动，但健康后置条件未全部满足 | `PARTIAL` | 不自动stop、restart、uncordon或补做provision |
| 超时、信号、执行器状态未知或观察不足，无法证明最终状态 | `INTERRUPTED` | 不推测成功或失败，不自动重放 |
| domain UUID、Kubernetes Node UID或其他受管身份发生漂移 | `PARTIAL`或`INTERRUPTED` | 保守阻止，绝不自动修复或接管 |

非零Vagrant退出码不能直接等同于`FAILED`：若fresh observation显示VM已经running，必须为`PARTIAL`；无法判断则为`INTERRUPTED`。零退出码也不能直接等同于成功，只有全部后置条件满足才能为`SUCCEEDED`。任何`PARTIAL`/`INTERRUPTED`都不得执行补偿性关机。

未来resume在执行前必须取得同一Environment锁并重新观察：已满足全部后置条件时只能收敛为`SUCCEEDED`；已running但尚未健康时只能继续有界等待和观察；只有能够证明仍为同一受管且`STOPPED`的实例，且独立Spec明确允许时才可再次执行`vagrant up`；UUID/Node UID漂移必须阻止。以上规则冻结恢复安全边界，但Phase 2b2b1的`operation resume`仍不可用。

## 状态机

```text
PLANNED -> AWAITING_APPROVAL -> CREATED -> RUNNING
CREATED -> BLOCKED | FAILED
RUNNING -> SUCCEEDED | BLOCKED | FAILED | PARTIAL | INTERRUPTED
PARTIAL/INTERRUPTED -> re-observe -> RUNNING
```

该状态机从Phase 2b2b1开始用于已开放的普通Worker `vm.start`执行闭环。Phase 2a/2b1最多产生、读取和检查不可执行的 `PLANNED` 审计工件；Phase 2b2a可以创建或撤销Approval，但不进入`CREATED/RUNNING`，也不创建Operation journal。Phase 2b2b1可以进入终态，但`PARTIAL/INTERRUPTED -> re-observe -> RUNNING`转换仅是后续resume契约。Phase 3a把同一持久化边界扩展到普通Worker lifecycle；仅`vm.start`可观察式resume，lifecycle Operation仍不可resume。`NOOP`仍是Plan disposition，不是Operation终态；`CANCELLED`只由未开始步骤的cancel产生。

- `PARTIAL`：至少一个有副作用阶段完成，但目标未完全达到；调用方按失败处理。
- `INTERRUPTED`：无法确认最终状态；恢复前必须重新观察，不能直接重放。
- `BLOCKED`：安全前置条件不满足，拒绝继续。
- `cancel`未来也只会阻止未开始阶段，不承诺回滚；Phase 2b2b1不开放cancel。

## Phase 2b2b2：Operation恢复与控制（历史）

Phase 2b2b2开放：

```text
upmctl operation cancel OPERATION_ID
upmctl operation resume OPERATION_ID
```

cancel和resume都必须取得Operation所属Environment的排他锁，并严格验证Operation、Plan、
Approval、Claim、Config、Managed State、canonical workspace和journal。Operation header在首次
副作用前保存完整环境Baseline：观察源、非目标finding、受管VM闭集、每台VM身份/资源/磁盘/
cordon及规范化摘要。Resume必须与原始Baseline比较，不能把恢复时第一次观察当作新基线。

cancel只允许无`STEP_RUNNING`的CREATED/CLAIM_RECORDED Operation进入
`CANCELLED/NOT_STARTED`。它不发送信号、不停止VM、不删除资源、不执行补偿；步骤开始后的
cancel固定拒绝。对已有可信终态重复cancel只幂等返回原投影。

当前`vm.start` resume只进行新的、有界、只读观察，不调用mutation runner，也不再次运行
Vagrant。`PARTIAL`、`INTERRUPTED`以及journal证明步骤已开始但进程在可信终态前崩溃的stale
`RUNNING`，可以用同一lock ID、更高token开始连续的新attempt。新attempt首事件必须是带
recovery fencing的`RECOVERY`观察，禁止`STEP_RUNNING`和`COMMAND_COMPLETED`。全部Baseline、
身份和健康后置条件满足时才能收敛`SUCCEEDED`；STOPPED、漂移、不完整或超时保守保持失败态
或阻断。普通Apply始终不得冒充resume。

## Phase 3a：普通Worker lifecycle执行边界

Phase 3a仅允许受管libvirt普通Worker `k8s-3..k8s-8`的R2 `vm.stop`和`vm.restart`进入单VM执行；Phase 3c及后续environment mutation阶段还允许固定拓扑R3 cluster deploy/start/stop/restart/destroy、尾部Worker R3 node add和R2 node remove。各Plan分别绑定inventory、disruption或拓扑、VM UUID、Node UID/InternalIP、boot ID和初始状态；本地人类TTY Approval与fresh Preflight均为必经门槛。`k8s-1`单节点lifecycle始终拒绝，R3 `k8s-2`单节点和非精确allowlist目标保留只读Plan/`UPMCTL_PLAN_ONLY_CAPABILITY`边界。

Apply在Environment锁内重新验证所有绑定，先持久化Operation intent、Claim、Claim receipt、pre-execution observation和每个`STEP_RUNNING`，再执行唯一固定workflow：stop为`cordon -> drain -> halt`；restart在前三步完整后追加`start -> health/new boot ID verification -> uncordon`。每步均需命令receipt和fresh postcondition才能`STEP_COMPLETED`。stop成功后保持cordon；restart只在同UUID、同Node UID/InternalIP、新boot ID、Node Ready、CNI和关键DaemonSet健康的journal证据完整时uncordon。

任何`PARTIAL`或`INTERRUPTED`保留现场，不自动补偿、rollback或重放。`operation cancel`仍只允许第一个`STEP_RUNNING`前取消；普通Worker lifecycle、node和environment `operation resume`固定返回capability-unavailable，绝不猜测、继续或补偿cordon、drain、halt、start、uncordon或环境步骤边界。普通`node.remove`的同一已Claim Apply 在成功destroy receipt后的四文件publication崩溃窗口，是**内部Apply local-continuation**而非`operation resume`：它只接受完全绑定的manifest向量，禁止外部命令重放、新Plan/Approval/Claim/Operation/attempt；destroy POST已写入时不得推进publication fence。固定cluster start/stop/restart的`operation resume`必须在同一Environment锁内，以durable receipt、fresh身份/拓扑观察和递增fencing token确认第一个未证明步骤；未知回执、漂移、并发状态变化或观察不足均保持fail-closed且不得重放已证明命令。真实E2E只可在明确授权维护窗口的可恢复环境中执行；源代码实现不等于已完成测试环境验证。

## 漂移

以下任一不一致均阻止变更：Managed State、`config.rb`、Vagrant metadata、domain UUID、磁盘归属、Kubernetes Node身份、安装期网络/CNI/版本。人工SSH后必须重新观察。
