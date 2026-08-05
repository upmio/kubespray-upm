# upmctl rc5 发布前跟进验证（2026-08-05）

本记录补充 `cluster.restart` 失败后的只读恢复证据，以及新候选制品的非 TTY
CLI 安全覆盖。它不是正式发布验收，也不把测试自动审批或只读覆盖扩大为人类
TTY 变更证据。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 测试候选（upmctl_test） | `/root/upmctl-test/bin/upmctl-rc5-postcondition-20260805-test-linux-amd64` |
| 测试候选 SHA-256 | `3b644420411f1fb5059b0285efff5dfa059c236860cc8e4dae5c81751885e0a7` |
| 测试候选版本 | `0.1.0-rc5-postcondition-20260805` |

## 1. 失败 Operation 的恢复后只读证据

此前 `cluster.restart` 的 Operation 仍为 `PARTIAL / MAY_HAVE_STARTED`，没有重放或
自动回滚。按审计日志完成最小运行时修复后，重新运行只读验证和报告：

| 工件 | 结果 | SHA-256 |
| --- | --- | --- |
| `verify-after-coredns-recovery.json` | `VERIFIED`，`complete=true` | `c6981cd9a0107ce371653ce5e1f7eae84551b3833f72adc81ff712683be1cd7d` |
| `report-after-coredns-recovery.json` | `complete=true`，集群健康证据完整 | `f717147561b9792f3ad6a6c6bcfe1385ad9fcb218dc68d61b8f8583d44cfaf96` |

原始文件受限保存在：

```text
/root/upmctl-test/reports/release-g5-restart-rc5-rerun-20260804/commands/
```

该结果证明修复后的当前环境恢复为健康 `ACTIVE`，但不改变原 Operation 的终态；
因此 G5 仍不是成功的 `cluster.restart` 闭环。

## 2. 非 TTY host-safe CLI 覆盖

使用无 PTY 的 SSH 会话运行 `host-safe-cli-coverage.sh`，明确传入 workspace 和唯一
报告目录。套件只执行只读、NOOP、BLOCKED、缺失资源、参数错误和未实现入口，并比较
控制状态、Vagrant、libvirt、Kubernetes 前后快照。

```text
报告目录：/root/upmctl-test/reports/host-safe-rc5-postcondition-20260805-nontty
结果：PASS=60 FAIL=0 BLOCKED=0，exit=0
results.tsv SHA-256：6dca7174a63af3614e1a7a18069807308c1885e26bd7c8456e1a9a2ce2d808b7
runtime.jsonl SHA-256：7a2cd9f576f23a209931bed0be32b9264b96d36fe241a47e840295a109583e44
```

前后四类快照无差异。该套件仍明确保留人工 adopt、人工 Approval、有效 Apply 和
破坏性生命周期 E2E 为未覆盖检查点。

## 3. 发布结论

本跟进没有改变 `upmctl/doc/release-test-catalog.yaml` 的发布判定：

```text
verdict=NOT_RELEASE_READY
G4=PENDING_AUTHORIZED_E2E
G5=PARTIAL_REAL_E2E
```

正式首发仍需要：干净提交和正式版本/tag、正式三平台制品及校验和、普通 Worker
生命周期的人类 TTY 证据，以及成功的固定拓扑 `cluster.restart` 真实闭环。测试候选
的 `--test-auto` Approval 不得替代这些发布条件。
