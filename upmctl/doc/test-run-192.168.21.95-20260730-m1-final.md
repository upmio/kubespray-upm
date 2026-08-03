# upmctl M1 真实环境最终验收记录（2026-07-30）

本记录覆盖测试主机 `192.168.21.95` 在清理后的真实
`cluster.deploy` 闭环，以及部署完成后的只读验收。所有会改变环境的动作均由
`upmctl` 的 Plan → Approval → fresh Preflight → Apply → Operation 流程执行；
没有直接使用 Vagrant、virsh、kubectl 或 Ansible 进行修复。只读 Kubernetes 事件
检查仅用于解释第一次健康检查的镜像拉取收敛窗口。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` (`mg-95node`) |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 被测制品 | `/root/upmctl-test/bin/upmctl-m1-static-mirror-20260730` |
| 制品 SHA-256 | `bdca4d71d68655a76265aecff3dcf8deb17940852df472f43d0f557d0e801991` |
| CLI 版本 | `0.1.0-m1-static-mirror-20260730` |
| 审计日志 | `/var/log/upmctl/runtime.jsonl`（`0600 root:root`） |
| Managed State | `ACTIVE`；摘要 `sha256:408ca881369bdd1615a55ddef4d9cd8cf50ce800236e3d761496bf8af95fd403` |

## 1. 清理与部署控制链

测试从此前失败/部分 Operation 的恢复态开始。旧 Operation 没有被重放；清理使用
新的 `cluster.destroy` Plan/Approval/Operation，完成后重新生成部署 Plan。当前部署
工件如下：

| 阶段 | 工件/请求 | 结果 |
| --- | --- | --- |
| 清理 | `cluster.destroy`，历史 Operation `operation-d75c73…` | `SUCCEEDED`；清理后重新观察为空环境 |
| Plan | `plan-5cefeb6e6e82267b701645e85896eec9ce6329da4d7fd8854e0c66a7105cd6ad` | `ACTION_REQUIRED`，R3 |
| Approval | `approval-0465159738f14a62604c3f965a259cf05d6962b34d0781f396e685ea9bc41aba` | `APPROVED`（隔离测试制品的 `test-auto` 例外） |
| Plan digest | `sha256:1a08430c9ff63f1f29d9db6fc8bbddf262da9bda8fd6abef136d232fbc468ff5` | fresh Preflight `PASSED/READY/OPEN` |
| Apply request | `continuation-clean-rebuild-deploy-apply-20260730` | CLI exit `0` |
| Operation | `operation-a15895102dd234abf407cf9fd03c8dffdc61fdd098352a80691d188d761a8aac` | `SUCCEEDED / TERMINAL` |

Operation journal 的完整性为 `VALID`，共 7 条记录，链头摘要为
`sha256:2a216a059a31d7c3ab2ccb28ca26b937e8ab9cea8adc19b9b50760b5b0aeefdd`。
`CLUSTER_PROVISION` 命令回执为 exit code `0`，stdout `383739` bytes、stderr
`406` bytes，均未截断；最终 Operation 的 `sideEffectState=STARTED`，没有自动
回滚、重放或补偿。

Operation 工件摘要：

```text
operation.json       68ac9470e52dd74204f7bdb0174ba2eec13fcc0c40e107601010f6dbdb561362
journal/00000001.json ef06b00ea8ab1ad6e37188def74afdf7fa5102eaec49661303cad49c51749100
journal/00000007.json 9bec58585b91ee18baa81135176fb9ea5db327f50877354b2455ea5be9c6ae6c
```

## 2. 只读验收结果

| 命令 | requestId | 结果 |
| --- | --- | --- |
| `context discover` | `m1-final-context-20260730` | `MANAGED_VALID`，kubeconfig/config/state 路径完整 |
| `status` | `m1-final-status-20260730` | `HEALTHY`，7/7 VM、7/7 Kubernetes Node，API reachable |
| `vm list` | `m1-final-vm-list-20260730` | 7/7 `RUNNING_HEALTHY`，Vagrant/libvirt/Kubernetes identity consistent，SSH reachable |
| `node list` | `m1-final-node-list-20260730` | `complete=true`，7/7 Ready，全部 `unschedulable=false` |
| `verify`（首次） | `m1-final-verify-20260730` | `BLOCKED`（exit `3`）：CNI/镜像仍在启动收敛 |
| `verify`（只读重试） | `m1-final-verify-retry1-20260730` | 仍为 `BLOCKED`（exit `3`）；未执行修复 |
| `verify`（最终） | `m1-final-verify-retry2-20260730` | `VERIFIED`，CNI/DaemonSet/DNS/Node 全部 healthy，findings 为空 |
| `report generate` | `m1-final-report-20260730` | `complete=true`，verification `VERIFIED`，findings 为空 |

首次 `verify` 发现的具体现象是部分 `cilium-envoy` 和 `dns-autoscaler` Pod 仍在
拉取镜像；只读事件显示之后拉取完成并启动，最终 `verify` 在不改变环境的情况下
通过。这是部署后的异步镜像收敛窗口，不应把第一次 exit `3` 覆盖成成功，也不应
直接删除/重建 Pod。运维流程应以最终 `verify` 和 `report generate` 作为交付健康门禁。

最终健康摘要：

```text
status=HEALTHY observationComplete=true
expected=7 healthy=7 stopped=0 degraded=0 missing=0 inconsistent=0
apiState=reachable vagrantMachines=7 libvirtDomains=7 kubernetesNodes=7
verify=VERIFIED complete=true cniHealthy=true criticalDaemonSetsHealthy=true dnsHealthy=true nodesHealthy=true
```

## 3. 审计与权限

- `/var/log/upmctl/runtime.jsonl`、`.upmctl/state.json`、Operation 工件均为
  `0600 root:root`。
- 审计日志包含 Apply、首次/重试 verify、最终 verify 和 report 的 start/complete
  事件，requestId 可逐条关联；Apply complete exit code 为 `0`，首次 verify 的
  exit code 为 `3`，最终 verify/report 的 exit code 均为 `0`。
- 本次远端 `runtime.jsonl` SHA-256：
  `c0c2144ef48a9769fa5536c7bffb642a74cbdbd70a75421b73376983af535c19`。
- Plan、Approval、Claim、Operation 和 journal 保留在 workspace 的
  `.upmctl/` 下，不能通过重建工件来“修复”失败证据。

## 4. 发布门禁结论

本次运行将 `G5-001`（固定拓扑 `cluster.deploy`）标记为
`VERIFIED_REAL_E2E`：真实清理、部署、Operation journal、7 台 VM/Node 身份、最终
`verify` 和 `report` 均有证据。它不替代以下独立案例：

- 普通 Worker `vm.start/stop/restart` 的完整真实维护窗口；
- `cluster.destroy/start/stop/restart` 的每个独立动作（历史运行中存在成功和
  `PARTIAL`，需按动作保留结论）；
- `node.add/remove` 的完整增减闭环；
- Addon、MCP、任意参数透传和通用 VM create/destroy（当前明确不支持）。

因此本次整体 release gate 仍为 `NOT_RELEASE_READY`，但原因是其他独立组尚未全部
完成真实 E2E，而不是本次 `cluster.deploy` 或最终健康验收失败。
