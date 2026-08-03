# upmctl M1 真实环境验收：VM stop/start/restart（隔离测试 Approval，2026-08-03）

本记录覆盖测试主机 `192.168.21.95` 上普通 Worker VM 生命周期的真实执行：

- `k8s-3`: `vm.stop` → `vm.start`，验证停止后置条件和从停止状态恢复；
- `k8s-4`: `vm.restart`，验证完整 `cordon → drain → halt → up → health/new boot ID → uncordon`。

Apply 均经过 `Plan → fresh Preflight → Approval → fresh Preflight → Apply → Operation → verify/report`。
Approval 使用带 `upmctl_test` 编译标签、精确环境 ID 和私有 runtime 日志的
`--test-auto` 入口，因此这份记录是功能性真实 E2E 证据，不是人类 TTY Approval 的发布证据。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 被测制品 | `/root/upmctl-test/bin/upmctl-m1-cilium-scale-fix-20260803-linux-amd64-test` |
| 制品 SHA-256 | `737eef4960405e81863513aafc0ecd750a1af12b19548cb24e5a5198d7fbd666` |
| CLI 版本 | `0.1.0-m1-cilium-scale-fix-20260803` |
| 报告目录 | `/root/upmctl-test/reports/continue-g4-20260803` |
| 私有审计日志 | `/root/upmctl-test/reports/continue-g4-20260803/g4-runtime.jsonl`（`0600`） |
| 私有审计日志 SHA-256 | `bc35436a7f9423a1e94f9824d31e29490bbc3beca5be6ffac26203ad01fcac32` |

runtime JSONL 只记录命令生命周期、request ID 和退出码；Plan、Approval、Claim、Operation
journal 和 verify/report JSON 保留在上述受限报告目录及 workspace `.upmctl` 中。

## 1. `vm.stop k8s-3`

| 工件 | 值 |
| --- | --- |
| Plan | `plan-f50c053128e39737622a5330ce2dcab474c7a8f55703576b4bb130e5f83dad9a` |
| Approval | `approval-9c456365c70998a2ca82daa5f640afedcfd085dd9c5de7ea1bc27984036b3394`（`test-auto-approval-v1`） |
| Operation | `operation-ea3edf4fc2d72838ceedbdf9081e23413aefd379c6063f0c6c026e0b8902ee6e` |
| 结果 | `SUCCEEDED / TERMINAL`；journal `15` 条；`integrity=VALID` |

固定步骤均有 `STEP_RUNNING`、命令回执、fresh postcondition 和 `STEP_COMPLETED`：

1. `NODE_CORDON`：Node 变为 `unschedulable=true`；
2. `NODE_DRAIN`：命令 exit `0`，`workloadsDrained=true`；
3. `VM_STOP_GRACEFUL`：Vagrant `poweroff`、libvirt `shut off`、SSH 不可达；
4. 最终观察保留原 VM UUID、Node UID/IP，并保留 cordon。

原始停止后 verify/report 报告 `complete=false`，原因是停止节点上的
`kube-system/nginx-proxy-k8s-3` 不再处于健康 phase；这是目标停止状态的预期集群级发现，
不是 Operation 失败。

## 2. `vm.start k8s-3`

| 工件 | 值 |
| --- | --- |
| Plan | `plan-399147465aeaba831ed66a99fc2e78da0e2b10d7eef612246817ed8edd94489d` |
| Approval | `approval-bf19754e4cbb514f3287073bb9e0a2944c4aecd23d9eef83252a65a1d1d7bd60`（`test-auto-approval-v1`） |
| Operation | `operation-01a3e682e13a7197826de27b454afa3a071f7c94bf08bb8b682cf00b6e070c7f` |
| 结果 | `SUCCEEDED / TERMINAL`；journal `6` 条；`integrity=VALID` |

start 使用固定 `vagrant up k8s-3 --provider=libvirt --no-provision`，后置条件证明 VM、SSH、
Node Ready、CNI 和关键 DaemonSet 健康；同一 VM/Node 身份保持不变。`verify` 返回
`VERIFIED / complete=true`。

安全边界按设计保留：`vm.start` 不隐式执行 `kubectl uncordon`，所以 `k8s-3` 仍保持
`unschedulable=true`，供维护人员决定何时重新调度。

## 3. `vm.restart k8s-4`

| 工件 | 值 |
| --- | --- |
| Plan | `plan-4220f44b94a7cdd3588be2349568a701e8ab109c34d5d72e8717483bf890e94d` |
| Approval | `approval-bf5df5c58cac81644d0368c0e3a5452efdc1f49bb52de4e5a143ed3578499744`（`test-auto-approval-v1`） |
| Operation | `operation-2fc7dc4f7798a9e45ab8cb285249d33c5a7e3a5b8c21d98dd464261193187747` |
| 结果 | `SUCCEEDED / TERMINAL`；journal `23` 条；`integrity=VALID` |

关键身份和调度证据：

```text
libvirt UUID:       a99801c8-4df3-4b14-a9fd-e7ab77752520（前后相同）
Kubernetes Node UID: f52761b2-b457-404d-ac36-d7eb63378d4e（前后相同）
InternalIP:         192.168.25.54（前后相同）
boot ID:            72e3f4da-3b43-444d-9a48-b4e79d39d1d2
                     -> 547411ed-b858-4a7b-91f5-19fdcc3b3933（发生变化）
最终调度状态:       unschedulable=false
```

五个步骤均落盘并通过后置观察：`lifecycle-cordon`、`lifecycle-drain`、
`lifecycle-stop`、`lifecycle-start`、`lifecycle-uncordon`。最终 `verify` 为
`VERIFIED / complete=true`，CNI、关键 DaemonSet、DNS 和所有节点健康。

## 4. 测试后现场

`report-after-restart-20260803.json` 显示 7/7 VM `RUNNING_HEALTHY`、7/7 Node Ready、
CNI/DNS/关键 DaemonSet 健康；只有 `k8s-3` 按 start 的安全语义保留 cordon，其余节点
均 `unschedulable=false`。没有重复 Apply、自动补偿、直接 virsh/kubectl 修复或手工编辑
`.upmctl` 工件。

## 5. 发布门禁边界

- 这份记录证明 M1 VM stop/start/restart 在授权测试环境中的真实执行和 Operation 完整性；
- `--test-auto` 的 `approver.source=test-automation`、`humanPresence.method=automated-audit`
  不能替代人类控制 TTY，因此 G4 仍不能仅凭本记录标记为 `VERIFIED_REAL_E2E`；
- G5 cluster lifecycle 和其它独立发布门禁不受本记录覆盖，整体 release verdict 仍需按
  `release-test-catalog.yaml` 评估。
