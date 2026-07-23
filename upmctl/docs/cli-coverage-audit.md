# upmctl CLI 功能与测试覆盖审计

## 当前结论

当前代码基线是 `phase-3c-cluster-lifecycle-in-progress`：`upmctl` 已公开受限的
`vm.start` Apply和Operation查询/恢复接口，并已实现普通WorkerR2
`vm.stop`与`vm.restart`的受控执行闭环；固定拓扑 cluster Plan、TTY Approval、
fresh Preflight及admission-only Apply也已实现。它仍不能被称为“完整的管理员日常
运维 CLI”：cluster step executor/full verify、节点、Addon、verify/report和MCP
仍未实现，且普通Worker lifecycle与cluster admission尚无授权真实E2E证据，不能误写成
测试环境已验证能力。

机器可读的命令、风险和用例清单见
[cli-coverage-matrix.yaml](cli-coverage-matrix.yaml)。该矩阵区分“命令路径可用”
与“目标环境实际变更已获证实”；两者不能混为一个 PASS。

| 能力 | 当前状态 | 目标环境副作用 |
| --- | --- | --- |
| `plan vm start` | 已实现 | 无；仅 `ACTION_REQUIRED` 写不可变 Plan |
| `config init --non-interactive` / `config validate --file` | 已实现（静态配置切片） | 只创建指定的此前不存在0600配置文件；不访问workspace、不创建控制状态、不调用外部工具 |
| `apply` | 已实现但严格受限 | 批准后的R1 `vm.start`，以及受管libvirt普通Worker `k8s-3..k8s-8`的R2 `vm.stop`/`vm.restart` |
| `operation get/cancel/resume` | 已实现但严格受限 | get无副作用；cancel仅在步骤开始前写终态；resume只重新观察且仅支持`vm.start`，lifecycle不支持resume |
| `plan vm stop/restart` | 已实现，目标环境只读规划入口 | `ACTION_REQUIRED`本身不变更目标；仅eligible R2 Plan可在后续Approval、fresh READY和Apply后进入固定lifecycle workflow |
| 直接 `vm start/stop/restart/ssh` | 未开放 | `UPMCTL_NOT_IMPLEMENTED` |
| `plan cluster start/stop/restart` + cluster Approval | 已实现，R3 只读/TTY/admission 边界 | 不执行目标变更；已获批 Apply 持久化 Operation/Claim/journal 后以 `UPMCTL_CLUSTER_EXECUTOR_NOT_RELEASED` 返回 `BLOCKED` |
| cluster step executor/full verify、node/addon/verify/report | 未开放 | `UPMCTL_NOT_IMPLEMENTED` 或 capability unavailable |

`vm.stop`/`vm.restart`的lifecycle Plan达到`ACTION_REQUIRED`只表示不可变证据已固定，
不代表已经停机或重启。受管libvirt普通Worker `k8s-3..k8s-8`的R2 Plan可在本地人类TTY
Approval和fresh `READY`后进入固定workflow：stop为`cordon -> drain -> halt`，restart
追加`start -> health/new boot ID verification -> uncordon`。`k8s-1`、R3 `k8s-2`、范围外、
漂移或不安全Plan必须在任何目标变更前阻断；lifecycle Operation不得resume、重放或补偿。

相反，符合全部条件的已批准 R1 普通 Worker `vm.start` Plan 可以在 fresh
Preflight 中返回 `applyDecision=READY`、`executionAvailable=true` 和 exit `0`；
这只是可失效的只读判断，实际 Apply 仍会在环境锁内重新校验。

## 已覆盖的安全验证层

`upmctl/scripts/tests/audit-cli-contract.sh` 是不需要 workspace 的离线契约检查。
它验证 help、JSON/JSONL、usage、重复/空全局参数、运行日志，以及：

- `plan vm stop/restart` 被识别为公开的严格 Plan 命令；
- `apply` 和 `operation get/cancel/resume` 的畸形 ID 在访问 workspace 前被拒绝；
- 直接 VM 生命周期命令和仍未开放的命令继续稳定返回
  `UPMCTL_NOT_IMPLEMENTED`。
- 使用临时YAML/JSON输入覆盖非交互`config init`和显式`config validate --file`，不需要workspace或目标环境。

`upmctl/scripts/tests/host-safe-cli-coverage.sh` 是真实主机的非 TTY、零目标
变更检查。它在 `MANAGED_VALID` 工作区上保存前后 `.upmctl`、Vagrant、libvirt
和 Kubernetes 摘要，并且只允许以下安全路径：

- 所有 help（含 `apply`、`operation`）、版本、能力、只读观察和参数负向；
- 对 `k8s-1` 执行 `plan vm stop/restart`，只接受 `BLOCKED` Plan；不得产生 Plan
  文件或改变目标；
- 对不存在的 Plan 调用 `apply`，以及对不存在的 Operation 调用 `operation get`；
  它们证明公开接口的安全失败，不会进入执行器；
- 对 `operation cancel/resume` 只验证畸形 ID 的 usage 拒绝，不执行有效控制请求。

该脚本**不会**模拟 TTY、不会生成有效 Approval、不会调用有效 Apply/cancel/resume，
也不会尝试让一个真实 Worker 停机或重启。脚本通过只证明其定义的 host-safe
范围，不等于变更型管理员故事的真实 E2E 通过。

`upmctl/scripts/validate-test-environment.sh` 的 `--include-plan` 路径仍面向
未批准的 `vm.start` Plan：它验证 Plan、get、validate 和返回 BLOCKED 的
Preflight。它不是有效 Apply、Operation 恢复或 M1 lifecycle-Plan 执行测试。

## 管理员故事的真实验收边界

### R1 vm.start

要验证实际启动，需要专用、可恢复的测试 fixture：一个已停止的隔离普通 Worker、
完整的受管绑定、人工 TTY Approval 和明确的目标变更授权。验收必须保存 Plan、
Approval、Preflight、Operation、前后 VM/libvirt/Kubernetes 身份摘要以及最终
状态；不得把 exit `0` 单独解释为 VM 已健康。

### Phase 3a vm.stop/vm.restart

本轮已验收源代码中的规划、Approval/Preflight接线、固定executor、durable journal、
故障注入和拒绝边界；inventory、拓扑、Pod/PDB/PV/PVC/StorageClass/VolumeAttachment
证据仍必须进入Plan。`k8s-1`单节点lifecycle必须BLOCKED，R3 `k8s-2`必须保持
`UPMCTL_PLAN_ONLY_CAPABILITY`和零目标副作用。真实停止/重启只能在明确授权维护窗口的
可恢复Worker上执行；在该证据存在前，不得声称测试环境E2E通过。

## 仍需完成的交付门禁

1. 在专用测试环境完成R2 `vm.stop`和`vm.restart`的授权Apply、Operation查询、前后
   UUID/UID/InternalIP/boot ID/cordon/健康证据及失败边界验证；host-safe测试不能替代它。
2. 保持R1 `vm.start`的授权Apply、Operation查询、失败恢复和
   前后身份/健康证据；host-safe 测试不能替代它。
3. 继续保持direct VM、cluster executor/full verify、node、addon和任意参数透传的fail-closed测试；cluster admission需验证 Claim/Operation 持久化和 `sideEffectState=NOT_STARTED`。
4. 使用disposable workspace或快照进行重复验收；`upmctl`没有reset/unadopt，
   不得在生产工作区直接删除 `.upmctl` 伪造初始状态。

在上述门禁完成前，正确发布表述是“Phase 3a普通Worker lifecycle源代码实现、真实E2E待授权”，
而不是“全部管理员运维能力已交付”或“真实停机/重启已验证”。
