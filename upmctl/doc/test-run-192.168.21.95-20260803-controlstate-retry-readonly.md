# upmctl 并发读取修复制品只读回归（2026-08-03）

本次是对 control-state bounded retry 修复制品的远端只读回归，不执行 Plan、Approval、
Apply，也不改写测试集群。它用于确认修复制品可以读取此前的真实 Operation 和当前健康
环境；并发写入期间的真实回归仍需独立维护窗口。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 制品 | `/root/upmctl-test/bin/upmctl-controlstate-retry-20260803-linux-amd64` |
| 制品 SHA-256 | `2bc4ccebc6fb02b76d249be80d9a8cb9e2f5e008c04378ed670b128b92663c0c` |
| 报告目录 | `/root/upmctl-test/reports/controlstate-retry-20260803` |
| 审计日志 | `/var/log/upmctl/runtime.jsonl`（`0600 root:root`） |
| 回归后审计日志 SHA-256 | `d363f17740ce3e306f5007fb91e4fedec8c1c8825e26f98938840d2046520f0b` |

## 结果

| 命令 | 结果 |
| --- | --- |
| `version` / `capabilities` | exit `0` |
| `context discover` | exit `0`；`ACTIVE` |
| `status` | exit `0` |
| `vm list` | exit `0` |
| `node list` | exit `0`；完整 |
| `verify` | exit `0`；`VERIFIED complete=true` |
| `operation get`（真实 `node.add` Operation） | exit `0`；`SUCCEEDED` |
| `operation get`（真实 `node.remove` Operation） | exit `0`；`SUCCEEDED` |
| `report generate` | exit `0`；`complete=true`、verification `VERIFIED` |

测试后 Managed State SHA-256 仍为
`a96bb3f30cf691a57225f5065c1177602ce648fbfa64720bdcabe38ff9a9a232`，没有目标拓扑变化。

## 证据边界

本记录证明修复制品的只读路径、历史 Operation 投影和最终健康报告可用；它没有在真实
Operation journal 正在追加时触发 `operation get`，因此不能单独关闭并发写读回归门禁。
真实写入期间的回归必须继续遵循人类 TTY Approval、fresh Preflight、一次性 Apply 和
受限维护窗口，不能用直接创建控制状态临时文件来替代业务测试。
