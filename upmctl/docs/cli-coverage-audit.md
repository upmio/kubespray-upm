# upmctl CLI 功能与测试覆盖审计

> 发布前的全局功能分类和机器可读测试案例已集中到
> [`../doc/README.md`](../doc/README.md)。本文保留能力审计和历史边界说明；
> 新的发布判定必须使用 `doc/release-test-catalog.yaml` 与最新执行记录。

## 当前结论

当前代码基线是 `phase-m1-environment-lifecycle`：`upmctl` 已公开受管环境接管、配置、VM/节点观察、Plan、Preflight、TTY Approval、Operation，以及 VM、cluster 和 node 的固定执行闭环；verify/report 是只读结果面。Addon、MCP、通用 VM create/destroy 和任意参数透传仍未开放。源码和 fixture 测试通过不等于远端真实破坏性 E2E 已完成，真实目标变更必须单独记录授权和证据。

机器可读的命令、风险和用例清单见
[cli-coverage-matrix.yaml](cli-coverage-matrix.yaml)。该矩阵区分“命令路径可用”
与“目标环境实际变更已获证实”；两者不能混为一个 PASS。

| 能力 | 当前状态 | 目标环境副作用 |
| --- | --- | --- |
| `plan vm start` | 已实现 | 无；仅 `ACTION_REQUIRED` 写不可变 Plan |
| `config init --non-interactive` / `config validate --file` | 已实现（静态配置切片） | 只创建指定的此前不存在0600配置文件；不访问workspace、不创建控制状态、不调用外部工具 |
| `apply` | 已实现但严格受限 | 批准后的 R1 `vm.start`、R2 Worker `vm.stop`/`vm.restart`、R3 cluster deploy/destroy/start/stop/restart，以及 R2 tail-worker node add/remove |
| `operation get/cancel/resume` | 已实现但严格受限 | get无副作用；cancel仅在步骤开始前写终态；resume只重新观察`vm.start`，或按durable receipt继续固定cluster start/stop/restart；普通Worker lifecycle、node和environment不支持resume |
| `plan vm stop/restart` | 已实现，目标环境只读规划入口 | `ACTION_REQUIRED`本身不变更目标；仅eligible R2 Plan可在后续Approval、fresh READY和Apply后进入固定lifecycle workflow |
| 直接 `vm start/stop/restart` | 未开放 | `UPMCTL_NOT_IMPLEMENTED`；必须走 Plan/Approval/Apply |
| `vm ssh` | 已实现，人类 TTY only | 只打开观察式 SSH，会校验受管运行中 VM；不接受机器输出或自动化 TTY |
| `plan cluster deploy/destroy/start/stop/restart` + cluster Approval | 已实现，R3 固定执行闭环 | 仅固定 Vagrant workflow，逐步 postcondition 和 full verify 后才成功 |
| `plan node add/remove` + Approval | 已实现，R2 固定尾 Worker 闭环 | 仅允许下一个或最高编号普通 Worker，串联 Vagrant/Kubespray/kubectl |
| `node list/status`, `verify`, `report generate` | 已实现，只读 | 观察失败时返回结构化 findings 和 exit 3，不伪造成功 |
| Addon、MCP、通用 VM create/destroy | 未开放 | `UPMCTL_NOT_IMPLEMENTED` 或 capability unavailable |

`vm.stop`/`vm.restart`的lifecycle Plan达到`ACTION_REQUIRED`只表示不可变证据已固定，
不代表已经停机或重启。受管libvirt普通Worker `k8s-3..k8s-8`的R2 Plan可在本地人类TTY
Approval和fresh `READY`后进入固定workflow：stop为`cordon -> drain -> halt`，restart
追加`start -> health/new boot ID verification -> uncordon`。`k8s-1`、R3 `k8s-2`、范围外、
漂移或不安全Plan必须在任何目标变更前阻断；普通Worker lifecycle、node和environment Operation不得resume、重放或补偿；cluster start/stop/restart resume遇到身份、拓扑或回执不确定时同样fail-closed。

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

### Kubernetes Worker node.add/node.remove

`node.add` 和 `node.remove` 已在 `192.168.21.95` 对尾部 Worker `k8s-8` 完成独立
真实 E2E，包含 Kubespray facts/scale/remove、drain、Vagrant/libvirt、Managed State
和 Kubernetes Node 的前后证据；详见
[`doc/test-run-192.168.21.95-20260803-m1-node-scale-cilium.md`](../doc/test-run-192.168.21.95-20260803-m1-node-scale-cilium.md)。
当前支持边界仍是一次一台、连续下一个或最高编号普通 Worker；控制面、服务节点、
任意节点名和不安全存储场景继续阻断。

真实运行期间观察到一次只读 `operation get` 与 immutable control-state publication
并发时的瞬时 `UPMCTL_OPERATION_INVALID`，随后重试成功；本地已增加 bounded retry
和回归测试，修复制品的远端并发回归仍是发布前待办。

## 仍需完成的交付门禁

固定拓扑 `cluster.destroy` 和 `cluster.deploy` 已在 192.168.21.95 完成真实清理、重建
和最终健康验收，详见
[`doc/test-run-192.168.21.95-20260729-m1-recovery-deploy.md`](../doc/test-run-192.168.21.95-20260729-m1-recovery-deploy.md)。
部署完成瞬间的 `verify=BLOCKED`、Vagrant 探测不可用和后续顺序重试均已原样记录；只读
等待不改变环境，最终交付仍以一致的 `status/vm list/node list/verify/report` 为准。

1. 在专用测试环境完成R2 `vm.stop`和`vm.restart`的授权Apply、Operation查询、前后
   UUID/UID/InternalIP/boot ID/cordon/健康证据及失败边界验证；host-safe测试不能替代它。
2. 保持R1 `vm.start`的授权Apply、Operation查询、失败恢复和
   前后身份/健康证据；host-safe 测试不能替代它。
3. 继续保持 direct VM、Addon、MCP 和任意参数透传的 fail-closed 测试；对尚未完成的 cluster
   start/restart 验证 Claim、Operation、逐步 receipt、postcondition 和最终 Managed State
   更新；`cluster.start` 已有 `PARTIAL` 证据，不得覆盖结论。
4. 将 control-state 并发读写修复制品部署到测试主机，完成一次真实写入期间的
   `operation get` 回归，并把结果追加到新的 test-run 记录；在此之前不把瞬时错误修复
   宣称为远端发布证据。
5. 使用disposable workspace或快照进行重复验收；`upmctl`没有reset/unadopt，
   不得在生产工作区直接删除 `.upmctl` 伪造初始状态。

正确发布表述应区分：本地代码/fixture 已通过；远端只读串联已通过；破坏性 cluster/node/VM E2E 是否执行必须按授权窗口和证据单独声明。
