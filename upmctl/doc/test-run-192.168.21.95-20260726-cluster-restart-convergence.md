# upmctl `cluster.restart` 收敛修复真实验收记录（2026-07-26）

本记录验证 `cluster.restart` 在真实 Vagrant/libvirt/Kubespray 环境中的完整闭环，
重点覆盖启动后 Kubernetes Node 尚未立即注册时的收敛窗口。所有环境变更均按
`Plan → Approval → fresh Preflight → Apply → Operation` 执行；使用的自动 Approval
仅是隔离测试候选制品的 `upmctl_test` 例外，不代表生产或普通 release binary 可以
绕过人工 Approval。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` (`mg-95node`) |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 候选制品 | `/root/upmctl-test/bin/upmctl-testauto-20260726-cluster-convergence` |
| 候选制品 SHA-256 | `c4eb52021608e6f9ba2d0ae3ea3bca11cf1fb25cff5a7e7d307d3b49dc1ed7f5` |
| 审计日志 | `/var/log/upmctl/runtime.jsonl`（远端权限 `0600`） |
| 本地质量门禁 | `go test -race ./...` 通过；`go vet ./...` 通过 |

## 失败复现与修复范围

修复前的真实执行在 `vagrant up` 返回 0 后立即检查，首次观察可能只有运行中的
domain/SSH，而 kubelet 尚未把 Node 注册回 API，导致错误的 `CLUSTER_COMMAND_FAILED`
或 `PARTIAL`。本次修复在同一个 Operation 和环境锁内增加
`waitForClusterUpPostcondition`：

- 每个启动步骤只重新执行有界的只读观察，不重放 Vagrant 命令；默认超时 10 分钟、
  观察间隔 5 秒；
- 等待 VM、SSH、Kubernetes Node、Ready 和 restart 所需的新 Boot ID 收敛；
- 最后一个启动步骤还要求 CNI 和关键 DaemonSet 健康，再由完整集群校验收尾；
- 超时、锁变化或观察失败仍保持 fail-closed，并把健康错误码写入 Operation terminal
  evidence；
- 本地测试覆盖“首次观察 Node 未注册、后续观察恢复健康”的场景。

## 真实执行工件

| 阶段 | requestId / 工件 | 结果 |
| --- | --- | --- |
| Plan | `e2e-g5-convergence-restart-plan-20260726` / `plan-230ba53a87545fbf6007d3fea210bcfc532445fdaf5f085e5758c8bfb35af991` | `ACTION_REQUIRED`, R3 |
| 自动 Approval | `e2e-g5-convergence-restart-auto-grant-20260726` / `approval-2d8a4ca7f8140d80b5d55bdc3768777a2d0ce951b3b1cb64ffa33ddc1c52e3f8` | `APPROVED` |
| fresh Preflight | `e2e-g5-convergence-restart-approved-preflight-20260726` | `PASSED`, `READY`, `OPEN` |
| Apply | `e2e-g5-convergence-restart-apply-20260726` | CLI exit `0` |
| Operation | `operation-fd0dbea969fb610d2bc169e1093dbc6500f873f20db59250bd60f75552c43f9f` | `SUCCEEDED`, `STARTED` |

Operation 采用固定顺序：先 halt `k8s-6` 到 `k8s-1`，再按 `k8s-1` 到 `k8s-6`
执行 `vagrant up --no-provision`。journal 目录共 51 条记录，链头/链尾连续且
完整性为 `VALID`；最后一条为：

```text
OPERATION_TERMINAL
status=SUCCEEDED
sideEffectState=STARTED
reasonCode=CLUSTER_WORKFLOW_SUCCEEDED
```

每个启动步骤都出现 `STEP_RUNNING → COMMAND_COMPLETED → POST_EXECUTION →
STEP_COMPLETED`，没有自动 rollback 或重放。

## VM 和 Kubernetes 身份证据

下表的 `before` 来自 Operation baseline，`after` 来自最后一次
`POST_EXECUTION` 观察；6 个节点的 Boot ID 均变化，且后置状态均健康。

| 节点 | before Boot ID | after Boot ID | 变化 | 后置健康 |
| --- | --- | --- | --- | --- |
| `k8s-1` | `69683d17-0a14-4b84-a117-4ea52067426d` | `0abfbafe-2b60-4f4b-bda8-c4152424aae8` | 是 | `RUNNING_HEALTHY`, Ready |
| `k8s-2` | `c6987fe6-4533-469b-8083-af3611492c08` | `c97a7d85-d1db-4002-b082-2495bee66de3` | 是 | `RUNNING_HEALTHY`, Ready |
| `k8s-3` | `be8926c0-2441-4a14-aa73-944882769c98` | `66c7e657-3426-404b-a37e-ecb650e7ea4d` | 是 | `RUNNING_HEALTHY`, Ready |
| `k8s-4` | `854fabfa-15e0-4476-97b3-ebcf05b005e4` | `a56f438e-d967-49e7-8fa3-88bbe805d6de` | 是 | `RUNNING_HEALTHY`, Ready |
| `k8s-5` | `25fae809-ae6a-40de-8ead-80b3805c9540` | `ed7c56ac-1a2b-45df-b0db-158c35a70239` | 是 | `RUNNING_HEALTHY`, Ready |
| `k8s-6` | `85f8caf5-5dd0-406d-adeb-43cd8947dbd3` | `ca781b79-7ff5-42fd-8e93-490a71f7a211` | 是 | `RUNNING_HEALTHY`, Ready |

## 只读验收结果

| 命令 | requestId | 结果 |
| --- | --- | --- |
| `status` | `e2e-g5-convergence-restart-status-20260726` | `HEALTHY`，6/6 VM、6/6 Node |
| `vm list` | `e2e-g5-convergence-restart-vm-list-20260726` | 6/6 `RUNNING_HEALTHY`，identity consistent，SSH reachable |
| `node list` | `e2e-g5-convergence-restart-node-list-20260726` | 6/6 Ready，`unschedulable=false`，`complete=true` |
| `verify` | `e2e-g5-convergence-restart-verify-20260726` | `VERIFIED`，CNI/关键 DaemonSet/DNS/Node 全部 healthy |
| `report generate` | `e2e-g5-convergence-restart-report-20260726` | `complete=true`，verification `VERIFIED` |

`verify` 与 `report generate` 均在远端真实运行，返回退出码 0、`findings=[]`；
API 可达，6 台 libvirt domain 均为 `running`。

## 审计证据与故障排查入口

- `runtime.jsonl` 对本次 `verify` 和 `report generate` 各记录一条 `start` 和一条
  `complete`，退出码均为 0；日志文件权限为 `0600 root:root`。
- Operation 原始工件位于 workspace 的 `.upmctl/operations/by-id/<operationId>/`，
  journal 位于其 `journal/` 子目录；Plan、Approval、Claim 和 journal 不应被删除或
  重建来“修复”失败。
- 本次留存摘要 hash：`runtime.jsonl` 为
  `5fbd0988a4c11222c2e56b38d2262edb1ae50c18593d8d3a03c5be31f4534600`；Operation
  `operation.json` 为 `3a3972aae109757cb4604c86de839d2a49aae04791846f25ffaeba691b124192`；
  journal 首条/末条文件分别为
  `92c46cb0fa58c3178b0e7fc62c01777788620bbe58ed1839e5afd5edaa416cc0` /
  `8b2dc73755fd068db5cdaf26398d1bf411390dd56c0564e7ea0184fc4ec29f2e`。这些工件和
  Plan/Approval 文件均为 `0600 root:root`。
- 修复前的失败 Operation（`operation-5caade8eb8325c38077a55b2622b171b2c450add65b78a0010e5bec07f2b48ef`
  与 `operation-39a5860b7606701fa33b6e6f1093ea44e73200e8d4806963f31406cb36b174ec`）没有
  被重放；本次验证使用了新的 Plan 和新的 Operation，符合不可重放策略。
- 如再次出现收敛超时，先读取 Operation terminal evidence、最后一条
  `POST_EXECUTION` 和 `/var/log/upmctl/runtime.jsonl`，确认是 Node/API 收敛、CNI/
  DaemonSet 健康还是环境锁变化；不要直接调用 Vagrant、virsh 或 kubectl 代替
  `upmctl` Apply。

## 结论

`cluster.restart` 的真实业务闭环通过：固定 halt/start 顺序、6 个节点身份重启证明、
启动收敛等待、Operation journal 和最终 `verify/report` 均成功。该结果证明本候选制品
在指定测试环境可用；Addon、MCP、任意参数透传以及其他尚未完成独立真实 E2E 的功能仍
按发布门禁单独判定，不能由本报告替代。
