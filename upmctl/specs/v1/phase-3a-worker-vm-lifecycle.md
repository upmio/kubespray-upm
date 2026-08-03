# Phase 3a: Ordinary Worker VM Stop and Restart

状态：`Accepted for implementation`

## 1. 交付目标

Phase 3a 将已有的不可变 `vm.stop` / `vm.restart` Plan 接入受控执行闭环，但只
覆盖已存在、受管且由锁定 Kubespray inventory 证明为普通 Worker 的
`k8s-3` 至 `k8s-8`。它复用 Vagrant/libvirt、Kubernetes 和 Kubespray，不重写
任何上游实现。

成功闭环为：

```text
plan -> read-only preflight -> local human approval -> apply
-> immutable operation + claim -> cordon -> drain -> halt
-> (restart only: start -> health + boot-ID verification -> uncordon)
-> operation/reportable evidence
```

所有外部变更必须使用固定 argv、绝对可执行文件、canonical workspace、最小清洁
环境和 durable journal receipt。命令退出码从不单独构成步骤或 Operation 成功。

## 2. Phase 3a 必须完成

- 对可执行的普通 Worker lifecycle Plan，Preflight 重新读取 inventory、Kubernetes
  disruption evidence、Node UID、InternalIP、boot ID 和 schedulability，并把其
  digest/安全结果展示为结构化检查；任一漂移、未知或不安全结果均阻断。
- 正常`approval grant`仅可从人类本地控制 TTY 为上述 R2 Plan 创建单次 Approval；
  仍拒绝自动化、Skill、MCP、reason/challenge 参数和非 TTY 调用。隔离开发/测试可使用带
  `upmctl_test`标签、精确环境ID和私有日志的`--test-auto`入口，生成明确的自动化审计Approval，
  但该入口不能进入生产或普通构建。
- `apply` 在 Environment lock 内再次验证 Plan、Approval、Config、Managed State、
  VM 观察、inventory 与 disruption evidence；在第一个外部命令前持久化 Operation
  intent、Claim、Claim receipt、pre-execution observation 和每个步骤的 `STEP_RUNNING`。
- stop 的唯一变更顺序严格为：

  ```text
  kubectl --kubeconfig BOUND cordon NODE
  kubectl --kubeconfig BOUND drain NODE --ignore-daemonsets --delete-emptydir-data --timeout=10m
  vagrant halt NODE
  ```

- restart 仅在 stop 的所有步骤完成后追加：

  ```text
  vagrant up NODE --provider=libvirt --no-provision
  kubectl --kubeconfig BOUND uncordon NODE
  ```

  `uncordon` 只能在新的 boot ID、原 VM UUID、原 Node UID/InternalIP、Node Ready、
  CNI 和关键 DaemonSet 健康均已观察并写入 journal 后执行。
  Phase 3a 的 restart Operation 必须在 intent 中固定五个步骤
  `cordon -> drain -> halt -> start -> uncordon`；不含 `uncordon` receipt 的四步
  workflow 不是有效 restart intent。
- 每个命令都必须先写 `STEP_RUNNING`，后写有界命令回执，随后进行 fresh observation；
  仅在命令为零退出且后置观察满足该步骤时写 `STEP_COMPLETED`。
- stop 成功要求：Vagrant `poweroff`、libvirt `shut off`、同 UUID、SSH `unavailable`，
  且同 Node 仍 cordoned。restart 成功额外要求同 UID/IP、不同 boot ID、完整健康，
  以及恢复到 Apply 前可调度状态。
- `operation get` 必须完整投影上述 receipt；`operation cancel` 只允许第一个
  `STEP_RUNNING` 前取消。Phase 3a 的 `operation resume` 对 lifecycle Operation 仍
  返回 capability-unavailable，绝不猜测或重放任一 cordon/drain/halt/start 边界。

## 3. 明确边界

- `k8s-1` 始终拒绝单节点 stop/restart。
- `k8s-2` 是 R3 UPM/存储约定节点。本阶段保留其只读 Plan，但因为尚未交付平台
  工作负载和本地数据专用检查，Approval、Apply、Operation 均固定拒绝。
- 已处于 cordoned/unschedulable 的普通 Worker 在本阶段不执行。该情形可生成 Plan
  供审计，但 Preflight/Apply 以 `UPMCTL_LIFECYCLE_SCHEDULING_STATE_UNSUPPORTED`
  阻断；不得伪造 cordon receipt，也不得隐式 uncordon。
- 不支持 cluster lifecycle、node add/remove、VM create/destroy、`vagrant reload`、
  provision、force poweroff、virsh power mutation、参数透传、自动补偿、自动 rollback
  或 Action-specific resume。
- 任何 `PARTIAL` / `INTERRUPTED` 保留 cordon、已驱逐 workload 和现场。普通 `apply`
  不重放，且不会停机、开机或 uncordon 来“修复”状态。

## 4. 发布门槛

1. unit、race、contract、schema、安全负向及故障注入门禁覆盖所有固定 argv、每个
   journal 边界、inventory/disruption/identity drift、并发 Apply 和异常命令结果。
2. 真实 E2E 只能在已授权维护窗口、可恢复普通 Worker 上进行；必须保存 Plan、Approval、
   Operation、runtime log、前后 VM/Node 身份、boot ID、cordon 状态和集群健康证据。
3. 在满足前两项前，发布说明只能称为实现中，不能称为测试环境已验证或 M1 完成。
