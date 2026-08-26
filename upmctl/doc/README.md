# upmctl 发布前功能分组与测试基准

本目录是 `upmctl` 的发布前测试案例集合（release gate catalog）。它把当前
CLI 能力按依赖关系分组，并为每组定义可重复的测试样例、证据要求、环境副作用
和发布判定。`upmctl/docs/` 保留用户手册、部署手册和当前受支持版本的发布资料；发布评审
应以本目录的分类、机器可读案例和最新执行记录为准。

## 目录内容

- [functional-classification.md](functional-classification.md)：功能分组、依赖图、
  当前支持边界和发布状态。
- [release-test-catalog.yaml](release-test-catalog.yaml)：机器可读的完整案例目录，
  每个案例包含层级、命令、预期结果、证据和当前状态。
- [source-map.md](source-map.md)：案例与规格、执行脚本、详细手册的追溯映射。
- [test-run-template.md](test-run-template.md)：每次测试环境执行的记录模板。
- `test-run-*.md`：实际环境执行记录；文件名应包含主机和 UTC 日期。

当前有效记录：

- [2026-08-24 v0.1.2 发布候选真实环境功能验收](test-run-192.168.20.91-20260824-upmctl-v0.1.2.md)：
  只作为当前功能基线；其中 test-auto Approval 不能提升破坏性案例的发布资格。
- [control-state 并发读取有界重试回归](test-run-192.168.21.95-20260803-controlstate-retry-readonly.md)、
  [cluster.start 中断记录](test-run-192.168.21.95-20260805-cluster-start-interrupted.md)和
  [cluster lifecycle resume 本地安全验证](test-run-192.168.21.95-20260805-local-cluster-resume-safety.md)
  仅保留为当前故障处理与 fail-closed 安全证据。

v0.1.0 和 v0.1.1 已退役，其发布说明、候选报告及常规执行记录不再保存在当前工作树。
Git 历史仍保留原始记录；这些记录不得继续授予新候选发布资格。

## 发布判定规则

一个功能只有同时满足以下条件，才可在发布报告中标记为 `PASS`：

1. 源码、CLI 契约和案例目录中的能力边界一致；
2. 对应的本地测试/契约检查通过；
3. 案例要求真实环境时，必须有当前测试环境的原始命令结果、退出码、运行日志、
   前后快照和证据摘要；
4. 破坏性操作必须由真实人类控制 TTY 完成 reason/challenge、fresh Preflight 和
   Approval，不能用脚本代输或用底层 Vagrant/virsh/kubectl 代替 `upmctl apply`；
5. 任意未执行、仅有单元测试、或只通过拒绝边界的能力，必须标记为
   `IMPLEMENTED_NOT_REAL_E2E`、`PENDING_AUTHORIZED_E2E` 或 `REFUSAL_ONLY`，不得
   伪装成完整业务通过。

状态含义：

- `VERIFIED_REAL_E2E`：在指定测试环境完成了完整业务链路和后置验证；
- `PARTIAL_REAL_E2E`：同一功能组只有部分动作完成真实验证，不能代表整组通过；
- `VERIFIED_READ_ONLY`：真实环境只读/规划/拒绝边界通过，目标没有变化；
- `VERIFIED_LOCAL`：本地代码、契约或 fixture 通过，但没有对应真实变更证据；
- `IMPLEMENTED_NOT_REAL_E2E`：源码已有实现，仍缺真实业务链路证据；
- `PENDING_AUTHORIZED_E2E`：需要独立维护窗口、TTY 和可恢复 fixture；
- `REFUSAL_ONLY`：当前只要求稳定拒绝，不能当作业务能力通过；
- `NOT_SUPPORTED`：当前版本明确不提供，发布时必须保持 fail-closed。

## 推荐执行顺序

```text
G0  CLI/输出/日志契约
 ↓
G1  环境上下文、配置和接管
 ↓
G2  只读 VM/Node/集群观测
 ↓
G3  Plan → Preflight → 人工 Approval → Operation 门禁
 ├── G4  VM 生命周期
 ├── G5  固定拓扑集群生命周期
 └── G6  尾部 Kubernetes Worker 增减
 ↓
G7  verify/report、发布制品和 Skill/CD 证据
G8  未开放能力的 fail-closed 回归（Addon、MCP、透传）
```

真实环境建议使用仓库已有的只读执行器，再将结果目录写入测试记录：

```sh
UPMCTL=/root/upmctl-test/bin/upmctl-linux-amd64
WORKSPACE=/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm
REPORT=/root/upmctl-test/reports/release-gate-readonly-$(date -u +%Y%m%dT%H%M%SZ)

/root/upmctl-test/overall-readonly-integration.sh \
  --binary "$UPMCTL" \
  --workspace "$WORKSPACE" \
  --report-dir "$REPORT" \
  --node k8s-3
```

变更型案例必须逐条按目录中的 `humanTTY: true`、`requiresApproval: true` 和
`destructive: true` 执行，并把 Plan、Approval、Preflight、Operation journal、
前后身份摘要以及最终 `verify/report` 记录到同一个 `test-run-*.md` 中。

G6 `node.add` 的当前发布契约是R3五步：`VAGRANT_UP_NO_PROVISION ->
VAGRANT_GUEST_BASELINE -> KUBESPRAY_FACTS -> KUBESPRAY_SCALE -> VERIFY_NODE_ADD`。
测试记录必须另外保存精确命名provisioner receipt 和 `guestBaseline` 结构化观察，证明 typed
时区、`LocalRTC=no`、NTP/chronyd、swap、firewalld，以及声明要求时的数据盘 VG。配置要求
创建VG时，还必须在命令前保存完整`STORAGE_PRECONDITION` / `storagePrecondition`，证明连续
受管QEMU by-id allowlist、count、逐字节容量及root/mount/signature/PV/VG安全状态。
旧四步 Operation 可以作为历史审计读取，但不能作为新五步候选 PASS；新候选尚未在
`192.168.20.91` 完成真实验证前，G6 必须保持 `IMPLEMENTED_NOT_REAL_E2E`。

可以用以下命令查看当前发布门禁汇总；正式发布检查还必须把同一候选目录的顶层
`SHA256SUMS` 交给 evaluator。`--require-complete` 会要求 catalog/testRun 中的
Linux amd64 upmctl archive 与 bootstrap companion archive 绑定同时匹配
`SHA256SUMS` 和两个 archive 的实际字节；缺少 checksum 输入、待授权 E2E 或部分验证
都会返回退出码 3：

完整门禁不会只相信 `latestRun.groupStatus` 的组级汇总。它还会遍历当前 canonical
catalog 的每一个 case，并按 case 显式 `status`（没有时才继承所属组的
`defaultStatus`）判定：所有 case 都必须处于 `VERIFIED_REAL_E2E`、
`VERIFIED_READ_ONLY`、`VERIFIED_LOCAL` 或 `REFUSAL_ONLY` 之一，且
`destructive: true` 的 case 必须逐项为 `VERIFIED_REAL_E2E`。因此，旧 test-run 的
组级 `PASS` 不能掩盖后来新增或仍为 `PENDING_AUTHORIZED_E2E`、
`IMPLEMENTED_NOT_REAL_E2E` 的当前案例。

```sh
make -C upmctl release-gate-status
RELEASE_VERSION="$(tr -d '\n' < upmctl/RELEASE_VERSION)"
upmctl/scripts/tests/evaluate-release-gate.sh \
  --require-complete \
  --expected-version "$RELEASE_VERSION" \
  --expected-commit "$(git rev-parse HEAD)" \
  --checksums upmctl/dist/SHA256SUMS \
  --candidate-manifest upmctl/dist/release-candidate.json
```

平台 archive 使用精确 allowlist，并明确排除整个 `upmctl/doc`，避免 catalog/testRun
对自身 archive 摘要形成自引用。正式流程先在运行与打包输入提交 R 构建、测试两个
archive；当前版本 release note 必须在 R 定稿，E 再只修改 canonical catalog 和 catalog 指向的 test-run
形成证据提交 E 并把 Tag 指向 E；Tag Pipeline 从 catalog
读取 R，用 R 的提交时间和 source commit 重建同一 archive，然后执行上述完整校验。
fixture 通过只证明 evaluator 行为，不能被当作当前版本的真实发布证据。
test-run 中提交的是 reviewer 对私有原始证据的结构化 attestation；CI 能验证其覆盖、格式、
唯一性和候选绑定，但不能读取私有原件、认证 reviewer 身份或独立证明真实控制 TTY。

## 证据安全

测试记录只能保存脱敏后的 JSON、摘要、退出码和 hash。禁止把 kubeconfig、私钥、
密码、token、Approval reason 或 challenge 原文复制进 Git；远端原始报告应留在受限
权限的测试主机目录中，并在记录中保存路径和 SHA-256。
