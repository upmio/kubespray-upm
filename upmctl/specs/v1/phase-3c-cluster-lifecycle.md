# Phase 3c: M1 Cluster Start, Stop and Restart

状态：`In progress; immutable Plan、CLI、R3 local-human Approval、fresh read-only admission、durable Operation/Claim 已实现；cluster step executor、逐步 postcondition 和 full verify 尚未释放。`

## 1. 目标与范围

本阶段将以下 M1 命令接入同一条不可变 Plan、人工 TTY Approval、fresh
Preflight、Admission、Apply、durable Operation 和 verify 证据链：

```text
upmctl plan cluster stop
upmctl plan cluster start
upmctl plan cluster restart
upmctl apply --plan-id PLAN_ID
```

它复用 Vagrant/libvirt、Kubespray inventory 和 Kubernetes，不修改或替代
Vagrant/Kubespray。所有动作是 R3 全集群中断，必须由本地人类控制 TTY 批准。
本阶段不包含 `cluster deploy`、`cluster destroy`、node add/remove、Addon 安装、
通用 VM 创建/销毁或参数透传。

当前已交付的安全边界是：`plan cluster` 可生成不可变 R3 Plan；它只能在本地
控制 TTY 经人类确认，并在 fresh Preflight 重新证明固定拓扑、全体 VM identity
和初始统一电源状态后写入 Approval。该 Approval 是审计和明确意图记录，**不是
集群步骤执行授权**：Preflight 仍返回 `executionAvailable=false`、
`applyDecision=BLOCKED`。对已获批且 basis 未漂移的 Plan，`apply` 会在 canonical
环境锁内重新读取 Plan/Approval/config/Managed State/VM observation，构造并持久化
cluster Operation intent，发布并严格回读一次性 Plan Claim，记录 `CLAIM_RECORDED`，
然后在 executor-release boundary 以 `BLOCKED` /
`UPMCTL_CLUSTER_EXECUTOR_NOT_RELEASED` 终止。这个阶段不会运行 Vagrant 或
Kubernetes mutation；锁、Operation、Claim 和 journal 是可审计控制状态，不能被
解释为目标环境已发生变更。

执行协议的第一个可复用边界也已冻结在 `internal/clusterlifecycle`：它只接受
经验证的 M1 topology，生成并严格校验唯一的 stop/start/restart 节点序列。Plan
和未来 Operation 都必须消费这一同一模型；任意重排、插入、跳过或替换 Vagrant
步骤都会被 action contract 拒绝。该模块不包含 runner，因此本身不执行命令。

`internal/operation` 现已能校验并持久化模型层的 R3 cluster Operation intent：它
绑定 `Cluster/cluster`、完整 VM baseline、inventory digest、环境锁 fencing、唯一
的 Vagrant-only binding 和逐节点固定 workflow。Application Service 已在 executor
释放前创建该 intent 并写入 Claim/journal；该边界的目的，是让后续 executor 无法以
单 VM Operation 或任意 argv 旁路完整集群契约。

`internal/executor/clustervagrant` 也已冻结了每个集群步骤的最小进程边界：仅接受
已绑定的 R3 cluster action、`k8s-1..k8s-8`、固定 phase 和 canonical workspace，
且只能调用 `vagrant halt NODE` 或
`vagrant up NODE --provider=libvirt --no-provision`。它已连接到 Operation intent 的
binding，但 Application Service 尚未释放调用边界；在每步 journal、fresh
identity/postcondition 和完整 verify 协议全部实现前，不能因为该包存在而将 cluster
Apply 标为可执行或将 `BLOCKED` 结果报告为成功。

## 2. 固定拓扑与 Plan 边界

只有下列锁定 Kubespray inventory 拓扑可以生成可执行 Plan：

```text
k8s-1: 唯一 kube_control_plane + etcd 成员
k8s-2: UPM/存储约定 Worker
k8s-3..k8s-N: 普通 Worker
N: 3..8
provider: libvirt
```

Plan 必须绑定全部受管 VM 的 Vagrant machine、libvirt UUID/domain、Kubernetes
Node UID/InternalIP、boot ID（start/restart）、configDigest、Managed State digest、
Observed State digest 和最终 inventory digest。任何未知成员、UUID/Node identity
漂移、非 libvirt、多个 control-plane/etcd 成员、正在执行的 Operation 或不完整
观察均返回 `BLOCKED`；不得创建可 Apply 的 Plan。

`cluster stop` 只接受全体 VM 已证明 running/healthy 的集群；`cluster start` 只接受
同一身份集合已证明全部停机的集群；`cluster restart` 只接受全集群健康。部分运行绝不被
当作 reconcile 或自动修复。ACTION_REQUIRED Plan TTL 为 30 分钟，并且只写
`.upmctl/plans/`，不修改目标环境。

## 3. 固定执行工作流

每条外部命令前先写 `STEP_RUNNING`，命令回执及 fresh postcondition 确认后才写
`STEP_COMPLETED`。命令必须是绝对可执行文件、固定 argv、canonical workspace、清洁
allowlist 环境和无 Shell 的受控进程组。

### stop

cluster stop 不 cordon 或 drain。这是已批准的全面中断；逐节点 drain 会反复迁移 Pod，
并在最后节点上必然违反容量/PDB 预期。按以下顺序串行运行，任一节点完成后才允许下一台：

```text
vagrant halt k8s-N ... vagrant halt k8s-3
vagrant halt k8s-2
vagrant halt k8s-1
```

每台必须证明同 UUID、Vagrant `poweroff`、libvirt `shut off` 和固定 SSH 探针
`unavailable`。在 API 尚可用时观察控制面健康；停止 `k8s-1` 后预期 API 不可用，
不得把该预期结果误报为失败。最终成功要求全部受管 domain 已停机且 config/Managed State
未漂移。

### start

只对全停机集群按严格顺序串行运行：

```text
vagrant up k8s-1 --provider=libvirt --no-provision
  -> 同 UUID、SSH、唯一 etcd、API/control-plane 健康
vagrant up k8s-2 --provider=libvirt --no-provision
  -> 同 UUID、Node Ready、约定平台/存储节点健康
vagrant up k8s-3..k8s-N --provider=libvirt --no-provision
  -> 每台同 UUID、Node UID/InternalIP、SSH、Node Ready、CNI 和关键 DaemonSet 健康
-> full cluster verify
```

每台启动的固定等待总时限为 10 分钟，轮询间隔为 5 秒；CLI 不接受用户覆盖。start
失败不得自动停止已成功启动的 VM。

### restart 与恢复

restart 是同一 Operation 中完整的 stop 再 start。stop 未全部证明完成时不得进入 start；
最终必须证明每个 Node boot ID 改变，并通过 full cluster verify。任一失败保留现场，
不自动关机、开机、rollback 或补偿。

cluster Operation 的 resume 只能在每个 durable step receipt 和 fresh observation
能证明前一边界时，从第一个未完成步骤继续；不得从头重放。任何 inventory、UUID、Node
UID/InternalIP、boot ID 或电源状态不明均 fail-closed。

## 4. 验收与发布门槛

- `AC-M1-CLUSTER-001..003`、`UPMCTL-VAGR-005` 与 `UPMCTL-VAGR-010` 是本阶段
  权威验收引用。
- unit、race、schema、contract 和 fault-injection 必须覆盖顺序、每一步 journal、
  pre-step crash、命令超时/信号/非零、身份漂移、重复 Apply、同环境锁和 resume fencing。
- 真实 E2E 只能在明确授权维护窗口的可恢复专用环境执行，并保存 Plan、Approval、
  Preflight、Operation journal、运行日志、前后 UUID/UID/IP/boot ID 及全量 verify
  证据。在此之前不得声称集群生命周期已验证或 M1 已完成。
