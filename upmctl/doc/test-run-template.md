# upmctl 发布前测试执行记录模板

复制此文件为 `test-run-<host>-<UTC-date>.md`，每次执行使用新的 run ID。只记录
脱敏摘要；原始命令输出和日志保留在测试主机受限目录。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| runId | `填写唯一值` |
| executedAtUTC | `YYYY-MM-DDThh:mm:ssZ` |
| host | `192.168.21.95` |
| workspace | `填写绝对路径` |
| binary | `填写绝对路径` |
| version / commit / sha256 | `填写` |
| operator | `填写；不得记录密码` |
| maintenanceWindow | `yes/no` |
| sourceBranchOrTag | `填写` |

## Linux amd64 发布 archive 绑定

以下 8 行是 release-gate evaluator 读取的机器可验证证据。值不得填写解包后的
`upmctl` 二进制摘要；两个 `Sha256` 都必须来自同一批候选制品顶层
`SHA256SUMS`，并分别对应完整的 upmctl archive 和 bootstrap companion archive。

```text
upmctlLinuxAmd64Archive: upmctl_<version>_linux_amd64.tar.gz
upmctlLinuxAmd64Version: <version>
upmctlLinuxAmd64Sha256: <64 lowercase hex>
upmctlLinuxAmd64Commit: <40 lowercase hex>
bootstrapLinuxAmd64Archive: kubespray-upm-bootstrap_<version>_linux_amd64.tar.gz
bootstrapLinuxAmd64Version: <version>
bootstrapLinuxAmd64Sha256: <64 lowercase hex>
bootstrapLinuxAmd64Commit: <40 lowercase hex>
```

evaluator 同时要求 catalog、上述标记、顶层 `SHA256SUMS` 和两个 archive 的实际
字节摘要完全一致；只复制 digest 字符串、只记录解包二进制或缺少任一 archive
都不能通过完整门禁。

## 分组结果

| 组 | 案例范围 | 状态 | 证据目录/摘要 | 备注 |
| --- | --- | --- | --- | --- |
| G0 | CLI contract | PASS/BLOCKED/FAIL | `填写` | |
| G1 | Context/config/adopt | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G2 | Observation | PASS/BLOCKED/FAIL | `填写` | |
| G3 | Plan/admission/operation | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G4 | VM lifecycle | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G5 | Cluster lifecycle | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G6 | Node scale | PASS/BLOCKED/FAIL/PENDING | `填写` | |
| G7 | Verify/report/delivery | PASS/BLOCKED/FAIL | `填写` | |
| G8 | Fail-closed boundary | PASS/BLOCKED/FAIL | `填写` | |

## 变更案例专用证据

对每个 `destructive: true` 案例分别填写：

- Plan ID、Plan digest、Approval ID/digest、Claim ID、Operation ID；
- 人类控制 TTY 的确认时间和脱敏 challenge digest（不记录 challenge 原文）；
- fresh Preflight 的 `applyDecision` 和退出码；
- Operation journal 的完整性、步骤顺序、每个命令 receipt 和 postcondition；
- VM 的 Vagrant machine、libvirt UUID、domain state；
- Kubernetes Node UID、InternalIP、bootID、Ready/cordon 状态；
- `verify`、`report generate` 结果；
- 失败、PARTIAL 或 INTERRUPTED 时的处置和恢复证据。

## 快照与安全门禁

| 项目 | before | after | 结果 |
| --- | --- | --- | --- |
| `.upmctl` 摘要 | `填写` | `填写` | identical/expected change |
| Vagrant machine 状态 | `填写` | `填写` | identical/expected change |
| libvirt domain/UUID | `填写` | `填写` | identical/expected change |
| Kubernetes Node UID/Ready | `填写` | `填写` | identical/expected change |
| runtime JSONL | `填写` | `填写` | requestId/exitCode 完整 |
| secrets scan | `填写` | — | no secrets |

## 最终判定

- [ ] 所有 L0/L1 必须项通过；
- [ ] 每一个声称支持的变更组都有匹配范围的真实证据；
- [ ] 未执行项已标记 `PENDING_AUTHORIZED_E2E`，不被计为 PASS；
- [ ] `REFUSAL_ONLY`/`NOT_SUPPORTED` 仍保持稳定拒绝；
- [ ] 没有未解释的快照变化；
- [ ] 原始证据路径和 SHA-256 已记录；
- [ ] 发布负责人已审核并签字。

最终状态：`PASS / BLOCKED / FAIL / NOT_RELEASE_READY`
