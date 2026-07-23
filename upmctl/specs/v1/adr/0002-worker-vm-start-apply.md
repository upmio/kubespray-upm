# ADR-0002: Phase 2b2b1 Worker VM Start Apply Boundary

状态：Accepted

## 背景

Phase 2a已经能为`vm.start`生成不可变Plan，Phase 2b1能重新观察并执行只读Preflight，Phase 2b2a能由本地人类控制TTY创建或撤销Approval。但在rc4中，任何Approval仍固定`applyDecision=BLOCKED`，不存在Executor、环境锁、Plan Claim或Operation journal。

一次性开放完整VM生命周期、cancel和resume会同时引入目标选择、并发、副作用、恢复和补偿语义，无法用一个最小可证明的发布切片验证。首个执行版本因此只连接一个低风险、固定命令、可观察后置条件的动作。

## 决策

### 1. 交付切片

新增Phase 2b2b1，只允许执行满足全部条件的Plan：

- `action=vm.start`；
- `riskLevel=R1`；
- provider为libvirt；
- target为`k8s-3..k8s-8`；
- target由锁定配置证明为普通Worker，且是已经存在并受管的VM和Kubernetes Node；
- Plan、Approval、Environment、Config、Managed State、Observed State、Vagrant/libvirt身份和Node身份均通过严格校验。

本阶段新增的公开可用命令只有`apply --plan-id`和`operation get`。`operation cancel`、`operation resume`及其状态转换仅冻结契约，CLI保持关闭。Skill或未来MCP可以在读取到真实人类Approval后调用Apply，但仍不能创建、撤销或伪造Approval。

### 2. 精确副作用边界

Executor唯一可以发起的目标环境变更是：

```text
<absolute-vagrant-path> up NODE --provider=libvirt --no-provision
```

它必须使用Plan绑定的canonical workspace作为`cwd`，通过无Shell、固定argv、安全环境allowlist的mutation runner执行。禁止PATH解析后的不确定可执行文件、参数透传、任意环境变量、SSH命令、legacy脚本回退及任何附加Kubernetes写操作。

upmctl不会在start后自动uncordon。是否曾被cordon、何时uncordon属于独立、明确批准的管理员操作，不能隐含在`vm.start`内。

### 3. Durable-before-side-effect

首次Apply固定执行：

```text
environment lock
-> strict artifact validation
-> worker-only admission
-> fresh observation and basis validation
-> durable Operation intent
-> atomic PlanClaim
-> STEP_RUNNING event
-> exact vagrant up
-> targeted postcondition observation
-> terminal event
-> unlock
```

Operation intent和Plan Claim必须都在任何外部副作用前durable。Operation intent先于Claim，使Claim能够引用已经存在的Operation；此时Operation projection为`CREATED`。若进程在两次发布之间崩溃，后续同Plan Apply只能在锁内重新校验后为同一Operation继续完成纯副作用前的Claim阶段，不创建第二个Operation。只有Claim和`STEP_RUNNING`均已durable后才允许首次执行Vagrant。若无法证明外部副作用尚未开始，就不得沿此路径继续；若Claim失败或发现Revocation，Operation以副作用前的阻断/失败终态结束。

Claim和Revocation写入同一不可覆盖Admission槽，存储层竞争结果只能有一个成功。Plan和Approval必须在Claim提交瞬间有效；Claim已经成功后，它授权的是同一个已开始Operation，后续TTL到期不会中途撤销该Operation。

### 4. Operation存储模型

Operation采用不可变header加连续编号、逐事件原子发布的不可变journal。当前状态是读取时从严格校验的事件序列重建的projection，而不是可原地修改的权威JSON。

这一选择保证每个持久化边界可做故障注入，避免追加JSONL半行或可变状态文件覆盖导致无法判断是否已经执行副作用。未知字段、重复JSON key、尾随内容、非连续序号、摘要或引用不一致、symlink、非普通文件和超限工件均拒绝读取；不得自动修补。

`operation get`只执行该离线重建，不调用Vagrant、virsh、kubectl或SSH，不写控制状态。

### 5. 锁、幂等和单次消费

锁以Environment/canonical workspace为粒度，并覆盖Apply检查、Claim、外部执行、后置观察和终态记录。V1仍只支持单宿主机本地文件系统；网络文件系统和多宿主机共同操作同一工作区不受支持。

一个Plan只能Claim一次并关联一个Operation。对同一Plan重复Apply：

- 只有`CREATED` durable intent、且严格证明Claim和`STEP_RUNNING`均未发布：在锁内重新校验并只继续该Operation的副作用前协议；
- 已有终态Operation：返回同一Operation；
- `STEP_RUNNING`后已有运行中Operation：返回同一in-progress Operation；
- 已有`PARTIAL`或`INTERRUPTED`：返回同一Operation并要求未来显式resume；
- 不得创建新Operation或再次调用Vagrant。

因此普通Apply不是恢复命令，调用方重试不会造成盲目重放。

### 6. 结果和恢复语义

- 副作用前拒绝为`BLOCKED`，内部持久化/执行准备失败为`FAILED`，runner调用次数为零。
- Vagrant非零且重新观察明确仍为`STOPPED`时为`FAILED`。
- VM可能已经启动但健康后置条件未满足时为`PARTIAL`，不得自动关机。
- 超时、信号、runner状态不明或无法可靠重新观察最终状态时为`INTERRUPTED`，不得猜测成功或失败。
- 健康后置条件全部满足才是`SUCCEEDED`。

未来resume必须先重新观察：已经健康则只追加`SUCCEEDED`；已经running但未Ready只继续等待后置条件；只有能证明仍为`STOPPED`且届时Spec明确允许时才可再次调用`vagrant up`；VM UUID、Node UID、磁盘或环境身份漂移必须阻断，不能自动修复。Phase 2b2b1没有公开resume入口。

### 7. API版本兼容策略

本阶段继续使用`apiVersion=upmctl.upm.io/v1alpha1`。项目仍处于0.x RC且V1契约尚未冻结，Phase 2b2b1可以扩展Preflight、Approval/Admission和Operation相关字段，并替换此前未开放的Operation占位结构。

该选择不代表静默向后兼容：旧rc4二进制不得读取、恢复或执行新版本生成的Operation/Admission工件；升级时必须使用同一发布版本的CLI完成Plan、Approval、Apply和Operation读取。遇到未知或不兼容工件必须显式拒绝，不能降级解释。V1冻结前是否升为`v1alpha2`在出现已发布消费者兼容承诺时重新评估。

## 非范围

- `k8s-1`、`k8s-2`及`k8s-3..k8s-8`之外目标的实际Apply。
- stop、restart、cluster、node、addon、create、provision、destroy和任意legacy脚本编排。
- force、底层参数透传、自动cordon/drain/uncordon、补偿关机和事务级回滚。
- 公开cancel/resume、自动恢复、网络文件系统锁和多宿主机控制面。

## 后果

首个执行版本的产品表述必须是“获批普通Worker VM start最小闭环”，不能表述为完整VM管理或完整Operation恢复。它增加了Operation/Claim存储、锁和安全mutation runner的实现成本，但把第一次真实副作用限制为一个可精确断言的命令，并使崩溃、并发、撤销和调用方重试都有保守、可审计的结果。

扩展任何新动作前，必须另行冻结目标范围、风险、前置检查、精确命令、后置条件、故障分类、补偿和恢复规则，不能把本ADR当作通用执行授权。
