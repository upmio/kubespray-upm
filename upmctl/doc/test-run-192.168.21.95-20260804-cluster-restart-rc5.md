# upmctl `cluster.restart` 真实验收记录（2026-08-04，rc5）

本记录保留一次真实 `cluster.restart` 的失败、只读诊断和测试环境运行时修复证据。
它用于发布审计，不能把部分成功的 Apply 解释为成功闭环。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| Apply 制品 | `/root/upmctl-test/bin/upmctl-rc5-test-linux-amd64` |
| CLI 版本 | `0.1.0-rc5-test` |
| 报告目录 | `/root/upmctl-test/reports/release-g5-restart-rc5-20260803` |
| 私有运行时日志 | `/root/upmctl-test/reports/release-g5-restart-rc5-20260803/runtime.jsonl` |

测试 Approval 使用精确 environment ID 的 `upmctl_test` 自动审批入口，仅作为功能性
真实 E2E 证据；它不替代正式发布所需的人类本地 TTY Approval。

## 1. 真实 Apply 结果

| 工件 | 值 |
| --- | --- |
| Plan | `plan-ed594b4d0e50e14e90e169582d9df400d9fc8ba8e246b9cd35acefb0e63254b0` |
| Approval | `approval-b29d87f817952d5e3ffd7ff8c6f95822180411874f7c7f058883399f5a14ddf2` |
| Operation | `operation-f382ad785d537ce745079f1713ba386a17176dc240af3370ba89b287d9973589` |
| 结果 | `PARTIAL / TERMINAL`；`sideEffectState=MAY_HAVE_STARTED` |
| journal | `integrity=VALID`，`entryCount=58`，`lastSequence=58` |
| 最后完成步骤 | `cluster-13-start` |
| terminal reason | `CLUSTER_COMMAND_FAILED` |

7 个 halt 和前 6 个 start 的 Vagrant/libvirt 命令均返回 exit `0`。失败发生在
最后一个启动后的健康后置条件，而非 Vagrant/virsh 命令：

- `CLUSTER_HEALTH_CNI_POD_NOT_READY`（`k8s-7`）；
- `CLUSTER_HEALTH_DAEMONSET_POD_NOT_READY`（`cilium`）；
- `UPMCTL_POSTCONDITION_TIMEOUT`。

upmctl 未自动回滚、重放或猜测性补偿。Apply 后 7 个 libvirt domain 均为 `running`。

## 2. 只读诊断和受控修复

`k8s-7` 的 Cilium Pod `cilium-n7hfm` 处于 `CreateContainerError`。kubelet/containerd
事件显示同名容器 reservation 残留：

```text
failed to reserve container name "cilium-agent_cilium-n7hfm_kube-system_..._2"
```

经只读确认后，在测试节点执行了最小运行时修复：重启 `containerd`，再移除该 Pod 的
残留 cilium-agent 容器记录。修复命令及结果写入受限日志：

```text
/root/upmctl-test/reports/release-g5-restart-rc5-20260803/cilium-remediation-20260804.log
```

该日志 SHA-256：

```text
f72831d53ff8ada947959711f9c0bb0af0f765b5e7ced8a2ac8aa92de27ca0cc
```

修复后 `cilium-n7hfm` 已恢复 `1/1 Running`。随后使用同一 rc5 测试制品执行只读
`verify`，结果为 `VERIFIED`、`complete=true`，且 CNI、关键 DaemonSet、DNS、Nodes
均为 healthy。原始失败后的 verify/report 仍保留在报告目录；它们明确记录了失败状态，
没有被覆盖。

随后启动的 `report generate` 尚未取得终态：测试主机在该进程运行期间停止返回 SSH/HTTP
协议数据，`report-post-remediation.json` 仍为空。没有因此启动第二个 report、Apply 或
任何并发恢复命令；该项必须在主机恢复后重新执行并保存 exit code、JSON 和 SHA-256。

## 3. 发布判定

本次结果只能证明：

1. `cluster.restart` 的固定 VM 工作流、命令回执和 hash-chain journal 可持久化；
2. 后置健康门禁能够真实发现 Cilium/containerd 故障并 fail closed；
3. 修复环境后只读健康验证可以恢复为 `VERIFIED`。

本次不能证明 `cluster.restart` 已成功闭环，因为 Apply 终态是 `PARTIAL`。需要从当前
健康 `ACTIVE` 状态重新生成 fresh Plan，完成新的 Approval、Preflight、真实 Apply、
Operation、verify 和 report，并单独保留成功 Operation 证据。直到该闭环及正式人类
TTY Approval 完成，G5 和整体 release verdict 仍保持 `NOT_RELEASE_READY`。
