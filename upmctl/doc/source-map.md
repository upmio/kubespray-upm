# 测试资产来源映射

`release-test-catalog.yaml` 是案例 ID、状态和发布判定的唯一来源；下面的文件只提供
实现细节、执行脚本或历史证据，不得覆盖目录中的当前状态。

| 目录组 | 详细规范/实现来源 | 可执行验证 | 说明 |
| --- | --- | --- | --- |
| G0 | `../specs/v1/cli-contract.md`、`../docs/security-negative-test-plan.md` | `../scripts/tests/audit-cli-contract.sh` | 离线输出、错误、参数和日志契约 |
| G1 | `../specs/v1/architecture.md`、`../docs/admin-operations-test-cases.md` 的 ENV 组 | `../scripts/tests/test_validate_test_environment.sh` | fixture 覆盖；正向 adopt 需真实 TTY |
| G2 | `../specs/v1/vm-lifecycle.md`、管理员 OBS 组 | `../scripts/validate-test-environment.sh`、`overall-readonly-integration.sh` | 真实 Vagrant/libvirt/Kubernetes 联合观测 |
| G3 | `../specs/v1/state-and-safety.md`、`../specs/v1/acceptance.md` | `overall-readonly-integration.sh`、Go admission/operation tests | Plan、Preflight、Approval、Claim、journal |
| G4 | `../specs/v1/phase-3a-worker-vm-lifecycle.md`、VM lifecycle 组 | 人工 TTY 维护窗口 | 不允许用底层命令代替 Apply |
| G5 | `../specs/v1/phase-3c-cluster-lifecycle.md`、cluster 组 | 人工 TTY 维护窗口；deploy 已有真实记录 | 每个 cluster action 单独判定 |
| G6 | `../specs/v1/node-lifecycle.md`、NODE 组 | 人工 TTY 维护窗口；`test-run-192.168.21.95-20260803-m1-node-scale-cilium.md`（旧R2四步历史证据）；新R3五步候选需在 192.168.20.91 重新执行 | 一次一尾 Worker，add/remove 不互相替代；add 必须保存精确命名 Guest Baseline receipt、配置要求时的mutation前by-id storage precondition、结构化后置 observation、Kubespray/Node 健康和 remove 回基线证据 |
| G7 | `../docs/cd-test-plan-192.168.21.95.md`、`../docs/test-environment-validation-report.md` | `cd-real-environment.sh`、release smoke | 只读 CD 与报告证据 |
| G8 | `../docs/security-negative-test-plan.md`、`../docs/cli-coverage-audit.md` | `host-safe-cli-coverage.sh`、CLI audit | 明确不支持的路径必须持续 fail-closed |

## 历史报告的使用方式

`../docs/test-execution-*.md` 是按日期保存的历史报告。它们只能作为背景或补充证据；
如果历史报告与当前 `release-test-catalog.yaml`、当前源码或最新真实执行结果冲突，
以当前源码和最新执行记录为准，并在新的 `test-run-*.md` 中说明差异。
