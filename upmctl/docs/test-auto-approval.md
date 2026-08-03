# upmctl 测试环境自动 Approval

该能力只用于一次性开发/验证环境，目的是让 CI 或 Codex Skill 在测试 grant 时无需等待人工输入，同时保留可审计证据。它不是生产授权能力，也不是伪造人类 TTY。

## 必须同时满足的门槛

1. 二进制必须用 `-tags upmctl_test` 构建；普通 release binary 固定返回 `UPMCTL_TEST_AUTO_APPROVAL_DISABLED`。
2. 进程环境必须设置 `UPMCTL_TEST_AUTO_APPROVAL=1`。
3. `UPMCTL_TEST_ENVIRONMENT_ID` 必须与当前 Managed Environment 的 `environmentId` 完全相等。
4. 命令必须传入 `--test-auto` 和 `--log-file`；日志父目录为真实目录，日志文件为私有 `0600` 普通文件。
5. Plan 仍必须是未过期、`ACTION_REQUIRED`、当前 workspace 绑定且 fresh Preflight `PASSED` 的可审批 Plan。

示例：

```bash
export UPMCTL_TEST_AUTO_APPROVAL=1
export UPMCTL_TEST_ENVIRONMENT_ID=env-test

upmctl-test approval grant \
  --test-auto \
  --plan-id plan-<64 lowercase hex> \
  --workspace /path/to/test/workspace \
  --output json \
  --request-id ci-approval-20260725-001 \
  --log-file /var/log/upmctl/runtime.jsonl
```

命令不会执行 Vagrant、virsh、kubectl 或 Apply。成功后再由测试任务按正常流程重新执行 Preflight，并在明确的测试授权下调用 Apply。

## 审计证据

至少保存以下内容：

- 命令 JSON 输出中的 `approvalId`、`planId`、`approvalDigest`、`requestId`；
- `.upmctl/approvals/by-plan/<planId>.json` 原子 Approval 工件；
- `--log-file` 中同一 `requestId` 的 `start` 和 `complete/error` 事件；
- 后续 Apply 的 `.upmctl/admissions/<planId>.json`、Operation journal 和前后观察快照。

自动 Approval 工件必须明确显示：

```text
policyVersion = test-auto-approval-v1
approver.source = test-automation
authMethod = non-interactive-test
humanPresence.method = automated-audit
```

这些字段表示测试自动化证据，不表示人类确认或强身份认证。日志只记录最小生命周期字段，不记录 reason、challenge 原文、kubeconfig 或外部命令输出。

## 常见拒绝

| 错误码 | 处理 |
| --- | --- |
| `UPMCTL_TEST_AUTO_APPROVAL_DISABLED` | 换用显式 `upmctl_test` 候选制品；不要给生产 binary 开启旁路。 |
| `UPMCTL_TEST_AUTO_APPROVAL_NOT_AUTHORIZED` | 仅在隔离测试任务中设置 `UPMCTL_TEST_AUTO_APPROVAL=1`。 |
| `UPMCTL_TEST_AUTO_APPROVAL_ENVIRONMENT_MISMATCH` | 读取 `context discover --output json`，把 `UPMCTL_TEST_ENVIRONMENT_ID` 改为精确值。 |
| `UPMCTL_TEST_AUTO_APPROVAL_LOG_REQUIRED` | 添加 `--log-file` 并检查父目录及 `0600` 权限。 |
| `UPMCTL_PREFLIGHT_BLOCKED` | 按 blocker 修复只读基线或重新生成 Plan；不要手工创建 Approval。 |

测试候选制品不得覆盖 `/usr/local/bin/upmctl`，不得用于生产 workspace；测试完成后保留日志和工件供审计，按测试环境清理策略处理临时候选制品。
