# upmctl 代码质量复审报告

日期：2026-08-25

审查对象：`/Users/baolin/Documents/Development/shell/src/github.com/upmio/kubespray-upm/upmctl`

当前分支与提交：`master@0615222092fded352ddc43bd93229c96076bb31d`

增量复审基线：`95457a422abda009b2cd6acca5080171ef02a6bd`

修复状态：本报告第 5 节问题已在 2026-08-25 工作树中完成修复和本地源码门禁验证；
正式候选打包、真实环境 human-TTY 验收、GitLab Tag Pipeline 与重新发布状态见第 10 节。

## 1. 修复前复审结论

upmctl 的安全控制思想是清晰的：不可变 Plan、本地人类 Approval、fresh Preflight、环境锁与 fencing、一次性 Claim、durable Operation journal、固定 argv Executor、fresh postcondition、最终 verify/report 已形成完整主链。默认测试、`upmctl_test` 标签测试、race 和 vet 均通过，说明当前实现具备较强的回归保护。

但当前不能判定“代码质量门禁通过”，原因有三类：

1. 两个 P1 行为/发布证据问题仍存在：Guest Baseline 后置观察没有真正受 10 分钟总超时约束；破坏性发布案例的 catalog 声明、实际 test-auto Approval 和 evaluator 校验规则不一致。
2. `internal/app` 已成为高耦合编排中心，四类 Apply 管线重复承担 Claim、journal、lease、fresh observation、step receipt 和 terminal projection；复杂度集中且继续增长。
3. `make fmt-check` 当前失败；核心代码覆盖率为 68.1%，对高风险恢复与发布门禁仍应采用“关键路径覆盖 + 复杂度不回退”的增量门禁。

建议先修复 P1/P2 正确性和门禁问题，再以 characterization tests 保护现状，最后分阶段深模块化；不建议直接进行一次性大重写。

## 2. 范围与方法

### 2.1 固定范围

- 当前源码：`master@0615222092fded352ddc43bd93229c96076bb31d`。
- 上次可信 Graphify 基线：`95457a422abda009b2cd6acca5080171ef02a6bd`。
- 两者之间 upmctl 增量：81 个文件，`+5388/-381`。
- 当前 Graphify 图谱同样绑定 `0615222092fded352ddc43bd93229c96076bb31d`：7,311 nodes、17,249 edges、433 communities；Graphify CLI 为 `0.9.49`。
- 当前图是无向、非 multigraph，适合导航但不能证明调用方向；本报告中的行为结论均回到源码和规格复核。
- 审查保留了原有未跟踪 Graphify 产物，没有覆盖或删除用户工作区内容。

### 2.2 方法

- 使用 Graphify 对 Plan、Approval、Preflight、Apply、Operation、Validation 和 Test 做 BFS 导航；查询命中 1,412 个节点，因 5,000-token 预算只展示前 147 个，因此仅用来定位热点。
- 使用 `cloc` 统计 `cmd/` 与 `internal/`，排除 vendor、dist 和 Graphify 产物。
- 使用 Go AST 计算生产函数圈复杂度估算：`1 + if + for/range + 非 default case/comm + &&/||`。
- 认知复杂度为 AST 嵌套估算，不等同于 Sonar/gocognit；用于热点排序，不作为精确行业基准。
- 以 `CONTRIBUTING.md`、`Makefile`、M1 specs、acceptance、node lifecycle、release catalog 和 v0.1.2 release evidence 做 Standards/Spec 双轴复审。
- 执行 fmt、vet、默认测试、`upmctl_test`、race、coverage、release gate 脚本和文档门禁。

## 3. 当前代码逻辑

### 3.1 总体执行链

```text
CLI / Codex Skill
        |
        v
Application Service
  |- discover + secure config/state load
  |- immutable Plan + basis digest
  |- local TTY Approval
  |- fresh Preflight / admission
  |- environment lock + fencing + one-time Claim
  |- durable Operation intent / hash-chain journal
  |- fixed typed Executor request + bounded receipt
  |- fresh observation + postcondition
  |- state/topology publication
  `- verify + Operation inspection/report
        |
        v
Runner / Vagrant / libvirt / Kubespray / kubectl adapters
```

### 3.2 主要模块职责

| 模块 | 当前职责 | 质量观察 |
| --- | --- | --- |
| `internal/cli` | 全局参数、命令路由、TTY、人类交互、输出 | `CLI.Run` 和 `cli.go` 过大，命令增长会继续推高分支复杂度 |
| `internal/app` | 所有用例编排、composition root、Apply/recovery | 17 个生产文件、24 字段 `Service`，直接依赖 29 个内部包，是最大耦合与复杂度中心 |
| `internal/plan` / `readiness` | 不可变 Plan、合同、basis、preflight | 领域边界相对清晰，但验证分支较多 |
| `approval` / `admission` / `envlock` | 人类授权、互斥 Claim/Revocation、fencing | 安全边界明确；文件安全实现与其他 Store 有重复 |
| `operation` | intent、journal、完整性校验、projection | 权威事实边界正确，但 projection/validation 由巨型分支集中实现 |
| `executor/*` / `runner` | 固定请求、固定 argv、最小环境、超时与 receipt | 边界较深；环境 executor 的观察和 mutation 共用 30 分钟命令超时 |
| `vm` / `clusterhealth` / `nodehealth` | 多源观测、身份对齐、节点/集群健康 | I/O、解析、融合、策略判断混在少数大函数中 |
| `managedenv` / `controlstate` / publication | 安全读写、原子发布、恢复 | 语义重要，但 secure file/JSON 基础设施散落重复 |

### 3.3 四类变更管线

1. 普通 Worker VM Apply：`ApplyPlan -> continueNewApply`，覆盖 `vm.start` 及其后置条件。
2. Cluster Apply：`applyClusterPlan -> continueClusterApply -> executeClusterWorkflowFrom`，串行执行 start/stop/restart/deploy/destroy。
3. Environment/Node Apply：`applyEnvironmentMutationPlan -> continueEnvironmentApply`，覆盖 deploy/destroy、node add/remove/recover 和 publication。
4. Recovery：`ResumeOperation` 及 node publication continuation，只允许基于 durable journal 和 fresh observation 收敛，不应重放已发生外部命令。

四条管线的业务差异是真实的，但 Claim 发布/回读、journal、lease 检查、step running/receipt/completed、terminal classification 的协议骨架高度重复，是最值得建立深模块的 seam。

## 4. 规模、复杂度与测试

### 4.1 核心规模

| 指标 | 当前值 |
| --- | ---: |
| Go packages | 40 |
| 生产 Go 文件（`cmd` + `internal`） | 106 |
| 测试 Go 文件 | 73 |
| 生产代码行 | 33,256 |
| 测试代码行 | 26,826 |
| 测试/生产代码行比 | 80.7% |
| 生产函数 | 1,264 |
| 默认测试语句覆盖率 | 68.1% |

### 4.2 复杂度分布

| 指标 | 当前值 |
| --- | ---: |
| 生产函数总圈复杂度估算 | 11,060 |
| 平均圈复杂度 | 8.75 |
| 圈复杂度 > 10 | 320（25.3%） |
| 圈复杂度 > 15 | 187（14.8%） |
| 圈复杂度 > 20 | 107（8.5%） |
| 函数长度 > 80 行 | 57 |

这些数字说明问题不是单个异常函数：高分支函数已形成一批稳定热点。复杂度门禁应采用 baseline ratchet，禁止新增/恶化，而不是一次性要求全量清零。

### 4.3 复杂度最高函数

| 函数 | 圈复杂度 | 认知复杂度估算 | 函数行数 |
| --- | ---: | ---: | ---: |
| `operation.BuildInspection` | 167 | 293 | 333 |
| `Service.continueEnvironmentApply` | 96 | 197 | 329 |
| `operation.validatePayload` | 91 | 126 | 130 |
| `vm.Service.list` | 90 | 210 | 342 |
| `config.validate` | 85 | 111 | 156 |
| `Service.ApplyPlan` | 80 | 87 | 214 |
| `operation.ValidateIntegrity` | 76 | 92 | 142 |
| `Service.applyEnvironmentMutationPlan` | 72 | 97 | 216 |
| `Service.environmentStepPostcondition` | 72 | 65 | 73 |
| `plan.validateMaintenance` | 69 | 102 | 96 |

### 4.4 包级复杂度热点

| 包 | 函数数 | 圈复杂度合计 |
| --- | ---: | ---: |
| `internal/app` | 301 | 3,483 |
| `internal/operation` | 108 | 1,326 |
| `internal/plan` | 81 | 679 |
| `internal/cli` | 71 | 639 |
| `internal/disruption` | 71 | 508 |
| `internal/executor` | 71 | 480 |

`internal/app` 占生产函数总圈复杂度约 31.5%，且直接依赖 29/40 个内部包，已超过普通 application facade 的职责范围。

### 4.5 最大生产文件

| 文件 | code lines |
| --- | ---: |
| `internal/app/environment_apply.go` | 2,476 |
| `internal/app/app.go` | 1,633 |
| `internal/cli/cli.go` | 1,489 |
| `internal/noderecovery/publication.go` | 1,064 |
| `internal/vm/service.go` | 969 |
| `internal/operation/validate.go` | 908 |
| `internal/operation/model.go` | 874 |
| `internal/app/apply.go` | 806 |

## 5. 发现项

### P1-01 Guest Baseline 的 10 分钟总超时没有形成真实 deadline

证据：

- `specs/v1/acceptance.md:75,102` 要求后置观察失败/超时终结为 `PARTIAL/MAY_HAVE_STARTED`，总超时 10 分钟。
- `internal/app/environment_apply.go:1642-1665` 在第一次 probe 返回后才建立逻辑 deadline，并且只在 probe 之间检查时间。
- `internal/executor/environment/executor.go:309-320,647-650` 对每次 probe 使用 `CommandTimeout=30m`；没有用 10 分钟 verify context 包住初次和后续 probe。

影响：一次 Vagrant SSH 观察卡住时，Apply 可突破 10 分钟产品合同，迟迟不能持久化可恢复的 `PARTIAL` 终态。

建议：在第一次 probe 前创建 `context.WithTimeout(ctx, postconditionTimeout)`，所有 probe 和 waiter 都使用该 context；单次观察另设不大于剩余总时间的短超时。增加“初次 probe 阻塞”和“后续 probe 阻塞”两组测试，断言 terminal journal、sideEffectState 和零后续 facts/scale。

### P1-02 破坏性发布证据的声明、实际 Approval 模式和 evaluator 不一致

证据：

- `doc/release-test-catalog.yaml:24` 声明 destructive case 要求 `humanTTY=true`、`requiresApproval=true`、fresh preflight 和隔离维护窗口。
- 最新真实记录 `doc/test-run-192.168.20.91-20260824-upmctl-v0.1.2.md:114-117` 明确使用 `upmctl_test --test-auto` 产生自动化 Approval。
- `scripts/tests/evaluate-release-gate.sh:107-113` 只验证 destructive case 的状态是否为 `VERIFIED_REAL_E2E`，不验证 humanTTY、requiresApproval、Approval mode 或证据绑定。
- passing fixture `scripts/tests/test_gitlab_release_gate.sh:95-113` 的 destructive case 不包含这些字段，门禁仍通过。

影响：`--require-complete` 可以对不满足 catalog 自身规则的案例返回成功；这不是证明真实 E2E 没发生，而是当前证据模型无法证明声明与事实一致。

建议：显式建模 `approvalMode: human-tty | test-auto`、`maintenanceWindowEvidence`、fresh preflight/Approval/Operation evidence locator 和摘要。若发布政策允许 `upmctl_test` 自动审批，应修改 policy 使其明确且可审计；否则必须使用真实 human TTY。evaluator 与 fixture 必须对 destructive case 做负向测试，禁止用模糊的 `humanTTY=true` 覆盖实际 test-auto。

### P1-03 node.add 状态绑定绕过调用方取消

证据：`internal/app/environment_apply.go:2373-2402` 的 `bindAddedMachine` 使用 `s.observe(context.Background(), ...)`，随后直接替换 Managed State；调用方 context、CLI timeout 和取消信号不会传入该观察。

影响：外层 Apply 被取消或 deadline 到期后，观察和本地状态发布仍可能继续；在 mutation receipt 已发生的边界，这会扩大 lease/cancellation 推理难度。

建议：让 `bindAddedMachine(ctx, ...)` 接收原 context，并在 Managed State Replace 前重新验证 context 与 lease/fencing。加入阻塞 observer + cancel 测试，证明取消后不发布状态。

### P2-01 cluster start 的逐节点门槛把任意业务 Pod 健康纳入阻断

证据：

- `docs/releases/upmctl-v0.1.2.md:25-26` 定义逐节点启动门为 Node、CNI 和关键 DaemonSet 健康，最终再做 full verify。
- `internal/clusterhealth/checker.go:414-455` 的 `evaluateNode` 对目标节点上的任意 unhealthy Pod 设置 `NodesHealthy=false`。

影响：依赖尚未启动节点、本地存储或其他后续资源的 Pending 业务 Pod 可能阻断下一台 VM 启动，形成保守但无法前进的串行恢复。

建议：拆分 `NodeBootGate` 与 `FullClusterHealth` 策略。逐节点 boot gate 只判断 API/Node、required static pods、CNI 和关键 DaemonSet；任意 workload Pod 健康放到最终 full verify 或独立 workload finding 中。

### P2-02 当前格式门禁失败

`make fmt-check` 失败；`gofmt -l` 唯一输出为 `scripts/releasemanifest/main_test.go`，差异位于 `TestBootstrapManifestGenerateAndVerify` 的 map literal 对齐。

影响：当前 HEAD 不满足仓库自身 Makefile 门禁，CI/开发者本地结果不一致。

建议：先单独格式化该文件，并确保 CI 对 upmctl 提交始终执行 `make fmt-check`。

## 6. Standards / Spec 双轴增量复审

该部分只覆盖 `95457a4...0615222` 的增量，不替代上面的当前全量质量审查。

### Standards

硬违规：未在增量中发现绕过 `CONTRIBUTING.md` 或删除 Makefile fmt/vet/test 门禁的改动。

判断项：

- `internal/app/environment_apply.go:945-970,1041-1150`：可能的 **Divergent Change**。主流程同时承担存储策略、证据摘要/journal、Guest Baseline 收敛；建议抽出 baseline step runner 和 evidence builder。
- `internal/app/app.go:72-73` 与 `internal/executor/environment/executor.go:206,237,309`：可能的 **Data Clumps**。executable/workspace/node/expectation/environment 反复同行；建议引入 `GuestBaselineRequest` 和窄 observer 接口。

### Spec

- P1 缜密性缺口：Guest Baseline 后置探针没有真正满足 10 分钟总超时。
- P1 证据模型错误：catalog 的 human TTY 规则、实际 test-auto Approval 与 evaluator 能证明的内容不一致。
- P2 范围膨胀：逐节点 cluster 启动门把任意业务 Pod 健康纳入阻断，超过 Node/CNI/关键 DaemonSet 契约。

汇总：Standards 0 个硬违规、2 个判断项；Spec 3 个问题。Standards 最严重的是 environment apply 的职责发散；Spec 最严重的是两个 P1 超时/发布证据问题。

## 7. 结构优化方案

### 7.1 第一阶段：先修正确性，不做大重构

1. 修复 Guest Baseline 总 deadline，并新增阻塞 probe 测试。
2. 修复 release catalog/evaluator 的 Approval 模式与证据绑定。
3. 把 `ctx` 和 lease/fencing 传入 `bindAddedMachine`。
4. 修复 fmt-check，并把本报告中的命令固化为最小质量门禁。

### 7.2 第二阶段：建立 characterization 与复杂度 ratchet

- 为四条 Apply 管线建立统一的协议序列测试：intent -> claim -> claim readback -> lease -> fresh observation -> step running -> receipt -> postcondition -> terminal。
- 固定一套正式复杂度工具版本，例如 golangci-lint + gocyclo/gocognit；将本次结果保存为 baseline。
- 新代码不得新增圈复杂度 >20 的函数；已存在热点只能持平或下降。
- 关键 P1 修复路径要求 branch/condition coverage，不以全局覆盖率单一数字代替。
- 覆盖率不得低于 68.1%，但优先提高 `app` recovery、release evaluator、operation projection 的关键分支覆盖。

### 7.3 第三阶段：建立深模块，不削弱显式安全边界

#### A. `OperationEngine`

抽取不可绕过的协议骨架：Claim 发布与回读、journal append、lease/fencing gate、step lifecycle、terminal projection。各业务 workflow 只提供闭合的 typed hooks：`Observe`、`Precondition`、`ExecuteFixedStep`、`Postcondition`、`Publish`。

约束：不得变成 caller 可传 argv 的泛化 workflow engine；固定命令、风险、顺序仍由领域 workflow 定义。

#### B. `SecureArtifactStore`

把重复的 duplicate-key JSON、防 symlink/路径逃逸、private directory、atomic write/readback、`writeAll`、`syncDirectory` 收口到 `controlstate` 深模块；Plan/Approval/Admission/Operation/Managed State 只保留各自不可变/append-only/replace 语义。

#### C. Observer 与 Reconciler 分离

将 `vm.Service.list` 拆为：

1. Vagrant/libvirt/Kubernetes/SSH 原始快照采集；
2. 纯解析；
3. identity reconciliation；
4. health policy。

这样可以对融合逻辑做无外部命令的表驱动与 fuzz 测试，也能让 Node boot gate 与 full verify 复用不同策略。

#### D. Operation reducer 分片

保留 `BuildInspection` 作为单一公开 fold 入口，但按 payload domain 分拆纯 reducer：claim、step lifecycle、observation、publication、terminal。每个 reducer 返回新 projection 或 typed invariant error，避免一个 167 圈复杂度 switch 承担所有演进。

#### E. CLI 命令注册表

将 `CLI.Run` 保留为全局 options/logging/context 外壳，把各一级命令注册为 typed handler；共享 usage、参数数量和输出协议，降低新增命令时的 repeated switch 与 help 漂移。

## 8. 建议验收门禁

修复批次至少满足：

```text
make fmt-check
go vet ./...
go test -count=1 -timeout=180s ./...
go test -count=1 -timeout=180s -tags upmctl_test ./...
go test -count=1 -timeout=240s -race ./...
./scripts/tests/test_gitlab_release_gate.sh
./scripts/tests/test-release-gate-docs.sh
git diff --check
```

并新增以下定向验收：

- Guest Baseline 初次/后续 probe 超时都在 10 分钟总 deadline 内产生 `PARTIAL/MAY_HAVE_STARTED`。
- cancel/lease loss 后 `bindAddedMachine` 不继续发布 Managed State。
- destructive release case 缺失 Approval mode、fresh preflight、maintenance window 或 evidence digest 时 evaluator 必须失败。
- cluster Node boot gate 不被非关键 workload Pending 阻断；最终 full verify 仍报告 workload 健康问题。
- 复杂度 baseline ratchet 能拒绝新增 >20 的函数和既有热点恶化。

## 9. 本次验证结果

| 验证 | 结果 |
| --- | --- |
| `make fmt-check` | FAIL：`scripts/releasemanifest/main_test.go` |
| `go vet ./...` | PASS |
| 默认 `go test ./...` | PASS |
| `go test -tags upmctl_test ./...` | PASS |
| `go test -race ./...` | PASS |
| 默认测试覆盖率 | 68.1% statements |
| GitLab release gate 脚本测试 | PASS；但缺少本报告 P1-02 所述负向规则 |
| release-gate docs 测试 | PASS |
| `git diff --check` | PASS |

未执行 Rocky Linux/libvirt 真实破坏性 E2E、真实人类 TTY Approval、故障注入环境复验、fuzz、mutation testing 或完整 `make check`。因此本报告是当前源码、规格和本地测试层面的代码质量结论，不是 v0.1.2 生产环境重新验收结论。

## 10. 修复实施与重新发布状态

### 10.1 已修复

| 原发现 | 修复 | 定向验收 |
| --- | --- | --- |
| P1-01 Guest Baseline 总超时失效 | 在首次 probe 前创建 `context.WithTimeout`，所有 probe 与 waiter 共用同一总 deadline | `TestEnvironmentNodeAddGuestBaselineProbeUsesTotalDeadline` |
| P1-02 发布证据规则不一致 | destructive case 新增实际 `approvalEvidenceMode`；完整 evaluator 强制 `human-local-tty`，并把 test-auto 的 G5/G6 证据如实降为待验收 | `test-auto-destructive-case` 负向 fixture；canonical complete gate 固定退出 3 |
| P1-03 取消边界绕过 | `bindAddedMachine` 接收 Apply context，在观察后及 Managed State Replace 前检查取消 | `TestEnvironmentNodeAddCancellationDoesNotPublishManagedState` |
| P2-01 boot gate 过宽 | `CheckNode` 忽略普通 workload 健康；`CheckCluster` 继续执行全量 workload 判断 | `TestCheckNodeBootGateIgnoresBusinessWorkloadHealth` 与 `TestCheckClusterRejectsOrdinaryRunningPodWithoutReadyCondition` |
| P2-02 fmt-check 失败 | 对唯一漂移文件执行 gofmt | `make fmt-check` |

修复保持现有架构边界，没有把 Executor 泛化为任意命令，也没有借修复进行大规模重写。
复杂度热点和第 7 节深模块化建议仍然有效；本批次只增加小型条件分支和验收，不改变原
baseline 的总体判断。

### 10.2 修复后本地源码门禁

| 验证 | 结果 |
| --- | --- |
| `make fmt-check` | PASS |
| `go vet ./...` | PASS |
| `go test -count=1 -timeout=180s ./...` | PASS |
| `go test -count=1 -timeout=180s -tags upmctl_test ./...` | PASS |
| `go test -count=1 -timeout=240s -race ./...` | PASS |
| 默认测试覆盖率 | 68.1% statements，未回退 |
| GitLab release gate fixture | PASS，包含 test-auto destructive case 负向验收 |
| release-gate docs | PASS，9 groups / 38 cases |
| canonical `--require-complete` | 预期失败，exit 3；G5/G6 为 `PENDING_AUTHORIZED_E2E` |
| `git diff --check` | PASS |

本机只执行源码和脚本 fixture 门禁。正式 `0.1.3` 候选、跨平台 archive、顶层
`SHA256SUMS` 和 Release 资产必须由 GitLab Runner 生成；不采用 macOS 本地产物作为发布
证据。

### 10.3 尚未完成的发布门槛

本报告早期提出的“重建或移动`upmctl-v0.1.2`”方案已被
ADR-0008（v0.1.3纠正发布）取代。v0.1.2的Tag、GitLab Release和Registry资产保持不可变；
当前不能发布`0.1.3`，直到以下外部步骤全部完成：

1. runtime输入提交R进入`master`，GitLab Runner的verify Pipeline全部通过，并从
   `RELEASE_VERSION=0.1.3`生成确定的`ReleaseCandidate`。
2. 受保护默认分支的Web Pipeline从R生成专用`release-evidence-candidate`并验证同一
   `candidateId`。
3. 非 root 运维人员在隔离维护窗口和真实人类控制 TTY 中完成受影响的 G5/G6 破坏性
   Approval、fresh Preflight、Apply、Operation、verify/report 验收。
4. evidence-only commit 只更新 canonical catalog 与其指向的新 test-run，并绑定 Runner
   生成的`candidateId`、顶层`SHA256SUMS`及两个 Linux amd64 archive SHA-256。
5. 创建新的附注标签`upmctl-v0.1.3`指向该证据提交；Tag Pipeline从绑定的R重建相同字节，
   通过完整artifact gate后再创建v0.1.3 Package与GitLab Release。

任何步骤都不得移动或覆盖`upmctl-v0.1.2`。如果候选身份、真实证据或完整门禁不一致，
v0.1.3继续阻塞，而不是回写组级汇总或复用test-auto结果。
