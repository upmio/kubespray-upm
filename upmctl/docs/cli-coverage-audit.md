# upmctl CLI 功能与测试覆盖审计

> 发布前的全局功能分类和机器可读测试案例已集中到
> [`../doc/README.md`](../doc/README.md)。本文保留能力审计和历史边界说明；
> 新的发布判定必须使用 `doc/release-test-catalog.yaml` 与最新执行记录。

## 当前结论

当前代码基线是已完成的 `phase-m1-environment-lifecycle`：`upmctl` 已公开受管环境接管、配置、VM/节点观察、Plan、Preflight、TTY Approval、Operation，以及 VM、cluster 和 node 的固定执行闭环；verify/report 是只读结果面。Addon、MCP、通用 VM create/destroy 和任意参数透传仍未开放。canonical release catalog 的最新完整记录为 `PASS`，其中 G4/G5/G6 已由正常候选制品和人类本地控制 TTY 完成真实 E2E。该结论绑定记录中的commit、制品SHA-256和测试环境；后续制品仍须保存自身的授权、回归和交付证据。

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

canonical release gate 已在专用、可恢复的普通 Worker 上完成实际启动，并保存人类
TTY Approval、Plan、Preflight、Operation、前后 VM/libvirt/Kubernetes 身份摘要及最终
状态。后续候选重验仍必须使用同样证据，且不得把 exit `0` 单独解释为 VM 已健康。

### Phase 3a vm.stop/vm.restart

canonical release gate 已在明确授权维护窗口中使用人类本地控制TTY完成普通Worker的
`vm.stop`、`vm.start`和`vm.restart`真实E2E，并验证Operation journal、身份、boot ID、
cordon和最终健康。inventory、拓扑、Pod/PDB/PV/PVC/StorageClass/VolumeAttachment证据仍
必须进入每个新Plan；`k8s-1`单节点lifecycle必须BLOCKED，R3 `k8s-2`必须保持
`UPMCTL_PLAN_ONLY_CAPABILITY`和零目标副作用。历史成功证据不能替代新制品的适用回归。

### Kubernetes Worker node.add/node.remove

`node.add` 和 `node.remove` 已在 `192.168.21.95` 对尾部 Worker `k8s-8` 完成独立
真实 E2E，包含 Kubespray facts/scale/remove、drain、Vagrant/libvirt、Managed State
和 Kubernetes Node 的前后证据；详见
[`doc/test-run-192.168.21.95-20260803-m1-node-scale-cilium.md`](../doc/test-run-192.168.21.95-20260803-m1-node-scale-cilium.md)。
当前支持边界仍是一次一台、连续下一个或最高编号普通 Worker；控制面、服务节点、
任意节点名和不安全存储场景继续阻断。

真实运行期间曾观察到一次只读 `operation get` 与 immutable control-state publication
并发时的瞬时 `UPMCTL_OPERATION_INVALID`，随后重试成功；bounded retry、回归测试和
修复制品的远端只读回归均已完成。后续 mutation 并发场景仍应保留原始 journal 并按
候选制品范围复验，但不再作为 canonical M1 release gate 的未完成项。

## 已完成的交付门禁与持续要求

固定拓扑 `cluster.destroy` 和 `cluster.deploy` 已在 192.168.21.95 完成真实清理、重建
和最终健康验收，详见
[`doc/test-run-192.168.21.95-20260729-m1-recovery-deploy.md`](../doc/test-run-192.168.21.95-20260729-m1-recovery-deploy.md)。
部署完成瞬间的 `verify=BLOCKED`、Vagrant 探测不可用和后续顺序重试均已原样记录；只读
等待不改变环境，最终交付仍以一致的 `status/vm list/node list/verify/report` 为准。

1. G4 已完成 `vm.stop`、`vm.start`、`vm.restart` 的人类TTY授权Apply、Operation查询和
   前后身份/健康证据；G5 已完成cluster stop/start/restart并保留安全resume及历史PARTIAL
   证据；G6 已完成尾部Worker add/remove。host-safe或`test-auto`结果不能替代这些证据。
2. 每个最终候选和正式制品仍须绑定干净commit、archive SHA-256、Pipeline、本地质量门禁、
   适用的真实环境回归与人工签署；canonical `PASS`不能自动认证内容发生变化的制品。
3. 继续保持direct VM、Addon、MCP和任意参数透传的fail-closed测试，不得把稳定拒绝扩大为
   已交付的Addon、MCP或通用平台能力。
4. control-state bounded retry 已有本地和远端只读回归；后续涉及并发写入的候选仍应核对
   Operation journal、snapshot和错误边界，不能以重试隐藏真实损坏。
5. 使用disposable workspace或快照进行重复验收；`upmctl`没有reset/unadopt，
   不得在生产工作区直接删除 `.upmctl` 伪造初始状态。

正确发布表述应区分：canonical M1 release gate 已`PASS`；具体新制品是否完成绑定其
commit/SHA-256的回归与发布流水线；Addon、MCP和其他不支持能力仍只通过fail-closed边界。
