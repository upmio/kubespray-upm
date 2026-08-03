# upmctl 测试环境自动 Approval 真实验证记录（2026-07-25）

本记录只覆盖测试候选制品的自动 Approval 正向路径和只读 Preflight，不把未执行的
`Apply` 或节点扩容计为真实 E2E 通过。自动授权是隔离测试例外，不代表人类 Approval。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` (`mg-95node`) |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| environmentId | `env-mg-95node` |
| 普通候选制品 | `/root/upmctl-test/bin/upmctl-candidate-20260725-fix3` |
| 普通候选 SHA-256 | `033e6858111b42d76b9142c44eb169dfa6813ebf762bbecc09765ced156e98b4` |
| 测试自动授权制品 | `/root/upmctl-test/bin/upmctl-testauto-20260725-linux-amd64` |
| 测试制品 SHA-256 | `2affb6a402c98e03c6e1e89323d828d1786efc7360b8030ab52f838ec6015e0e` |
| 运行日志 | `/var/log/upmctl/runtime.jsonl` |

## 执行结果

### 1. 环境基线

`context discover` 返回 `ACTIVE/MANAGED_VALID`。执行自动授权前后，`status` 均为：

```text
health=HEALTHY observationComplete=true expected=5 healthy=5 stopped=0 inconsistent=0 findings=[]
```

没有执行 Vagrant、libvirt、Kubernetes 变更；既有 `PARTIAL` Operation 未被重放。

### 2. Plan

对普通 Worker `k8s-6` 创建 `node.add` Plan。Plan 阶段只读取当前拓扑并发布不可变
工件：

| 字段 | 值 |
| --- | --- |
| Plan | `plan-0123518f1e5a7649ef3a663d40f619025820cf263dd0e6a4403248714b35a7ac` |
| Plan digest | `sha256:429641d5fcf748ad393ab410299f789b0cc62b4bfa15cdf95d8c908c5e727aed` |
| action / target | `node.add` / `k8s-6` |
| disposition / risk | `ACTION_REQUIRED` / `R2` |
| requestId | `continue-auto-grant-node-add-20260725` |

作为对照，同一环境对 `vm.stop k8s-3` 的 Plan 因真实 disruption blocker（包含
`EMPTYDIR`、`HOSTPATH`、静态 Pod 和调度容量证据）返回 `BLOCKED`，没有进入 Approval。

### 3. 测试自动 Approval

使用 `-tags upmctl_test` 候选制品、`UPMCTL_TEST_AUTO_APPROVAL=1`、精确的
`UPMCTL_TEST_ENVIRONMENT_ID=env-mg-95node`、`--test-auto` 和私有日志文件执行：

| 字段 | 值 |
| --- | --- |
| Approval | `approval-83d62e187b4836a50451cbc364003d76889fcf55a870e116f79bccc25a5a6b5a` |
| Approval digest | `sha256:83d62e187b4836a50451cbc364003d76889fcf55a870e116f79bccc25a5a6b5a` |
| decision / scope | `APPROVED` / `node.add:k8s-6` |
| policyVersion | `test-auto-approval-v1` |
| approver source / auth | `test-automation` / `non-interactive-test` |
| humanPresence | `automated-audit`（不是人类确认） |
| requestId | `continue-auto-grant-node-add-20260725` |

远端工件和权限：

```text
.upmctl/plans/<planId>.json                 regular file 0600
.upmctl/approvals/by-plan/<planId>.json     regular file 0600
```

`runtime.jsonl` 中同一 requestId 记录了 `plan node add` 和 `approval grant test-auto`
各自的 `start`、`complete`，两条完成事件 `exitCode=0`、`errorCode=null`。

### 4. 新鲜 Preflight

同一 Plan 的后续只读 Preflight 返回：

```text
preflightStatus=PASSED
applyDecision=READY
executionAvailable=true
approvalStatus=APPROVED
admissionStatus=OPEN
blockers=[]
```

config、Managed State、observed state、inventory、拓扑、电源状态、执行器能力和并发
控制检查全部为 `PASS`。

## 边界和后续动作

- 本次没有执行 `apply`，因此没有创建 VM、运行 Kubespray、变更 Node 或产生 Operation。
- `node.add` 的真实变更验证仍需独立维护窗口；必须保存 Apply 前后快照、Operation
  journal、Node/VM 身份和 `verify/report` 证据。
- 普通 release binary 不支持 `--test-auto`；生产环境不得设置测试授权变量。
- 当前 release gate 仍保持 `NOT_RELEASE_READY`，G4/G6 不能用本记录替代真实变更 E2E，
  G5 仍为既有 `PARTIAL` 结果。
