# Implementation Plan

## 产品交付里程碑

本文的 Phase 0 至 Phase 7 是实现依赖顺序，不等同于产品交付阶段。第一阶段产品交付
定义为 [M1: Administrator CLI](milestone-m1.md)：源代码必须完成通用安全执行底座、完整VM生命周期、
cluster deploy/start/stop/restart/destroy、Worker add/remove、verify/report和专业CLI交互；
正式交付仍需专用环境破坏性E2E、证据归档和Release工作树门禁。

因此，M1由本文Phase 0至Phase 5中与环境、VM、集群、Worker和通用Operation相关的范围组成；
Phase 6 Addon与Phase 7 Skill/MCP在M1验收后实施。任何较早技术Phase通过都不能单独表述为
“upmctl第一阶段开发完成”。

## Phase 0：Spec与工程骨架

- 冻结Master Spec、需求ID、CLI/输出/错误契约和验收场景。
- 创建独立Go模块、Runner、Application Service和测试约定。

完成标准：文档可追踪；`upmctl version/capabilities`可构建和测试。

## Phase 1a：安全只读基础

- Context discover和Managed State摘要绑定。
- version、capabilities、基础VM list/status。
- text/JSON/JSONL和稳定错误Envelope。
- 未验证legacy工作区不得执行Vagrantfile或kubeconfig。

完成标准：只对摘要绑定的Managed Environment执行外部观察；所有能力明确标记preview或不可用。

## Phase 1b：完整只读控制面

- Context discover、config validate、status。
- Vagrant/libvirt/Kubernetes VM完整observed state聚合。
- Node InternalIP、可信SSH endpoint元数据、固定`vagrant ssh NODE -c true`可达性探针、libvirt资源规格和只读块设备清单。
- 角色和期望拓扑必须来自安全解析的锁定配置。
- text/JSON/JSONL和稳定错误。

不属于Phase 1b：Operation journal、磁盘归属/删除判断、固定`true`探针之外的SSH命令或Guest观察、preflight、plan/apply、Addon状态和legacy工作区外部命令观察。

完成标准：不修改环境即可被动识别legacy工作区；只有可信Managed Environment可执行外部只读观察，并通过fixture测试。

## Phase 2a：Plan-only核心

- 只开放 `plan vm start --node NODE`。
- 实现配置摘要、现场摘要、规范化Plan摘要、风险模型和不可变Plan。
- 普通Worker start为R1；`k8s-1`/`k8s-2` start为R2。
- 规划结果固定为 `NOOP`、`BLOCKED` 或 `ACTION_REQUIRED`，三者均返回 `planId/planDigest`。
- 只有 `ACTION_REQUIRED` 将30分钟TTL的不可执行Plan原子持久化到 `.upmctl/plans/`。
- `.upmctl/plans/` 是控制面状态，也是本阶段唯一允许的持久写入；不得修改宿主机、VM、Guest或Kubernetes。
- 该历史阶段的 `plan vm stop/restart`、cluster/node/addon Plan、Approval、Apply和Operation当时继续返回 `UPMCTL_NOT_IMPLEMENTED`；后续 Phase 3a、3c及环境mutation阶段已替换其中的VM、cluster和node固定workflow。
- 覆盖确定性、Schema、路径安全、只读性、NOOP、BLOCKED和风险分级测试。

完成标准：`plan vm start`只在 `MANAGED_VALID` 且观察安全完整时产生 `ACTION_REQUIRED` Plan；生成Plan不会调用任何目标环境变更命令；未开放能力不能执行或回退到legacy脚本。

## Phase 2b1：Plan审计与只读Preflight

- 开放`plan get PLAN_ID`，安全读取并校验Plan Schema、摘要、ID、路径和文件身份。
- 开放`plan validate PLAN_ID`，只检查Plan工件、严格30分钟TTL、Environment、Config和Managed State绑定；不重新观察现场。
- 开放`preflight --plan-id PLAN_ID`，重新执行只读现场观察并比较Config、Managed State和Observed State摘要。
- Preflight固定报告Plan完整性、时效、环境、三个basis、观察安全、Executor、并发控制和Approval子系统检查。
- 即使只读检查全部通过，也固定`applyDecision=BLOCKED`、`executionAvailable=false`和`approvalStatus=NOT_AVAILABLE`。
- 不创建Approval、Operation、journal、lock或其他控制面状态，不修改Plan，不执行目标环境变更。
- Approval、Apply、Operation和Phase 2a未开放的Plan生成命令继续返回`UPMCTL_NOT_IMPLEMENTED`。
- 覆盖Plan路径逃逸、symlink、非普通文件、大小限制、重复key、未知字段、尾随JSON、摘要/ID篡改、TTL边界、环境不匹配、三类漂移、观察不完整、超时取消和只读性测试。

完成标准：三个新增命令只提供审计和执行前检查；Preflight重新观察但不改变环境或控制面状态；任何结果都不能进入Approval、Apply或Operation状态机。

## Phase 2b2a：人工Approval控制面

- 开放`approval grant/get/list/revoke`；正常`grant/revoke`仅允许本地人类控制TTY调用，`get/list`为只读接口。开发/测试另提供编译标签、环境ID和私有日志三重门槛保护的`approval grant --test-auto`，其工件使用独立自动化审计策略，不能进入普通发布或生产。
- 所有R1、R2、R3目标变更的正式产品流程都必须人工批准；测试自动批准只服务于一次性、隔离的开发/验证任务，不改变正式授权模型。
- grant只接受`--plan-id`，revoke只接受`APPROVAL_ID`；reason和typed challenge从控制TTY读取，actor由操作系统观察，禁止subject/reason/actor参数。
- 本地OS/TTY证据只用于审计，不冒充独立强身份认证。
- 每个Plan最多一个Approval，TTL为`min(approvedAt + 10m, plan.expiresAt)`，禁止覆盖、续期或重新批准同一Plan。
- Approval原子保存到`.upmctl/approvals/by-plan/<planId>.json`；Revocation与未来Claim共享`.upmctl/admissions/<planId>.json`原子互斥槽。
- 只开放Revocation写入；Plan Claim仅冻结Schema和内部边界，不开放命令且本阶段不得创建。
- Preflight读取审批状态并返回`MISSING|APPROVED|REVOKED|EXPIRED|INVALID`，但仍固定`applyDecision=BLOCKED`和`executionAvailable=false`。
- Skill可调用`approval get/list`，但Skill和MCP禁止调用或暴露`grant/revoke`。
- 在该历史阶段Apply、Executor、Operation journal、环境锁、cancel和resume继续返回`UPMCTL_NOT_IMPLEMENTED`；后续阶段已逐步开放固定VM、cluster和node workflow，未闭合Addon/MCP动作仍保持该错误。

完成标准：Approval和Revocation工件具备严格Schema、摘要/Plan/Environment绑定、路径安全、原子无覆盖和TTL边界测试；非TTY及自动化写审批被拒绝；只读查询不写状态；任何审批状态都不能执行Plan或创建Claim、Operation和锁。

## Phase 2b2b1：普通Worker `vm.start`最小执行闭环（历史）

本阶段不是完整VM生命周期发布，只把Phase 2a至2b2a已经冻结的一个Plan动作接入可审计Executor。

### 必须实现的范围

- 只执行`action=vm.start`、`riskLevel=R1`、provider为libvirt、目标为`k8s-3..k8s-8`的既有普通Worker。
- 目标必须同时被锁定配置、Managed State、Vagrant metadata、libvirt domain身份和Kubernetes Node身份绑定；角色、索引、UUID、Node UID或摘要不能安全证明一致时拒绝执行。
- 新开放的执行接口只有：
  - `upmctl apply --plan-id PLAN_ID`
  - `upmctl operation get OPERATION_ID`
- 唯一允许的目标环境变更命令为：

  ```text
  <absolute-vagrant-path> up NODE --provider=libvirt --no-provision
  ```

- 命令必须以Plan绑定的canonical workspace为`cwd`，使用固定参数、无Shell的安全mutation runner和显式最小环境；不得继承代理、凭据或可改变Vagrant行为的环境变量。
- 引入单环境排他锁、Plan Claim、durable Operation intent、不可变连续事件journal和只读Operation projection。
- `operation get`只从严格校验的Operation header和journal重建投影，不观察或修改目标环境，不修补损坏工件。
- `operation cancel/resume`冻结命令、状态和恢复语义契约，但本阶段保持关闭并返回`UPMCTL_NOT_IMPLEMENTED`；不得通过普通`apply`冒充resume。

### 固定执行顺序

每次首次Apply必须按以下持久化和副作用边界执行；任何实现不得交换“durable intent/Claim”和外部命令的先后顺序：

```text
Acquire environment/workspace lock
-> strict read and validate Plan, Approval and Admission
-> enforce Phase 2b2b1 worker-only capability
-> fresh observe and validate Config, Managed State and Observed State basis
-> publish durable Operation intent
-> atomically publish PlanClaim into the shared Admission slot
-> publish STEP_RUNNING journal event
-> execute the exact vagrant up command
-> perform targeted postcondition observation
-> publish terminal Operation event
-> release lock
```

- 外部副作用发生前，durable Operation和Plan Claim必须同时存在；若任一落盘失败，runner调用次数必须为零。
- Approval和Plan必须在Claim原子提交时仍有效。Claim成功后，Plan或Approval TTL自然到期不终止已经开始的同一Operation。
- Claim与Revocation竞争同一Admission槽，只允许一方成功；不得覆盖、替换或修补既有Admission。
- workspace锁覆盖同一Environment的检查、Claim、执行和终态记录；不同进程、不同Plan也不能并发改变同一环境。

### 幂等、故障和恢复边界

- 同一Plan重复Apply必须返回同一个Operation：`CREATED` durable intent但Claim/journal缺失时永久阻断普通Apply并固定`ordinaryApplyAllowed=false`，不得从可变进程状态重新构造Claim或继续提交；已经终态时返回既有结果；`STEP_RUNNING`后仍在运行或结果未知时返回既有in-progress投影。任何情况都不得创建第二个Operation，普通Apply不得再次调用Vagrant。
- 外部命令前失败记为`BLOCKED`或`FAILED`；不得创建伪造的`RUNNING`或成功结果。
- Vagrant返回非零后必须重新观察：仍明确`STOPPED`为`FAILED`；VM已经running但未满足健康后置条件为`PARTIAL`；最终状态无法安全判断、超时、进程信号或观察失败为`INTERRUPTED`。
- `PARTIAL`和`INTERRUPTED`不得自动关机，不得由普通Apply盲目重放，也不得自动uncordon或执行任何Kubernetes写操作。
- 为未来resume冻结的规则是先重新观察：已健康则收敛为`SUCCEEDED`；已running但未Ready只继续等待；只有明确仍`STOPPED`且后续Spec允许时才可再次执行`vagrant up`；UUID、Node UID或磁盘身份漂移必须停止并报告，不能自动修复。本阶段没有公开resume入口。

### 明确不支持

- `k8s-1`、`k8s-2`的实际Apply，以及不在`k8s-3..k8s-8`范围内的目标。
- 该历史阶段不包含`vm.stop`、`vm.restart`的实际Approval/Admission/Apply、cluster/node/addon动作、Worker add/remove、create/provision/destroy；后续Phase 3a、3c、4和5已实现其中固定VM、cluster和node workflow，Addon、通用create/provision/destroy仍不支持。
- `force`、跳过检查、底层参数透传、任意环境注入、任意Shell或SSH命令。
- 自动cordon/drain/uncordon、Kubernetes对象写入、失败补偿关机和事务级回滚。
- allowlist之外的文件系统（包括网络、分布式、FUSE、overlay、tmpfs和未知类型）上的控制状态，或多个宿主机共同管理同一workspace/Environment。
- `operation cancel`、`operation resume`及任何未列出的Operation写接口。

### 发布门槛

- Spec、ADR、CLI契约、Acceptance、Traceability和所有相关Schema先于Executor实现合并，并通过严格Schema/contract测试。
- 安全mutation runner必须验证absolute executable、exact argv、canonical `cwd`、环境allowlist、无Shell、进程组取消、有界输出和脱敏。
- unit、race和fault-injection测试必须覆盖：Approval缺失/过期/撤销/无效，三个basis漂移，R2/越界目标零副作用，Operation或Claim落盘失败零副作用，Apply与revoke竞态，同Plan 32并发Apply只执行一次，同Environment锁互斥，以及每个持久化边界崩溃。
- 必须覆盖Vagrant非零但VM实际running、UUID/Node UID漂移、SSH/Node/CNI等待超时、`PARTIAL`/`INTERRUPTED`不自动stop、重复Apply不重放和Operation工件篡改/截断/乱序/超限。
- 所有unit、contract、race和故障注入门禁通过前，禁止在真实环境运行Apply。之后只能在批准维护窗口选择可恢复的普通Worker做canary，并保存命令、Operation journal、前后身份、VM健康和Node Ready证据。
- 当前仍使用`apiVersion=upmctl.upm.io/v1alpha1`。这是0.x RC且V1契约尚未冻结；新字段和新Operation工件不提供旧rc4二进制的静默兼容。升级、执行和读取Operation必须使用同一发布版本的CLI。

完成标准（历史阶段）：获批普通Worker start Plan只能调用一次固定Vagrant命令；副作用前已具备Operation和Claim审计证据；并发、漂移、失败和中断均保守收敛且不会被报告为成功；未开放动作保持零副作用和`UPMCTL_NOT_IMPLEMENTED`。

## Phase 2b2b2：Operation恢复与控制（历史）

- 开放只阻止未开始步骤的`operation cancel`。
- 开放现有`vm.start`的观察式`operation resume`，不重放Vagrant。
- Operation绑定完整pre-mutation Baseline；恢复attempt绑定更高fencing token。
- 支持PARTIAL、INTERRUPTED及可信终态前崩溃的stale RUNNING重新观察。
- 扩展Executor至新的动作前，必须逐动作冻结前置检查、精确命令、后置条件、故障分类和补偿边界。

完成标准：unit、race、contract和fault-injection证明cancel零补偿、resume零mutation replay、
Baseline漂移fail-closed及恢复崩溃可继续；真实环境验证仍是发布门禁。

## Phase 3a：普通Worker `vm.stop` / `vm.restart`受控执行

- 将不可变 `plan vm stop --node NODE` 与 `plan vm restart --node NODE` 接入本地人类TTY Approval、fresh Preflight、Admission、Apply和durable Operation；Plan创建仍只读取受管环境、生成的Kubespray inventory和固定Kubernetes disruption证据。
- 执行范围严格限定为受管libvirt普通Worker `k8s-3..k8s-8`的R2 Plan。`k8s-1`单节点lifecycle拒绝，R3 `k8s-2`和非精确allowlist目标保留planning-only边界。
- stop/restart Plan绑定inventory digest、disruption digest、目标Node UID/InternalIP与boot ID；任一新鲜证据漂移、缺失或不安全均阻断。
- stop固定执行`cordon -> drain -> halt`；restart仅在前三步完整后追加`start -> health/new boot ID verification -> uncordon`。每个命令均须有`STEP_RUNNING`、命令receipt和fresh postcondition后才可`STEP_COMPLETED`。
- lifecycle Operation不支持resume，不得重放或补偿任何命令边界；`PARTIAL`/`INTERRUPTED`保留cordon和现场。

完成标准：unit、race、contract、schema和故障注入覆盖固定argv、journal边界、漂移、并发、异常结果与无自动补偿；真实停机/重启E2E只能在明确授权维护窗口的可恢复Worker上进行，并独立保存证据。在该E2E完成前不得表述为测试环境已验证或M1完成。

## Phase 3：VM生命周期

- 3a：VM start、普通Worker stop/restart（源代码实现；真实 R2 lifecycle E2E 待授权）。
- 3b：新环境非交互声明式配置初始化与显式静态校验（已实现；不部署环境）。
- 3c：Cluster start/stop/restart；不可变 cluster Plan、R3 TTY Approval、固定串行
  executor、full verify 和按步骤journal已完成源代码实现，详见[Phase 3c](phase-3c-cluster-lifecycle.md)；授权破坏性真实E2E仍是发布门禁。
- 人类TTY SSH。

## Phase 4：Cluster deploy和destroy（源代码已实现）

- 宿主机预检和准备适配器。
- 工作区、网络、Vagrant/Kubespray部署。
- kubeconfig、verify和destroy证据；真实环境破坏性E2E与Release证据待完成。

## Phase 5：Worker add/remove（源代码已实现）

- 连续拓扑planner。
- R3五步`VM no-provision -> exact named Guest Baseline -> facts -> scale.yml -> verify`；Guest Baseline
  保存typed结构化证据，失败为`PARTIAL/MAY_HAVE_STARTED`并通过新的`recover-add` Plan清理。
- 历史四步Plan/Operation仅精确兼容读取；Plan以`UPMCTL_PLAN_CONTRACT_STALE`阻断执行，
  Operation不可resume/replay。
- PDB/存储检查、remove_node.yml和内部VM destroy；真实环境破坏性E2E与Release证据待完成。

## Phase 6：Addon

- LVM allowlist和初始化。
- Prometheus、UPM Engine、UPM Platform、独立Nginx计划。
- 实时discovery和endpoint验收。

## Phase 7：Agent交付

- Codex Skill、CLI兼容检查和固定工作流测试。
- MCP Schema/adapter Preview；MCP Server不阻塞V1。
