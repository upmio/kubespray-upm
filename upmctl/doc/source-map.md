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
| G5 | `../specs/v1/phase-3c-cluster-lifecycle.md`、cluster 组 | 人工 TTY 维护窗口；当前仅保留 v0.1.2 test-auto 功能基线 | 每个 cluster action 单独判定；test-auto 不能授予发布资格 |
| G6 | `../specs/v1/node-lifecycle.md`、NODE 组 | 人工 TTY 维护窗口；当前功能基线见 `test-run-192.168.20.91-20260824-upmctl-v0.1.2.md`，新R3五步候选需在 192.168.20.91 重新执行 | 一次一尾 Worker，add/remove 不互相替代；add 必须保存精确命名 Guest Baseline receipt、配置要求时的mutation前by-id storage precondition、结构化后置 observation、Kubespray/Node 健康和 remove 回基线证据；test-auto 基线不能授予发布资格 |
| G7 | `../docs/cd-test-plan-192.168.21.95.md`、`../docs/test-environment-validation-report.md` | `cd-real-environment.sh`、release smoke | 只读 CD 与报告证据 |
| G8 | `../docs/security-negative-test-plan.md`、`../docs/cli-coverage-audit.md` | `host-safe-cli-coverage.sh`、CLI audit | 明确不支持的路径必须持续 fail-closed |

## 退役报告的使用方式

v0.1.0/v0.1.1 的 `../docs/test-execution-*.md` 和对应常规 `test-run-*.md` 已从当前工作树
清理，只能通过 Git 历史审计，不能继续授予当前候选发布资格。当前判定只使用
`release-test-catalog.yaml` 指向的受支持版本记录；新差异必须写入新的 canonical
`test-run-*.md`，不得恢复旧报告链接或复制旧 PASS。
