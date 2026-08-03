# upmctl M1 真实环境只读验收记录（2026-07-24）

状态：`PASS — 当前工作区只读验收`

本记录对应当前工作区代码和新构建的 Linux amd64 制品，不代表已经发布的
Git tag 或 release。测试主机为 `192.168.21.95`（`mg-95node`），工作区为：

```text
/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm
```

## 制品身份

| 项目 | 值 |
| --- | --- |
| version | `0.1.0-dev` |
| gitCommit | `5b44d80c477bce9c25438c7d884b9c6f61f861be-dirty` |
| platform | `linux/amd64` |
| binary SHA-256 | `fef960f5b8a081c91db32c1abb49002d133c6bbf242d637034120b6217086ae6` |
| 测试二进制 | `/root/upmctl-test/bin/upmctl-linux-amd64` |

## 本地质量门禁

- `make -C upmctl test`：通过；
- `make -C upmctl test-race`：通过；
- `make -C upmctl vet`：通过；
- `make -C upmctl test-cli-audit`：`54 PASS / 0 FAIL`；
- Linux amd64 构建与远端制品摘要一致；
- `git diff --check`、Shell 语法检查和 JSON Schema 解析通过。

## 远端只读验收

### 整体只读串联

执行脚本：

```text
/root/upmctl-test/overall-readonly-integration.sh
```

报告目录：

```text
/root/upmctl-test/reports/integration-20260724-1000
```

结果：`25 PASS / 0 FAIL`。覆盖 version、capabilities、context/config、status、
VM 与 Node 观察、VM/cluster/node Plan、安全拒绝、verify、report、缺失工件和
Operation 错误契约。`verify` 返回 `VerificationResult/VERIFIED`，四类前后快照
均为 `UNCHANGED`：control state、Vagrant、libvirt、Kubernetes。5/5 台 VM 均为
`RUNNING_HEALTHY` 且 SSH 可达，5/5 个 Kubernetes Node 为 `Ready`，CNI、DNS 和
关键 DaemonSet 健康检查均通过且 findings 为空。

### host-safe CLI 全覆盖

执行脚本：

```text
/root/upmctl-test/host-safe-cli-coverage.sh
```

报告目录：

```text
/root/upmctl-test/reports/host-safe-20260724-1000
```

结果：`60 PASS / 0 FAIL / 0 BLOCKED`。覆盖帮助、输出和日志契约、真实状态
观察、NOOP/BLOCKED Plan、缺失 Plan/Approval/Operation、非 TTY 接管/撤销、
非法参数、直接 VM 命令关闭边界、Addon 未实现边界和前后快照保护。

托管控制状态在测试前后保持不变：`.upmctl` 为 `0700`，`state.json` 为
`0600`，`state.json` SHA-256 为
`3d5cba7a5438760bcd05a37657742c87326c94aa3600c66e5db3936302014dcd`。

## 范围判定

本轮已完成真实只读验证的能力包括：环境接管后的上下文/config 校验、VM/Node
观察、Plan/Preflight/Approval/Operation 的安全边界、verify/report、日志和
无副作用保护。代码中已提供的普通 Worker VM lifecycle、固定拓扑 cluster
lifecycle/deploy/destroy 以及尾部 Worker 增减，仍必须在人工 TTY、明确 reason/
challenge 和授权维护窗口中执行破坏性 E2E，不能用本轮 host-safe PASS 代替。

本轮没有执行：Approval grant/revoke 正向流程、Apply、VM 或 cluster 停止/重启/
销毁、Kubernetes 节点实际增减、Addon 变更。Addon 管理和 MCP server 在当前版本
仍明确不可用；直接 `vm start/stop/restart` 也保持关闭，必须走受审批 Plan。

## 故障定位入口

- 整体串联摘要：`integration-20260724-1000/integration-report.md`；
- host-safe 逐命令结果：`host-safe-20260724-1000/results.tsv`；
- 每个命令 stdout/stderr：对应报告目录的 `commands/`；
- JSONL 运行日志：对应报告目录的 `runtime.jsonl`；
- 快照比较：对应报告目录的 `snapshot-comparison.tsv`。

上述报告目录位于测试主机，包含受限权限的运行证据；不得把 kubeconfig、私钥、
密码、Approval reason 或 challenge 复制进 Git。
