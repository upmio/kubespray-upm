# upmctl M1 恢复清理与重新部署真实验收记录（2026-07-29）

本记录覆盖 `cluster.start` 进入 `PARTIAL` 后的可审计恢复：先使用新的
`cluster.destroy` Plan 清理，再使用新的 `cluster.deploy` Plan 从空环境重建，最后
按顺序执行只读验收。所有环境变更均由 `upmctl` 的
`Plan → Approval → fresh Preflight → Apply → Operation` 流程完成；没有直接使用
Vagrant、virsh、kubectl 或 Ansible 修复目标环境。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` (`mg-95node`) |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 被测制品 | `/root/upmctl-test/bin/upmctl-m1-static-mirror-20260730` |
| CLI 版本 | `0.1.0-m1-static-mirror-20260730` |
| 制品 SHA-256 | `bdca4d71d68655a76265aecff3dcf8deb17940852df472f43d0f557d0e801991` |
| 审计日志 | `/var/log/upmctl/runtime.jsonl`（`0600 root:root`） |
| 本次记录时 `state.json` SHA-256 | `ebf1d979fe55b8c3d8bbc80ad8082472e326d184a089a3fcdecb632d88deaf69` |
| 本次记录时 `runtime.jsonl` SHA-256 | `2a3565ac647dc7b6ad48e7759f68e3e979bfc26e53502889a5c412be07294b5d` |

## 1. 上下文：启动部分失败

前一轮 `cluster.start` 没有被重放或自动补偿：

| 字段 | 值 |
| --- | --- |
| Plan | `plan-dc9274c25b34bb45cad78ad9e532443baa2367c1996fd156996c39ee1ef78f63` |
| Approval | `approval-ac447d4aa1fa1168eb3e87c79387e172190a4f74d7cb02baf94554c7fbe5848c` |
| Operation | `operation-d0d62fc690873906dc87d478415d6b7b7c50b6f02a33b345fd175006dfe05e58` |
| 终态 | `PARTIAL / TERMINAL`，`sideEffectState=MAY_HAVE_STARTED` |
| 原因 | `CLUSTER_COMMAND_FAILED`；journal 30 条，`lastCompletedStep=cluster-06-start` |
| 只读发现 | 静态 Pod 出现 containerd container-name reservation 错误，`verify` 为 `BLOCKED` |

随后只读 `status`/`vm list`/`node list` 确认 VM 已运行但集群健康未通过。没有通过
kubectl、containerd 或底层虚拟化命令修复，而是进入新的销毁/重建闭环。

## 2. `cluster.destroy` 恢复清理

执行顺序为 `plan cluster destroy → approval grant --test-auto → fresh preflight → apply`：

| 阶段 | requestId / 工件 | 结果 |
| --- | --- | --- |
| Plan | `m1-g5-recovery-destroy-plan-20260729` / `plan-31cd4a15efa8a6a629cc135d99900553736bbc45687edbdf92609ed488eb4a8f` | `ACTION_REQUIRED`, R3；digest `sha256:cb96e8385c4da6353eb9d47974a38edf514c380a939c276d84e2ab408ead47f2` |
| 测试 Approval | `m1-g5-recovery-destroy-auto-grant-20260729` / `approval-a79314a9af1cf852a8633018c45c083e097efa6148093848e160589536ccaa13` | `APPROVED`，`test-auto-approval-v1` |
| fresh Preflight | `m1-g5-recovery-destroy-preflight-20260729` | `PASSED / READY / OPEN` |
| Apply | `m1-g5-recovery-destroy-apply-20260729` | CLI exit `0` |
| Operation | `operation-848542e9a26036473d45fddfed5ca10750b6b19b05f4b34d57c1b2de6fb9b080` | `SUCCEEDED / TERMINAL`，`ENVIRONMENT_WORKFLOW_SUCCEEDED` |

Destroy Operation 的 journal `VALID`、7 条，链头为
`sha256:0c76c9250e538d1aa495f15c866ea3633ca80b9213bfedacb558fab36701dafb`；
`CLUSTER_DESTROY` 命令 exit code 为 `0`，stdout 973 bytes、stderr 406 bytes，均未截断。
清理后只读 `status` 观察到 `vagrantMachines=0`、`libvirtDomains=0`、Kubernetes API
不可用，7 个期望节点均为 `not_created/unknown`，确认进入空环境。

此前的成功 `cluster.stop` 也保留为独立证据：Operation
`operation-3a81c3939916017403eca26617fbbaa2452c52581b1e95b6470489f04919f33c` 为
`SUCCEEDED / TERMINAL`，Plan 为
`plan-7494d056a0b143326bc8076ce08bc5798735e3b73ba1e7a9a9b65d76d4bf2c7a`，7 个 halt
步骤均 exit `0`。这两个动作不覆盖前述 `cluster.start` 的 `PARTIAL` 结论。

## 3. 从空环境重新 `cluster.deploy`

执行顺序为 `plan cluster deploy → approval grant --test-auto → fresh preflight → apply`：

| 阶段 | requestId / 工件 | 结果 |
| --- | --- | --- |
| Plan | `m1-g5-clean-deploy-plan-20260729` / `plan-bbc131aad732bc4f107a3129bd1dcb4b8e2a7986f59cfcbb1238f82230d22756` | `ACTION_REQUIRED`, R3；digest `sha256:eb1fff1786d40db026daee27464c64eb05d3318e08b33a33a5319ab82a72d1be` |
| 测试 Approval | `m1-g5-clean-deploy-auto-grant-20260729` / `approval-67abd6c1afed25ded3d4195208723527527fdbc6dea00f61931008a77e1800d7` | `APPROVED`，`test-auto-approval-v1` |
| fresh Preflight | `m1-g5-clean-deploy-preflight-20260729` | `PASSED / READY / OPEN`，`powerState=EMPTY` |
| Apply | `m1-g5-clean-deploy-apply-20260729` | CLI exit `0`；固定 Vagrant/Kubespray provision |
| Operation | `operation-53415209784536c43912cde3dbf27f0bdfa5c86cbcfd6b13581fb4c5714874f7` | `SUCCEEDED / TERMINAL`，`ENVIRONMENT_WORKFLOW_SUCCEEDED` |

Deploy Operation 的 journal `VALID`、7 条，链头为
`sha256:c84ab97620c98314fb4d246d3ebc3d819ef855574054164287cb27f99cbc4241`；
`CLUSTER_PROVISION` 命令 exit code 为 `0`，stdout 384097 bytes、stderr 406 bytes，均未截断。
终态为 `sideEffectState=STARTED`，没有自动 rollback、重放或补偿。

## 4. 最终顺序只读验收

部署 Apply 返回后，第一批并行观察短暂看到 Vagrant 探测不可用和
`metrics-server` 尚未健康；该中间结果没有被改写，也没有执行修复。确认 Vagrant/Ansible
进程已退出后，按顺序重新执行以下命令，采用这批一致结果作为最终门禁：

| 命令 | requestId | 结果 |
| --- | --- | --- |
| `status` | `m1-g5-clean-seq-status-20260729` | `HEALTHY`，`observationComplete=true`；7/7 VM healthy，API reachable |
| `vm list` | `m1-g5-clean-seq-vm-20260729` | 7/7 `RUNNING_HEALTHY`，Vagrant/libvirt/Kubernetes identity consistent，SSH reachable |
| `node list` | `m1-g5-clean-seq-node-20260729` | `complete=true`，7/7 Ready，全部 `unschedulable=false` |
| `verify` | `m1-g5-clean-seq-verify-20260729` | `VERIFIED`，`cniHealthy=true`、关键 DaemonSet/DNS/Node 全部 healthy，findings 为空 |
| `report generate` | `m1-g5-clean-seq-report-20260729` | `complete=true`，verification `VERIFIED`，findings 为空 |

最终摘要：

```text
health=HEALTHY observationComplete=true
expected=7 healthy=7 stopped=0 degraded=0 missing=0 inconsistent=0
apiState=reachable vagrantMachines=7 libvirtDomains=7 kubernetesNodes=7
verify=VERIFIED complete=true cniHealthy=true criticalDaemonSetsHealthy=true dnsHealthy=true nodesHealthy=true
```

## 5. 审计与结论

- 所有自动 Approval 仅由带 `upmctl_test` 标签的隔离候选制品执行，并设置精确的
  `UPMCTL_TEST_AUTO_APPROVAL=1`、`UPMCTL_TEST_ENVIRONMENT_ID=env-mg-95node` 和私有
  `--log-file`；生产/普通构建仍要求人类 TTY Approval。
- `.upmctl/state.json` 与 `/var/log/upmctl/runtime.jsonl` 均为 `0600 root:root`；Plan、
  Approval、Claim、Operation 和 journal 保留在 workspace 的 `.upmctl/` 下。
- 本次证明了恢复态下 `cluster.destroy` 和从空环境 `cluster.deploy` 的真实闭环，以及
  最终 7 VM/7 Node 健康验收。它不覆盖 Addon、MCP、通用 VM create/destroy、node
  add/remove，也不能覆盖 `cluster.start` 已记录的 `PARTIAL` 结论。
- 当前环境保持 ACTIVE、7/7 健康，便于继续执行后续独立案例；不得直接删除
  `.upmctl` 或使用底层命令伪造初始状态。
