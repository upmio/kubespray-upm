# upmctl 测试环境真实 Apply 验收记录（2026-07-25/26）

本记录覆盖测试候选制品在 `192.168.21.95` 上经过真实 `cluster.destroy` 清理、
`cluster.deploy` 重建以及只读验收的完整闭环。Apply 使用的是隔离测试候选制品的
自动 Approval 例外，不代表生产环境或普通 release binary 可以绕过人工审批。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` (`mg-95node`) |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 候选制品 | `/root/upmctl-test/bin/upmctl-testauto-20260725-clusterstartfix3` |
| 候选制品 SHA-256 | `26582fb183b2d99e30059fe37e9ff493d61e2150a1f3e38fd84a4dd2a42c59dd` |
| 审计日志 | `/var/log/upmctl/runtime.jsonl`（远端权限 `0600`） |

## 清理与部署闭环

### 1. 恢复性清理

此前 `cluster.restart` 真实测试在 `k8s-3` 启动后置检查过早失败，形成
`PARTIAL` Operation（`operation-39a5860b7606701fa33b6e6f1093ea44e73200e8d4806963f31406cb36b174ec`）。
按不可重放策略没有重试旧 Operation，而是新建并执行清理 Plan：

| 工件 | 值 |
| --- | --- |
| Plan | `plan-be05c5b9d106c06cd7b91eb99c95d5ee705641fa2ad5d9763a46a4bb0856c982` |
| Approval | `approval-60ab1ad6ae51057840167dab36af879886ea0b15a629ae73beb0f8f4b8ea638c` |
| Operation | `operation-8314f78ee0474f02b932da5df769f39fb340743468e0f88e60e85b1622b29b0c` |

该 Operation 为 `cluster.destroy`，结果为 `SUCCEEDED`，journal `VALID`、7 条；
清理后 `status` 观察到 `libvirtDomains=0`、Kubernetes API 不可用，确认进入空环境。

### 2. 真实 cluster.deploy

执行顺序为 `plan → approval grant --test-auto → fresh preflight → apply → operation get`：

| 阶段 | requestId / 工件 | 结果 |
| --- | --- | --- |
| Plan | `e2e-g5-final-deploy-plan-20260725` / `plan-ad33d3d6432feea9f7b8e67527476387406a79da52c3fda82dc190b81fc4b042` | `ACTION_REQUIRED`, R3 |
| 自动 Approval | `e2e-g5-final-deploy-auto-grant-20260725` / `approval-c2143197191b78abebb85111a6dcc06bb67b427846aa6f6c38c2e9958bcff05d` | `APPROVED` |
| fresh Preflight | `e2e-g5-final-deploy-approved-preflight-20260725` | `PASSED`, `READY`, `OPEN` |
| Apply | `e2e-g5-final-deploy-apply-20260725` | CLI exit `0` |
| Operation | `operation-a2dc150faf8456d720e17ee3504f6526b556efe733e07c836255782694d13aae` | `SUCCEEDED`, `TERMINAL` |

Operation journal 的 `CLUSTER_PROVISION` 命令回执为 exit code `0`，stdout 未截断；
后置观察为 `RUNNING_HEALTHY`，终态 reason 为 `ENVIRONMENT_WORKFLOW_SUCCEEDED`，
journal `VALID`、7 条，`sideEffectState=STARTED`。

## 只读验收结果

| 命令 | requestId | 结果 |
| --- | --- | --- |
| `status` | `e2e-g5-final-deploy-status-20260725` | `HEALTHY`, `observationComplete=true`, 6/6 VM、6/6 Node |
| `vm list` | `e2e-g5-final-deploy-vm-list-20260725` | 6 台 `RUNNING_HEALTHY`, identity consistent, SSH reachable |
| `node list` | `e2e-g5-final-deploy-node-list-20260725` | 6/6 `Ready`, `unschedulable=false`, `complete=true` |
| `verify` | `e2e-g5-final-deploy-verify-20260725` | `VERIFIED`; CNI、关键 DaemonSet、DNS、Node 全部 healthy |
| `report generate` | `e2e-g5-final-deploy-report-20260725` | `complete=true`, verification status `VERIFIED` |

最终状态摘要：

```text
health=HEALTHY observationComplete=true
expected=6 healthy=6 stopped=0 degraded=0 missing=0 inconsistent=0
apiState=reachable vagrantMachines=6 libvirtDomains=6 kubernetesNodes=6
verify=VERIFIED cniHealthy=true criticalDaemonSetsHealthy=true dnsHealthy=true
```

## 审计和故障证据

- `/var/log/upmctl/runtime.jsonl` 对每个请求均记录 `start` 与 `complete`，Apply 完成
  事件为 `exitCode=0`；一次错误的 Operation 查询也被记录为 `UPMCTL_USAGE`，没有影响
  目标环境。
- Plan、Approval 工件均为普通文件 `0600`，并按 Plan/Approval digest 绑定到 Operation。
- `cluster.start` 曾因 `k8s-1` 启动后置检查过早失败，Operation 为 `FAILED`、
  `sideEffectState=MAY_HAVE_STARTED`；`cluster.restart` 曾为 `PARTIAL`。两者均未被
  自动重放，均通过新的、可审计的清理 Plan 和部署 Plan 恢复。
- 当前测试环境已恢复为 6/6 VM `RUNNING_HEALTHY`、6/6 Node Ready；后续排查应优先
  查看 Operation journal 的 step receipt 和 runtime JSONL，而不是只看 Apply 进程退出码。

## 结论

本次 `cluster.deploy` 的真实变更闭环通过，证明候选制品可以在该测试环境中从清理态
重新创建 Vagrant/libvirt/Kubespray 集群并完成健康验收。这里保留的是当时部署窗口的
历史结论；随后 `cluster.start`/`cluster.restart` 的启动后置检查时序已修复，并在
[2026-07-26 收敛验收记录](test-run-192.168.21.95-20260726-cluster-restart-convergence.md)
中完成真实 `cluster.restart` 闭环验证。节点增减、Addon、MCP 以及正式发布门禁仍按
各自测试范围单独判定。
