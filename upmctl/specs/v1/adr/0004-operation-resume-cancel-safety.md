# ADR-0004: Operation resume 与 cancel 安全底座

状态：`Accepted for M1 implementation`

## 背景

Phase 2b2b1 已为普通 Worker `vm.start` 持久化不可变 Operation intent、PlanClaim、
`STEP_RUNNING`、命令结果、观察结果和终态。普通 `apply` 对 `PARTIAL`、`INTERRUPTED`
或已开始但没有可信终态的 Operation 一律不重放。M1 要求实现
`operation get/cancel/resume`，但恢复不能把“再次运行命令”当成默认重试，取消也不能暗示
已经发生的副作用被回滚。

## 决策

### 1. journal attempt 是唯一恢复边界

首次 Apply 的事件使用 `attempt=1`。只有当前可信尾状态为 `PARTIAL` 或
`INTERRUPTED` 时，才允许追加 `attempt=N+1`；新 attempt 的第一个事件必须是
`OBSERVATION_RECORDED` 且 `phase=RECOVERY`。禁止以 `STEP_RUNNING`、
`COMMAND_COMPLETED` 或终态开始新 attempt，也禁止跳号、倒退或在不可恢复终态后追加事件。

每次 resume 必须在同一 Environment 排他锁内严格读取完整 Operation、Claim 和 journal，
重新发现 canonical workspace，并验证 Environment、Config、Managed State、目标 VM UUID、
Kubernetes Node UID、InternalIP、cordon 状态以及允许变化集。任一绑定或身份无法证明时，
不执行外部命令，并以稳定错误拒绝；已有可信 journal 不得被覆盖或删除。

### 2. `vm.start` 首个 resume 只重新观察

M1 的第一个可用 resume 切片只对现有 `vm.start` Operation 开放，并且不重放
`vagrant up`：

- 全部启动后置条件已经满足时，追加 RECOVERY 观察并收敛为 `SUCCEEDED`；
- 原受管 VM 正在运行但尚未健康时，只允许有界等待和重新观察；超时保持
  `PARTIAL`，观察中断或事实未知保持 `INTERRUPTED`；
- VM 仍为 `STOPPED`、身份漂移、工作区漂移或观察不完整时，本切片不再次执行 Vagrant，
  返回明确阻断/恢复结果；后续若要开放命令重放，必须为该动作补充独立 acceptance、
  故障注入和真实 canary 证据。

该限制避免把超时、信号或控制进程崩溃误判成“命令没有执行”。成功仍只由 fresh
postconditions 决定，不由旧退出码决定。

### 3. cancel 只阻止尚未开始的步骤

`operation cancel OPERATION_ID` 取得同一 Environment 锁并重新读取 journal 后，仅在以下
状态追加 `CANCELLED` 终态：

- durable intent 已存在但还没有 `STEP_RUNNING`；或
- Claim 已记录，但执行步骤尚未开始。

`CANCELLED` 必须具有 `sideEffectState=NOT_STARTED`。一旦存在 `STEP_RUNNING`，cancel
必须拒绝；它不终止正在运行的进程、不执行 `vagrant halt/destroy`、不 uncordon、不删除
资源，也不伪造回滚成功。对已经终结的 Operation 重复 cancel 只返回原投影，不追加事件。

### 4. 投影与调用方契约

`OperationInspection.recovery` 明确给出 `resumeAvailable` 和 `cancelAvailable`。调用方只能
把它们作为当前可信 journal 的能力提示，不能绕过 CLI 直接追加事件。`CANCELLED` 是独立
业务终态，不等于 `SUCCEEDED`、`BLOCKED` 或 `FAILED`；普通 Apply 仍不得重放。

## 必须验证的场景

- `PARTIAL/INTERRUPTED -> attempt+1 RECOVERY -> SUCCEEDED/PARTIAL/INTERRUPTED`；
- 新 attempt 以 `STEP_RUNNING` 开始、attempt 跳号、不可恢复终态后追加均在发布前拒绝；
- CREATED 或 CLAIM_RECORDED 可 cancel，`STEP_RUNNING` 后 cancel 零写入、零外部命令；
- resume 的环境锁互斥、身份/basis 漂移、journal 篡改和观察超时均 fail-closed；
- resume 已健康场景 runner 调用数为零，且 recovery journal 保持连续 hash chain；
- 真实测试仅在 unit、race、contract、schema 和 fault-injection 门禁通过后执行。

## 后果

该决策先提供可证明的观察式恢复和无副作用取消，不承诺通用重试、事务回滚或任意 Executor
恢复。未来 VM stop/restart、cluster 和 node 动作必须分别定义“步骤是否已开始”的 durable
证据、允许的恢复命令和后置条件，不能自动继承 `vm.start` 语义。
