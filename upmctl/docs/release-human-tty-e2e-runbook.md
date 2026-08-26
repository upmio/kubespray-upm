# v0.1.3 人类控制 TTY 发布验收 Runbook

本文只描述 v0.1.3 纠正发布的授权验收。v0.1.0/v0.1.1 退役后，G4 VM lifecycle 与
G5/G6 的破坏性案例都必须由当前候选重新取得人类控制 TTY 证据。CI/AI Agent 可以生成候选、校验摘要、部署到隔离目录、
执行只读检查和整理证据，但不得代替人类完成 Approval、Apply、故障注入授权或发布判定。

本文中的 R 是生成 ReleaseCandidate 的 runtime source commit，E 是只增加 canonical catalog 和
其新引用 test-run 的单个 evidence-only commit E，且 E 必须以 R 为唯一直接父提交；私有
CASE_DIR 与原始证据不进入 E。正式 annotated
Tag 必须指向 E，而 Tag Pipeline 必须从 catalog 绑定的 R 重建相同候选。

## 1. 前置条件与候选身份

- 使用受保护默认分支的 Web Pipeline，依次手工启动 `release-evidence-candidate`、
  `deploy-release-evidence-candidate`、`cd-release-evidence-environment`；禁止用普通
  `release-candidate` 的产物补证。
- `cd-release-evidence-environment` 的最终结果必须是 `PASS`。`BLOCKED` 是有效的诊断结果，
  但不是发布证据；出现 `BLOCKED`、`FAIL`、快照变化或 forbidden command 时均须停止发布。这里
  指 CD 环境门禁结论，不是第 2 节 stop/destroy 成功后预期的只读 `verifyStatus=BLOCKED`。
- 操作者是宿主机上的非 root 人类，直接使用本地 controlling TTY。不得使用 CI、SSH 无 TTY、
  管道输入、后台任务、expect、AI Agent、`--yes`、`--test-auto` 或伪造 TTY 完成 Approval。
- 使用可销毁的专用 Rocky/RHEL 9 x86_64 宿主机和隔离维护窗口；保存宿主机、libvirt、Vagrant、
  Kubernetes、workspace 与 `.upmctl` 的一致前置快照，并准备逐 case 恢复方案。
- `release-candidate.json`、`SHA256SUMS`、两个 Linux/amd64 archive、Pipeline/Job ID、CD 报告和
  `upmctl-linux-amd64-test` 必须来自同一个 `release-evidence-candidate` Job 并完整归档。

在证据主机上先设置绝对路径。`SOURCE_ROOT` 是 R 的 `upmctl/` 源码目录；`RELEASE_BIN` 是已校验
upmctl Linux/amd64 archive 解包出的正式二进制；`TEST_BIN` 是 Job 单独交付、未进入正式 archive
和 `SHA256SUMS` 的故障注入二进制。

```sh
SOURCE_ROOT=/absolute/path/to/runtime-source/upmctl
DIST=/absolute/path/to/release-evidence-candidate/dist
RELEASE_BIN=/absolute/path/to/unpacked/upmctl
TEST_BIN=/absolute/path/to/upmctl-linux-amd64-test
EVIDENCE_ROOT=/absolute/private/path/to/v0.1.3-evidence

for path in "$SOURCE_ROOT" "$DIST" "$RELEASE_BIN" "$TEST_BIN" "$EVIDENCE_ROOT"; do
  case "$path" in /*) ;; *) echo "all evidence paths must be absolute: $path" >&2; exit 2 ;; esac
done
for file in "$DIST/release-candidate.json" "$DIST/SHA256SUMS" "$RELEASE_BIN" "$TEST_BIN"; do
  [ -f "$file" ] && [ ! -L "$file" ] || { echo "unsafe candidate file: $file" >&2; exit 2; }
done
[ ! -L "$EVIDENCE_ROOT" ] || { echo "evidence root must not be a symlink" >&2; exit 2; }
mkdir -p "$EVIDENCE_ROOT"
[ -d "$EVIDENCE_ROOT" ] && [ ! -L "$EVIDENCE_ROOT" ]
chmod 0700 "$EVIDENCE_ROOT"

"$SOURCE_ROOT/scripts/release-candidate.rb" verify "$DIST/release-candidate.json" "$DIST"
VERSION=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).fetch("version")' "$DIST/release-candidate.json")
SOURCE_COMMIT=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).fetch("sourceCommit")' "$DIST/release-candidate.json")
CANDIDATE_ID=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).fetch("candidateId")' "$DIST/release-candidate.json")
CHECKSUMS_SHA256=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).fetch("checksums").fetch("sha256")' "$DIST/release-candidate.json")
UPMCTL_ARCHIVE=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).fetch("artifacts").fetch("upmctlLinuxAmd64Archive").fetch("archive")' "$DIST/release-candidate.json")
UPMCTL_ARCHIVE_SHA256=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).fetch("artifacts").fetch("upmctlLinuxAmd64Archive").fetch("sha256")' "$DIST/release-candidate.json")
BOOTSTRAP_ARCHIVE=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).fetch("artifacts").fetch("bootstrapLinuxAmd64Archive").fetch("archive")' "$DIST/release-candidate.json")
BOOTSTRAP_ARCHIVE_SHA256=$(ruby -rjson -e 'puts JSON.parse(File.read(ARGV[0])).fetch("artifacts").fetch("bootstrapLinuxAmd64Archive").fetch("sha256")' "$DIST/release-candidate.json")

[ "$VERSION" = 0.1.3 ]
printf '%s\n' "$SOURCE_COMMIT" | grep -Eq '^[0-9a-f]{40}$'
printf '%s\n' "$CANDIDATE_ID" | grep -Eq '^sha256:[0-9a-f]{64}$'
printf '%s\n' "$CHECKSUMS_SHA256" | grep -Eq '^[0-9a-f]{64}$'
[ "$(git -C "$SOURCE_ROOT" rev-parse HEAD)" = "$SOURCE_COMMIT" ]
[ "$(sha256sum "$DIST/SHA256SUMS" | awk '{print $1}')" = "$CHECKSUMS_SHA256" ]
[ "$UPMCTL_ARCHIVE" = "upmctl_${VERSION}_linux_amd64.tar.gz" ]
[ "$BOOTSTRAP_ARCHIVE" = "kubespray-upm-bootstrap_${VERSION}_linux_amd64.tar.gz" ]
[ "$(sha256sum "$DIST/$UPMCTL_ARCHIVE" | awk '{print $1}')" = "$UPMCTL_ARCHIVE_SHA256" ]
[ "$(sha256sum "$DIST/$BOOTSTRAP_ARCHIVE" | awk '{print $1}')" = "$BOOTSTRAP_ARCHIVE_SHA256" ]
```

正式二进制必须报告候选版本与 R。测试二进制也必须报告相同版本与 R，但它有独立摘要，不能用
`candidateId` 暗示它属于正式 archive。

```sh
RELEASE_BIN_SHA256=$(sha256sum "$RELEASE_BIN" | awk '{print $1}')
TEST_BIN_SHA256=$(sha256sum "$TEST_BIN" | awk '{print $1}')

"$RELEASE_BIN" version --output json >"$EVIDENCE_ROOT/release-binary-version.json"
"$TEST_BIN" version --output json >"$EVIDENCE_ROOT/test-binary-version.json"
for version_json in "$EVIDENCE_ROOT/release-binary-version.json" "$EVIDENCE_ROOT/test-binary-version.json"; do
  jq -e --arg version "$VERSION" --arg commit "$SOURCE_COMMIT" '
    .kind == "Version" and .data.version == $version and .data.gitCommit == $commit
  ' "$version_json"
done
printf '%s  %s\n' "$RELEASE_BIN_SHA256" "$RELEASE_BIN" >"$EVIDENCE_ROOT/release-binary.sha256"
printf '%s  %s\n' "$TEST_BIN_SHA256" "$TEST_BIN" >"$EVIDENCE_ROOT/test-binary.sha256"
```

test-run 的机器标记必须使用以下字段名和值：

```text
releaseCandidateId: <CANDIDATE_ID>
releaseCandidateVersion: 0.1.3
releaseCandidateSourceCommit: <SOURCE_COMMIT>
releaseCandidateChecksumsSha256: <CHECKSUMS_SHA256>
upmctlLinuxAmd64Archive: <UPMCTL_ARCHIVE>
upmctlLinuxAmd64Version: 0.1.3
upmctlLinuxAmd64Sha256: <UPMCTL_ARCHIVE_SHA256>
upmctlLinuxAmd64Commit: <SOURCE_COMMIT>
bootstrapLinuxAmd64Archive: <BOOTSTRAP_ARCHIVE>
bootstrapLinuxAmd64Version: 0.1.3
bootstrapLinuxAmd64Sha256: <BOOTSTRAP_ARCHIVE_SHA256>
bootstrapLinuxAmd64Commit: <SOURCE_COMMIT>
upmctlTestLinuxAmd64Version: 0.1.3
upmctlTestLinuxAmd64Sha256: <TEST_BIN_SHA256>
upmctlTestLinuxAmd64Commit: <SOURCE_COMMIT>
```

旧版 test-run 曾使用逐 case `CandidateId` 单行 marker；v0.1.3 完整门禁不再要求，也不把它们作为
任何门禁输入或证据。全部十五个 vector 统一由第 6 节严格 JSON root 的 `candidateId` 绑定同一
ReleaseCandidate；该绑定仍不能替代逐 vector 的 Plan、Approval、Preflight、Claim、Operation 和
终态证据。

## 2. 每个破坏性 case 的固定交互

每个 case、G5-004 的每个 cluster action，以及 G6-004 的每个 crash vector 都必须生成 fresh
Plan，并由人类逐次键入、审阅和批准。不得把以下步骤封装为循环、自动批准脚本或无人值守驱动。

1. 用对应候选执行精确 `plan ... --workspace "$WORKSPACE" --output json`，保存 Plan、basis
   digest、风险、目标和不可逆动作，并从 `.data.planId` 读取 Plan ID。
2. 在本地 controlling TTY 执行
   `approval grant --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json`。stdout 可以重定向
   到证据文件，但 stdin/controlling TTY 不得重定向或伪造。人类必须阅读 scope、reason 提示和
   challenge 后逐字确认。
3. 校验 Approval 的 `approver.source=human-cli`、`approver.authMethod=interactive-tty`、
   `humanPresence.method=typed-challenge`，并在 case 记录中写入
   `approvalEvidenceMode: human-local-tty`。完整 Approval 原件因 digest/ID 复核必须只保存在 0700
   私有 `CASE_DIR`；其中的 reason 以及人类键入的 challenge 原文均不得复制进脱敏 block、test-run
   或 E（Approval 只持久化 challenge digest）。
4. Approval 后立即执行 fresh `preflight --plan-id "$PLAN_ID" --output json`。命令必须 exit 0，
   且同时满足 `preflightStatus=PASSED`、`applyDecision=READY`、
   `executionAvailable=true`；exit 3 表示受控阻断，不能继续。
5. 人工执行 `apply --plan-id "$PLAN_ID" --output json`，保存 stdout、stderr、真实退出码和独立
   runtime JSONL。从 ApplyResult 的 `.data.operation.operation.operationId` 读取 Operation ID。
6. 执行 `operation get "$OPERATION_ID"`；只有 `status=SUCCEEDED`、`phase=TERMINAL`、journal
   `integrity=VALID` 且 action-specific postcondition 成立，才可判为 mutation 成功。
7. 随后保存 `verify` 和 `report generate` 的真实结构化结果。`cluster.stop` 成功后预期为
   `postconditionKind=STOPPED`、`verifyStatus=BLOCKED`、`reportComplete=false`；
   `cluster.destroy` 成功后预期为 `postconditionKind=DESTROYED`、`verifyStatus=BLOCKED`、
   `reportComplete=false`。这两个 action 以 Operation 内部的关机/managed-domain-absence 与状态
   postcondition 为成功权威，不能要求不可达的 Kubernetes API 返回健康；两条只读命令都应返回
   结构化结果与 exit 3，须用 `... || VERIFY_RC=$?`/`... || REPORT_RC=$?` 保存真实退出码，不能让
   shell 提前丢失 JSON。其余 vector 必须为 `ACTIVE_HEALTH_VERIFIED`、`VERIFIED`、
   `reportComplete=true`，且两条只读命令均 exit 0。
8. 保存 before/after VM UUID、电源状态、Node UID/InternalIP/boot ID、CNI/关键 DaemonSet、
   workspace/`.upmctl` 摘要和 command receipts。任何未解释漂移均使 case 失败。

每个 case 记录至少包含：case ID、`candidateId`、`checksumsSha256`、实际二进制 path/SHA-256/
version/commit、Plan ID/digest、Approval ID/digest 与上述三项本地人类标签、fresh Preflight basis/
结果/退出码、Apply 退出码、Claim ID/digest、Operation ID、完整 journal 与 fencing、before/after、
verify/report 结果与退出码、原始证据目录摘要和脱敏 `evidenceRef`。G6-004 还须填写三个
`upmctlTestLinuxAmd64*` 字段。

Approval 过期、已被其它 Operation Claim、现场漂移、Preflight 非 READY、Operation 非
SUCCEEDED 或证据缺项时立即停止；重新观察并生成新 Plan，不得重放底层 Vagrant、Kubespray、
virsh 或 kubectl 命令。唯一例外是第 5 节规定的 G6-004：注入 crash 后重复同一已 Claim Plan 的
`apply`，该调用不创建新 Approval，也不能执行外部 mutation。

## 3. 隔离 fixture 与状态转换

G5-004 的 fresh bootstrap 结果是 ACTIVE，不能随后冒充 G5-001 所需的 DESTROYED 起点。至少
使用两条隔离 fixture 轨道；不同轨道必须有独立 workspace、Environment ID、libvirt domain/
network 命名空间和证据目录。

| 轨道/基线 | 起始状态 | 执行 | 终态/用途 |
| --- | --- | --- | --- |
| A-BOOT | 未创建的全新 bootstrap 目标 | G5-004 fresh bootstrap；分别 fresh Plan + human Approval 执行 cluster stop、start、restart | ACTIVE；同一组严格证据同时覆盖 G5-003/G5-004，不计 G5-001 |
| B-S0 | 可信且完整的 DESTROYED fixture | G5-001 cluster.deploy | ACTIVE、7 节点；保存一致快照 B-S7 |
| C-VM | B-S7 的独立 ACTIVE clone/可信快照 | 对同一普通 Worker 依次执行 G4-002 vm.stop、G4-001 vm.start、G4-003 vm.restart；每个 action 都使用 fresh Plan + human Approval | ACTIVE；三个 case 分别保存独立证据，最终恢复初始调度状态 |
| B-S7 | G5-001 后的 ACTIVE 7 节点 | G6-001 node.add | ACTIVE、8 节点；保存一致快照 B-S8 |
| B-S8 clone | B-S8 的逐 case 隔离 clone/可信快照 | G6-002 node.remove | ACTIVE、7 节点 |
| 五个 B-S8 clone | 每个 checkpoint 各自的隔离 clone/可信快照 | G6-004 注入并续接 node.remove | 每个均 ACTIVE、7 节点，完成后丢弃 clone |
| B-S7 clone | B-S7 的独立 clone/可信快照 | G5-002 cluster.destroy | DESTROYED |

如果不能提供隔离 clone，B-S7/B-S8 必须是同一静止点的宿主机/libvirt/Vagrant/Kubernetes/
workspace/`.upmctl` 全层一致快照；记录 snapshot ID、创建时间、清单 SHA-256 和恢复日志。每次
恢复后先做只读 identity/health 校验，再生成 fresh Plan。禁止只删除 Approval、Claim、Operation、
publication 或 `.upmctl` 的局部文件来“复位”。无法证明一致恢复时，该 case 为 FAIL。

## 4. G4/G5/G6 正常候选验收

除 G6-004 外全部使用 `RELEASE_BIN`。

### G4-001/G4-002/G4-003：普通 Worker VM lifecycle

在 C-VM 轨道选择同一 eligible 普通 Worker。先执行 G4-002 stop，证明 cordon、drain、halt、
身份保持和 stopped 终态；随后以 stopped 状态执行 G4-001 start，证明 no-provision start、
VM/Node 身份保持、Ready 且保留预期 cordon；最后执行 G4-003 restart，证明 boot ID 改变、
全健康和调度状态恢复。每个 action 都必须独立完成第 2 节步骤 1–8，不能复用 Plan、Approval、
Preflight、Claim 或 Operation。

```sh
VM_NODE=k8s-3
"$RELEASE_BIN" plan vm stop --node "$VM_NODE" --workspace "$WORKSPACE" --output json
"$RELEASE_BIN" plan vm start --node "$VM_NODE" --workspace "$WORKSPACE" --output json
"$RELEASE_BIN" plan vm restart --node "$VM_NODE" --workspace "$WORKSPACE" --output json
```

### G5-004：fresh bootstrap、时钟与优雅关机

从已由 ReleaseCandidate 校验的 bootstrap Linux/amd64 archive 创建 A-BOOT 全新环境。保存每个
guest 的 `LocalRTC=no`、`Timezone=Asia/Shanghai`、NTP/chronyd，kubelet shutdown grace 60s、
Vagrant graceful halt 180s、libvirt event、当前 boot journal、Pod event 和最终 verify/report。
对 cluster stop、start、restart 三个 action 分别执行第 2 节的 fresh Plan + human Approval 固定
交互；证明没有 force poweroff、8 小时时钟跃迁、`CreateContainerError` 或保留容器名冲突。

```sh
"$RELEASE_BIN" plan cluster stop --workspace "$WORKSPACE" --output json
"$RELEASE_BIN" plan cluster start --workspace "$WORKSPACE" --output json
"$RELEASE_BIN" plan cluster restart --workspace "$WORKSPACE" --output json
```

三条命令不是连续执行脚本：每条命令之后分别完成第 2 节步骤 2–8，确认上一 action 的终态符合
下一 action 的起点，才生成下一条 fresh Plan。同一组 action 的严格证据同时满足 G5-003 的
固定串行 workflow 和 G5-004 的时钟/优雅关机合同；不得复制 ID 或把一次执行伪装成两次。

### G5-001：cluster.deploy

从 B-S0 的 `DESTROYED` 状态执行：

```sh
"$RELEASE_BIN" plan cluster deploy --workspace "$WORKSPACE" --output json
```

以上是第 2 节步骤 1；随后执行步骤 2–8。保存 7 个 VM identity binding、7 个 Ready Node、CNI/DNS/关键
DaemonSet 健康状态、Operation journal、Managed State 和 verify/report。

### G6-001：node.add

从 B-S7 添加下一个连续尾 Worker，并执行：

```sh
"$RELEASE_BIN" plan node add --node "$NEXT_NODE" --workspace "$WORKSPACE" --output json
```

证明固定五步顺序。若配置 VG，保存任何 mutation 前的完整 QEMU by-id allowlist、精确数量/
字节容量/VG 和 clean-device witness，以及 Guest Baseline 的时区/RTC/NTP/chronyd/swap/firewalld/
VG 后置证据。保存新增 VM/Node identity、CNI/DaemonSet、拓扑 +1 和 B-S8 一致快照。

### G6-002：node.remove

在独立 B-S8 clone 删除最高编号普通 Worker，并执行：

```sh
"$RELEASE_BIN" plan node remove --node "$TAIL_NODE" --workspace "$WORKSPACE" --output json
```

保存 disruption 检查、drain/remove-node receipt、Node 缺失证明、随后 VM destroy receipt、拓扑
-1 和终态 verify。不得先销毁 VM 再补 Node 缺失证据。

### G5-002：cluster.destroy

最后在独立 B-S7 clone 从 ACTIVE 执行：

```sh
"$RELEASE_BIN" plan cluster destroy --workspace "$WORKSPACE" --output json
```

保存所有 managed domain 缺失、Kubernetes 身份元数据缺失、原子状态转换、无重放证据和终态
report。完成后按维护计划销毁或恢复测试资源。

## 5. G6-004 publication crash continuation

G6-004 只在五个独立 B-S8 clone 上使用 `TEST_BIN`。允许的 checkpoint 精确为：
该契约对应 `internal/noderecovery/publication_fault_upmctl.go` 的 `upmctl_test` build-tag 实现；
正式 release binary 中的 hook 是 inert，不能用于本 case。

```text
PREPARED
ACTIVE_MIXED
ACTIVE_ALL_AFTER
COMMITTED_ACTIVE
COMMITTED
```

这些值是 fault hook 的 checkpoint 标签；`ACTIVE_MIXED` 与 `ACTIVE_ALL_AFTER` 描述四文件发布过程
中的精确 crash 边界，不是持久 `PublicationState` 枚举值。证据不得把 checkpoint 标签改写成状态。

每个 checkpoint 均单独执行以下步骤；示例只设置一个 `CHECKPOINT`，不得把五个向量和 Approval
包装进自动循环。每个 clone 都要生成 fresh node.remove Plan，并由人类在本地 controlling TTY
批准；调用中不得出现 `--test-auto` 或 `UPMCTL_TEST_AUTO_APPROVAL`。

```sh
CHECKPOINT=PREPARED                 # 每次仅替换为上面一个精确值
WORKSPACE=/absolute/path/to/this-vector-workspace
TAIL_NODE=k8s-8
CASE_DIR="$EVIDENCE_ROOT/G6-004-$CHECKPOINT"
[ ! -e "$CASE_DIR" ] && [ ! -L "$CASE_DIR" ] || { echo "case evidence already exists" >&2; exit 2; }
mkdir -m 0700 "$CASE_DIR"
RUNTIME_LOG="$CASE_DIR/runtime.jsonl"
(umask 077; : >"$RUNTIME_LOG")
[ -f "$RUNTIME_LOG" ] && [ ! -L "$RUNTIME_LOG" ] && [ "$(stat -c '%a' "$RUNTIME_LOG")" = 600 ]

case "$CHECKPOINT" in
  PREPARED|ACTIVE_MIXED|ACTIVE_ALL_AFTER|COMMITTED_ACTIVE|COMMITTED) ;;
  *) echo "unsupported publication checkpoint: $CHECKPOINT" >&2; exit 2 ;;
esac
case "$WORKSPACE:$CASE_DIR" in /*:/*) ;; *) echo "workspace/evidence path must be absolute" >&2; exit 2 ;; esac

"$TEST_BIN" context discover --workspace "$WORKSPACE" --output json --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/context.json"
ENVIRONMENT_ID=$(jq -er '
  .data.environmentId | select(test("^env-[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$"))
' "$CASE_DIR/context.json")

"$TEST_BIN" plan node remove --node "$TAIL_NODE" --workspace "$WORKSPACE" --output json \
  --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/plan.json"
PLAN_ID=$(jq -er '.data.planId | select(test("^plan-[0-9a-f]{64}$"))' "$CASE_DIR/plan.json")

# 这一条命令必须由人类在本地 controlling TTY 前台运行并亲自输入 reason/challenge。
"$TEST_BIN" approval grant --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json \
  --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/approval.json"
jq -e '
  .kind == "Approval" and
  .data.approver.source == "human-cli" and
  .data.approver.authMethod == "interactive-tty" and
  .data.humanPresence.method == "typed-challenge"
' "$CASE_DIR/approval.json"

"$TEST_BIN" preflight --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json \
  --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/preflight.json"
jq -e '
  .data.preflightStatus == "PASSED" and
  .data.applyDecision == "READY" and
  .data.executionAvailable == true
' "$CASE_DIR/preflight.json"

FAULT_LOG="$CASE_DIR/publication-fault.jsonl"
case "$FAULT_LOG" in /*) ;; *) echo "fault log must be absolute" >&2; exit 2 ;; esac
[ ! -e "$FAULT_LOG" ] && [ ! -L "$FAULT_LOG" ] || { echo "fault log already exists" >&2; exit 2; }
(umask 077; : >"$FAULT_LOG")
[ -f "$FAULT_LOG" ] && [ ! -L "$FAULT_LOG" ] && [ "$(stat -c '%a' "$FAULT_LOG")" = 600 ]
```

注入器只有在以下四个环境变量全部精确匹配且 audit append 成功时才会触发。执行初次 Apply 并
保留真实退出码；预期必须是 86。

```sh
CRASH_RC=0
UPMCTL_TEST_PUBLICATION_FAULT=1 \
UPMCTL_TEST_ENVIRONMENT_ID="$ENVIRONMENT_ID" \
UPMCTL_TEST_PUBLICATION_CRASH="$CHECKPOINT" \
UPMCTL_TEST_PUBLICATION_FAULT_LOG="$FAULT_LOG" \
  "$TEST_BIN" apply --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json \
  --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/apply-crash.stdout.json" 2>"$CASE_DIR/apply-crash.stderr" || CRASH_RC=$?
printf '%s\n' "$CRASH_RC" >"$CASE_DIR/apply-crash.exit-code"
[ "$CRASH_RC" -eq 86 ] || { echo "fault injection did not exit 86; discard this fixture" >&2; exit 1; }
jq -s -e --arg checkpoint "$CHECKPOINT" --arg environment "$ENVIRONMENT_ID" '
  length == 1 and
  .[0].event == "PUBLICATION_CRASH_INJECTED" and
  .[0].checkpoint == $checkpoint and
  .[0].environmentId == $environment and
  (.[0].pid | type == "number" and . > 0) and
  (.[0].timestamp | type == "string" and length > 0)
' "$FAULT_LOG"
```

若 checkpoint、Environment ID、开关或日志路径/类型/权限不匹配，注入器会保持 inert；因此任何
非 86 结果都不能解释为该 vector 已覆盖，即使 Apply 最终成功也必须丢弃该 fixture。

crash 后从不可变 Claim 读取原 Claim/Operation，不从空的 crash stdout 猜测 ID：

```sh
CLAIM_FILE="$WORKSPACE/.upmctl/admissions/$PLAN_ID.json"
PLAN_FILE="$WORKSPACE/.upmctl/plans/$PLAN_ID.json"
[ -f "$CLAIM_FILE" ] && [ ! -L "$CLAIM_FILE" ]
CLAIM_ID=$(jq -er '.claimId | select(test("^claim-[0-9a-f]{64}$"))' "$CLAIM_FILE")
OPERATION_ID=$(jq -er '.operationId | select(test("^operation-[0-9a-f]{64}$"))' "$CLAIM_FILE")
jq -e --arg plan "$PLAN_ID" --arg environment "$ENVIRONMENT_ID" '
  .kind == "PlanClaim" and .planId == $plan and .environmentId == $environment
' "$CLAIM_FILE"
[ ! -e "$CASE_DIR/claim.json" ] && [ ! -L "$CASE_DIR/claim.json" ]
(umask 077; cp -- "$CLAIM_FILE" "$CASE_DIR/claim.json")
cmp -s "$CLAIM_FILE" "$CASE_DIR/claim.json"

"$TEST_BIN" operation get "$OPERATION_ID" --workspace "$WORKSPACE" --output json \
  --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/operation-before-continuation.json"
jq -e '
  select(.data.operation.action == "node.remove") |
  (.data.operation.workflow |
    map(select(.stepCode != "ENVIRONMENT_VERIFY") | .stepId)) as $mutationStepIds |
  (.data.operation.workflow |
    map(select(.stepCode == "ENVIRONMENT_VERIFY") | .stepId)) as $verifyStepIds |
  ([.data.journal.entries[] |
    select(
      .payload.type == "COMMAND_COMPLETED" and
      (.payload.stepId as $stepId | $mutationStepIds | index($stepId) != null)
    ) |
    {
      entryId,
      entryDigest,
      operationId,
      operationDigest,
      sequence,
      payload
    }
  ] | sort_by(.payload.stepId)) as $receipts |
  select(
    ($mutationStepIds | length) > 0 and
    ($verifyStepIds | length) == 1 and
    ($receipts | length) == ($mutationStepIds | length) and
    ([$receipts[].payload.stepId] | sort) == ($mutationStepIds | sort)
  ) |
  {
    mutationStepIds: ($mutationStepIds | sort),
    receipts: $receipts
  }
' "$CASE_DIR/operation-before-continuation.json" \
  >"$CASE_DIR/external-mutation-receipts-before.json"
test -s "$CASE_DIR/external-mutation-receipts-before.json"
sha256sum "$PLAN_FILE" "$CLAIM_FILE" >"$CASE_DIR/immutable-control-before.sha256"
```

同时保存与该 Operation 精确匹配的
`.upmctl/publications/<transactionId>/manifest.json`、`active.json`（存在时）、`committed`（存在时）
及 lock/fencing 目录摘要。manifest 必须绑定同一 `operationId`、`environmentId`、target、原
lock ID/token 和四个 artifact；不能靠目录最新时间选择 manifest。

然后清除所有注入变量，重复同一已 Claim Plan 的 Apply。这里不得创建新 Plan、不得再次
Approval，也不得调用 `operation resume`：

```sh
CONTINUATION_RC=0
env -u UPMCTL_TEST_PUBLICATION_FAULT \
    -u UPMCTL_TEST_ENVIRONMENT_ID \
    -u UPMCTL_TEST_PUBLICATION_CRASH \
    -u UPMCTL_TEST_PUBLICATION_FAULT_LOG \
  "$TEST_BIN" apply --plan-id "$PLAN_ID" --workspace "$WORKSPACE" --output json \
  --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/apply-continuation.json" 2>"$CASE_DIR/apply-continuation.stderr" || CONTINUATION_RC=$?
printf '%s\n' "$CONTINUATION_RC" >"$CASE_DIR/apply-continuation.exit-code"
[ "$CONTINUATION_RC" -eq 0 ]

RETRY_OPERATION_ID=$(jq -er '.data.operation.operation.operationId' "$CASE_DIR/apply-continuation.json")
[ "$RETRY_OPERATION_ID" = "$OPERATION_ID" ]
"$TEST_BIN" operation get "$OPERATION_ID" --workspace "$WORKSPACE" --output json \
  --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/operation-after-continuation.json"
jq -e --arg operation "$OPERATION_ID" '
  .data.operation.operationId == $operation and
  .data.status == "SUCCEEDED" and
  .data.phase == "TERMINAL" and
  .data.journal.integrity == "VALID"
' "$CASE_DIR/operation-after-continuation.json"

jq -e '
  select(.data.operation.action == "node.remove") |
  (.data.operation.workflow |
    map(select(.stepCode != "ENVIRONMENT_VERIFY") | .stepId)) as $mutationStepIds |
  (.data.operation.workflow |
    map(select(.stepCode == "ENVIRONMENT_VERIFY") | .stepId)) as $verifyStepIds |
  ([.data.journal.entries[] |
    select(
      .payload.type == "COMMAND_COMPLETED" and
      (.payload.stepId as $stepId | $mutationStepIds | index($stepId) != null)
    ) |
    {
      entryId,
      entryDigest,
      operationId,
      operationDigest,
      sequence,
      payload
    }
  ] | sort_by(.payload.stepId)) as $receipts |
  select(
    ($mutationStepIds | length) > 0 and
    ($verifyStepIds | length) == 1 and
    ($receipts | length) == ($mutationStepIds | length) and
    ([$receipts[].payload.stepId] | sort) == ($mutationStepIds | sort) and
    ([.data.journal.entries[] |
      select(
        .payload.type == "COMMAND_COMPLETED" and
        .payload.stepId == $verifyStepIds[0]
      )] | length) == 1
  ) |
  {
    mutationStepIds: ($mutationStepIds | sort),
    receipts: $receipts
  }
' "$CASE_DIR/operation-after-continuation.json" \
  >"$CASE_DIR/external-mutation-receipts-after.json"
test -s "$CASE_DIR/external-mutation-receipts-after.json"
cmp -s "$CASE_DIR/external-mutation-receipts-before.json" \
  "$CASE_DIR/external-mutation-receipts-after.json"
BEFORE_RECEIPT_COUNT=$(jq -er '.receipts | length | select(. > 0)' \
  "$CASE_DIR/external-mutation-receipts-before.json")
AFTER_RECEIPT_COUNT=$(jq -er '.receipts | length | select(. > 0)' \
  "$CASE_DIR/external-mutation-receipts-after.json")
BEFORE_RECEIPT_SHA256=$(sha256sum "$CASE_DIR/external-mutation-receipts-before.json" | awk '{print $1}')
AFTER_RECEIPT_SHA256=$(sha256sum "$CASE_DIR/external-mutation-receipts-after.json" | awk '{print $1}')
[ "$BEFORE_RECEIPT_COUNT" = "$AFTER_RECEIPT_COUNT" ]
[ "$BEFORE_RECEIPT_COUNT" -eq 3 ]
[ "$BEFORE_RECEIPT_SHA256" = "$AFTER_RECEIPT_SHA256" ]
jq -n -e \
  --argjson beforeCount "$BEFORE_RECEIPT_COUNT" \
  --argjson afterCount "$AFTER_RECEIPT_COUNT" \
  --arg beforeSha256 "$BEFORE_RECEIPT_SHA256" \
  --arg afterSha256 "$AFTER_RECEIPT_SHA256" '
    {
      beforeCount: $beforeCount,
      afterCount: $afterCount,
      beforeSha256: $beforeSha256,
      afterSha256: $afterSha256,
      equal: ($beforeCount == $afterCount and $beforeSha256 == $afterSha256)
    } |
    select(
      .beforeCount == 3 and .afterCount == 3 and .equal == true and
      (.beforeSha256 | test("^[0-9a-f]{64}$")) and
      (.afterSha256 | test("^[0-9a-f]{64}$"))
    )
  ' >"$CASE_DIR/external-mutation-receipts-comparison.json"
(cd "$CASE_DIR" && sha256sum -c immutable-control-before.sha256)

VERIFY_RC=0
"$TEST_BIN" verify --workspace "$WORKSPACE" --output json --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/verify.json" || VERIFY_RC=$?
printf '%s\n' "$VERIFY_RC" >"$CASE_DIR/verify.exit-code"
[ "$VERIFY_RC" -eq 0 ]
REPORT_RC=0
"$TEST_BIN" report generate --workspace "$WORKSPACE" --output json --log-file "$RUNTIME_LOG" \
  >"$CASE_DIR/report.json" || REPORT_RC=$?
printf '%s\n' "$REPORT_RC" >"$CASE_DIR/report.exit-code"
[ "$REPORT_RC" -eq 0 ]
jq -e '.kind == "VerificationResult" and .data.complete == true and .data.status == "VERIFIED"' \
  "$CASE_DIR/verify.json"
jq -e '
  .kind == "Report" and .data.complete == true and
  .data.verification.complete == true and .data.verification.status == "VERIFIED"
' "$CASE_DIR/report.json"
```

两个 `external-mutation-receipts-*.json` 必须非空且逐字节相同。过滤器以真实 journal 结构
`.payload.type` 读取 `COMMAND_COMPLETED`，并从不可变 workflow 动态取得除
`ENVIRONMENT_VERIFY` 外的 mutation step ID；因此 continuation 合法追加的 synthetic final verify
receipt 不会被误判为 mutation replay，也不能用两个空数组蒙混通过。这证明私有证据中没有新增
Vagrant、Kubespray、Ansible 或 kubectl mutation receipt；journal 只允许追加 publication、只读
postcondition、synthetic final verify 和终态 suffix。Claim 和原 publication manifest 的 fencing
绑定保持不可变；PREPARED/ACTIVE continuation 可以记录受控的新 effective fence，已 durable 的
destroy POST fence 不得再次推进。before/after receipt projection、fencing 和 journal suffix 均须
进入该 vector 的私有 `evidence-sha256.txt`，由 reviewer 对照复核；committed block 携带私有
清单摘要以及 receipt-set before/after 摘要与计数的人审声明，CI 不会读取私有投影或独立机器证明
no-replay。完成后丢弃该 vector clone，再从可信 B-S8 为下一个 checkpoint 创建新 clone。

既有 test-auto 结果只能作为历史功能证据，不能满足本节。

## 6. 从原始证据生成逐 vector 脱敏块

完整门禁必须在 test-run 的严格 block 中机器绑定十个纠正 case，并原子更新 catalog 的状态、
Approval 模式和 `evidenceRef`。G4-001/G4-002/G4-003 与另外六个直接取证 case 各有独立
vector；G5-003 使用 exact `coverage` alias 绑定同一 test-run 中 G5-004 的三条真实 action，
不能重复使用这些 ID 生成第二组 vector object。

完整门禁读取一个嵌入 test-run 的严格 JSON block。起止 marker 必须各出现且只出现一次、独占一行：

```text
<!-- upmctl-release-case-evidence:v1:start -->
<!-- upmctl-release-case-evidence:v1:end -->
```

两行之间只能放一个裸 JSON object；不得增加 Markdown code fence、注释或第二个 JSON 值。root
只能包含 `apiVersion`、`candidateId`、`cases`、`coverage` 四个 key：`apiVersion` 固定为
`upmctl.release/evidence/v1alpha1`，`candidateId` 必须等于本次 ReleaseCandidate。`cases` 只能包含
九个直接取证 case，并使用以下精确顺序和 vector：

| case | vector array，顺序固定 |
| --- | --- |
| `G4-001` | `vm.start` |
| `G4-002` | `vm.stop` |
| `G4-003` | `vm.restart` |
| `G5-001` | `cluster.deploy` |
| `G5-002` | `cluster.destroy` |
| `G5-004` | `cluster.stop`、`cluster.start`、`cluster.restart` |
| `G6-001` | `node.add` |
| `G6-002` | `node.remove` |
| `G6-004` | `PREPARED`、`ACTIVE_MIXED`、`ACTIVE_ALL_AFTER`、`COMMITTED_ACTIVE`、`COMMITTED` |

`coverage` 必须精确为 G5-003 的单一 `shared-execution-alias`，`sourceCaseId=G5-004`，
`vectors` 严格等于 `cluster.stop`、`cluster.start`、`cluster.restart`。缺失、额外字段、来源 case
或顺序不符都使门禁失败；alias 只复用已校验的 G5-004 执行，不产生新的执行证据。

### 6.1 vector 字段语义

每个 vector object 只能包含下表字段；只有 G6-004 的五个 object 额外包含
`faultExitCode`、`mutationReceiptSetBeforeSha256`、`mutationReceiptSetAfterSha256` 和
`mutationReceiptCount`。

| 字段 | 必须来自的原始证据与语义 |
| --- | --- |
| `vector` | 上表中的精确 action/checkpoint，不接受别名 |
| `planId`、`planDigest` | 保存的 Plan JSON；ID 为 `plan-<64hex>`，digest 为 `sha256:<64hex>` |
| `approvalId`、`approvalDigest` | 保存的 Approval JSON；digest 为 `sha256:<64hex>`，ID 必须精确等于 `approval-` 加该 digest 的 64hex |
| `approvalSource`、`approvalAuthMethod`、`humanPresenceMethod` | Approval 原值，必须分别为 `human-cli`、`interactive-tty`、`typed-challenge` |
| `preflightStatus`、`applyDecision`、`executionAvailable` | 保存的 fresh PreflightResult，必须为 `PASSED`、`READY`、`true` |
| `preflightEvidenceSha256` | 保存的完整脱敏 PreflightResult JSON 原始字节 SHA-256，raw 64 lowercase hex；不得虚构模型中不存在的 `basisDigest` |
| `applyExitCode` | 普通 Apply 或 G6-004 continuation Apply 的实际 shell 退出码，必须为 `0` |
| `claimId`、`claimDigest` | 不可变 PlanClaim 原件；digest 为 `sha256:<64hex>`，ID 必须精确等于 `claim-` 加该 digest 的 64hex |
| `operationId`、`operationDigest` | 最终 OperationInspection 中的不可变 Operation，ID 为 `operation-<64hex>`，digest 为 `sha256:<64hex>` |
| `operationStatus`、`operationPhase` | 最终 OperationInspection，必须为 `SUCCEEDED`、`TERMINAL` |
| `journalIntegrity`、`journalHeadDigest` | 最终 journal projection，必须为 `VALID` 和实际 `sha256:<64hex>` head |
| `postconditionKind` | 人工从 action-specific Operation postcondition 投影：destroy=`DESTROYED`，stop=`STOPPED`，其余=`ACTIVE_HEALTH_VERIFIED` |
| `verifyStatus`、`reportComplete` | destroy/stop 必须为 `BLOCKED`/`false`；其余必须为 `VERIFIED`/`true`；均取实际 CLI 结果 |
| `evidenceManifestSha256` | 私有 `CASE_DIR/evidence-sha256.txt` 原始字节 SHA-256，raw 64 lowercase hex；这是人工复核声明，CI 无权读取或重算 |
| `evidenceTrust` | 固定 `HUMAN_REVIEWED_PRIVATE_EVIDENCE`，如实声明 runtime truth 来自私有证据人审 |
| `reviewer` | 非 PII 稳定 handle，匹配 `^[A-Za-z0-9][A-Za-z0-9._@-]{1,127}$`；推荐 `release-reviewer-01`，不得填写姓名或邮箱；格式门禁不构成身份认证 |
| `verifiedAt` | 人工完成该 vector 原始证据复核时声明的 UTC RFC3339 时间，允许小数秒，必须以 `Z` 结尾；CI 不证明该时刻发生过复核 |
| `faultExitCode` | 仅 G6-004；对应 checkpoint 的初次注入 Apply 实际退出码，必须为 `86` |
| `mutationReceiptSetBeforeSha256`、`mutationReceiptSetAfterSha256` | 仅 G6-004；第 5 节两个私有、非空 external-mutation receipt projection 的原始字节 SHA-256，均为 raw 64 lowercase hex 且必须相等 |
| `mutationReceiptCount` | 仅 G6-004；私有投影中的 mutation receipt 数，必须为整数 `3`（drain、Kubespray remove-node、Vagrant destroy；不含 synthetic final verify） |

十五个 vector 的 `planId`、`approvalId`、`claimId`、`operationId` 分别全局唯一；
`preflightEvidenceSha256` 与 `evidenceManifestSha256` 也分别全局唯一；五个 G6-004 checkpoint 的
`mutationReceiptSetBeforeSha256` 必须互不相同，每个仍须等于同 vector 的 after SHA。ID、digest、
状态或退出码均不得手填：必须从下述原始文件抽取。复制另一 vector 的合法值、只更新
`vector` 标签，或由人凭记忆补齐字段，都属于伪造证据。`reviewer` 与 `verifiedAt` 只能在该
reviewer 实际完成本 vector 的私有原始证据复核后填写。

### 6.2 冻结每个 CASE_DIR

每个 action/checkpoint 使用独立 `CASE_DIR`。在私有目录内至少保存下列原始文件；普通 case 的
文件名可以不同，但生成时必须显式指向其真实文件。G6-004 的 `APPLY_JSON` 和
`APPLY_EXIT_FILE` 指向 continuation，`FAULT_EXIT_FILE` 指向初次 crash 的退出码文件。

```sh
CASE_ID=G5-001
VECTOR=cluster.deploy
CASE_DIR=/absolute/private/path/to/this-vector
PLAN_JSON="$CASE_DIR/plan.json"
APPROVAL_JSON="$CASE_DIR/approval.json"
PREFLIGHT_JSON="$CASE_DIR/preflight.json"
APPLY_JSON="$CASE_DIR/apply.json"
APPLY_EXIT_FILE="$CASE_DIR/apply.exit-code"
CLAIM_JSON="$CASE_DIR/claim.json"
OPERATION_JSON="$CASE_DIR/operation.json"
VERIFY_JSON="$CASE_DIR/verify.json"
VERIFY_EXIT_FILE="$CASE_DIR/verify.exit-code"
REPORT_JSON="$CASE_DIR/report.json"
REPORT_EXIT_FILE="$CASE_DIR/report.exit-code"
FAULT_EXIT_FILE=                         # 只有 G6-004 设置为 apply-crash.exit-code
MUTATION_RECEIPTS_BEFORE_JSON=           # 只有 G6-004 设置为 external-mutation-receipts-before.json
MUTATION_RECEIPTS_AFTER_JSON=            # 只有 G6-004 设置为 external-mutation-receipts-after.json
RAW_EVIDENCE_CHECKSUMS="$CASE_DIR/evidence-sha256.txt"
```

`CLAIM_JSON` 必须是 `$WORKSPACE/.upmctl/admissions/$PLAN_ID.json` 的逐字节副本，而不是从 test-run
反向拼装。保存副本后用 `cmp` 复核；所有输入必须是非 symlink 普通文件。Apply 退出码文件须由
执行命令时的 `$?` 直接写入，不能在事后输入期望值。

```sh
for file in "$PLAN_JSON" "$APPROVAL_JSON" "$PREFLIGHT_JSON" "$APPLY_JSON" \
  "$APPLY_EXIT_FILE" "$CLAIM_JSON" "$OPERATION_JSON" "$VERIFY_JSON" "$VERIFY_EXIT_FILE" \
  "$REPORT_JSON" "$REPORT_EXIT_FILE"; do
  [ -f "$file" ] && [ ! -L "$file" ] || { echo "missing/unsafe raw evidence: $file" >&2; exit 2; }
done
if [ "$CASE_ID" = G6-004 ]; then
  for file in "$FAULT_EXIT_FILE" "$MUTATION_RECEIPTS_BEFORE_JSON" \
    "$MUTATION_RECEIPTS_AFTER_JSON"; do
    [ -f "$file" ] && [ ! -L "$file" ] || { echo "missing/unsafe G6-004 evidence: $file" >&2; exit 2; }
  done
fi

[ ! -e "$RAW_EVIDENCE_CHECKSUMS" ] && [ ! -L "$RAW_EVIDENCE_CHECKSUMS" ] || {
  echo "raw evidence checksum list already exists; do not overwrite a frozen vector" >&2
  exit 2
}
(
  cd "$CASE_DIR"
  [ -z "$(find . -type l -print -quit)" ]
  LC_ALL=C find . -type f ! -name evidence-sha256.txt -print0 |
    LC_ALL=C sort -z |
    xargs -0 -r sha256sum
) >"$RAW_EVIDENCE_CHECKSUMS"
(cd "$CASE_DIR" && sha256sum -c "$(basename "$RAW_EVIDENCE_CHECKSUMS")")
```

清单成功后该 `CASE_DIR` 即冻结。任何 listed file 变化、`sha256sum -c` 失败或需要补采证据时，
必须废弃该 vector 记录并在新目录重新执行/取证；不得修改 hash 行使它重新通过。
这份私有 `evidence-sha256.txt` 不提交仓库；其原始字节摘要填写为 block 的
`evidenceManifestSha256`。这是带 reviewer/time 的人工复核声明：CI 只能验证 committed block 的
schema、覆盖面、candidate binding 和声明格式，无法读取私有目录、重算该摘要或机器证明真实
TTY 行为。真实 TTY 仍依赖受控执行和人工逐项审阅原始 Approval/Operation 证据。

### 6.3 从一个 vector 生成脱敏 block object

以下是纯证据投影，不执行 Approval 或 mutation。`REDACTED_DIR` 位于冻结的 `CASE_DIR` 之外，
避免产生自引用清单。G6-004 使用
`APPLY_JSON=apply-continuation.json`、`APPLY_EXIT_FILE=apply-continuation.exit-code`、
`CLAIM_JSON=claim.json`、`OPERATION_JSON=operation-after-continuation.json`、
`FAULT_EXIT_FILE=apply-crash.exit-code`，并把两个 `MUTATION_RECEIPTS_*_JSON` 指向第 5 节生成的
before/after projection。

```sh
REDACTED_DIR="$EVIDENCE_ROOT/redacted-case-evidence"
[ ! -L "$REDACTED_DIR" ] || exit 2
mkdir -p "$REDACTED_DIR"
chmod 0700 "$REDACTED_DIR"
VECTOR_JSON=${VECTOR_JSON_OVERRIDE:-"$REDACTED_DIR/$CASE_ID-$VECTOR.json"}
[ ! -e "$VECTOR_JSON" ] && [ ! -L "$VECTOR_JSON" ] || { echo "refusing to overwrite $VECTOR_JSON" >&2; exit 2; }

# 仅在指定发布复核人已逐项检查本 vector 的私有原始证据后创建一次；不得使用姓名或邮箱。
REVIEW_ATTESTATION="$REDACTED_DIR/$CASE_ID-$VECTOR-review-attestation.json"
if [ ! -e "$REVIEW_ATTESTATION" ]; then
  [ ! -L "$REVIEW_ATTESTATION" ] || exit 2
  REVIEWER=release-reviewer-01
  printf '%s\n' "$REVIEWER" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9._@-]{1,127}$'
  VERIFIED_AT=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
  (umask 077; jq -n -e --arg reviewer "$REVIEWER" --arg verifiedAt "$VERIFIED_AT" '
    select(
      ($reviewer | test("^[A-Za-z0-9][A-Za-z0-9._@-]{1,127}$")) and
      ($verifiedAt | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]+)?Z$"))
    ) |
    {reviewer: $reviewer, verifiedAt: $verifiedAt}
  ' >"$REVIEW_ATTESTATION")
fi
[ -f "$REVIEW_ATTESTATION" ] && [ ! -L "$REVIEW_ATTESTATION" ] || exit 2
REVIEWER=$(jq -er '.reviewer | select(test("^[A-Za-z0-9][A-Za-z0-9._@-]{1,127}$"))' \
  "$REVIEW_ATTESTATION")
VERIFIED_AT=$(jq -er '
  .verifiedAt |
  select(test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]+)?Z$"))
' "$REVIEW_ATTESTATION")

APPLY_RC=$(tr -d '\n' <"$APPLY_EXIT_FILE")
printf '%s\n' "$APPLY_RC" | grep -Eq '^[0-9]+$'
VERIFY_RC=$(tr -d '\n' <"$VERIFY_EXIT_FILE")
REPORT_RC=$(tr -d '\n' <"$REPORT_EXIT_FILE")
for exit_code in "$VERIFY_RC" "$REPORT_RC"; do
  printf '%s\n' "$exit_code" | grep -Eq '^[0-9]+$'
done
PREFLIGHT_EVIDENCE_SHA256=$(sha256sum "$PREFLIGHT_JSON" | awk '{print $1}')
EVIDENCE_MANIFEST_SHA256=$(sha256sum "$RAW_EVIDENCE_CHECKSUMS" | awk '{print $1}')
FAULT_RC_JSON=null
MUTATION_RECEIPT_COUNT_JSON=null
MUTATION_RECEIPT_SET_BEFORE_SHA256=
MUTATION_RECEIPT_SET_AFTER_SHA256=
if [ "$CASE_ID" = G6-004 ]; then
  FAULT_RC_JSON=$(tr -d '\n' <"$FAULT_EXIT_FILE")
  printf '%s\n' "$FAULT_RC_JSON" | grep -Eq '^[0-9]+$'
  MUTATION_RECEIPT_COUNT_JSON=$(jq -er '.receipts | length | select(. == 3)' \
    "$MUTATION_RECEIPTS_BEFORE_JSON")
  [ "$MUTATION_RECEIPT_COUNT_JSON" = \
    "$(jq -er '.receipts | length | select(. == 3)' "$MUTATION_RECEIPTS_AFTER_JSON")" ]
  MUTATION_RECEIPT_SET_BEFORE_SHA256=$(sha256sum "$MUTATION_RECEIPTS_BEFORE_JSON" | awk '{print $1}')
  MUTATION_RECEIPT_SET_AFTER_SHA256=$(sha256sum "$MUTATION_RECEIPTS_AFTER_JSON" | awk '{print $1}')
  [ "$MUTATION_RECEIPT_SET_BEFORE_SHA256" = "$MUTATION_RECEIPT_SET_AFTER_SHA256" ]
fi

case "$VECTOR" in
  cluster.destroy)
    EXPECTED_ACTION=cluster.destroy; POSTCONDITION_KIND=DESTROYED
    EXPECTED_VERIFY_STATUS=BLOCKED; EXPECTED_REPORT_COMPLETE=false; EXPECTED_READONLY_RC=3 ;;
  vm.stop|cluster.stop)
    EXPECTED_ACTION=$VECTOR; POSTCONDITION_KIND=STOPPED
    EXPECTED_VERIFY_STATUS=BLOCKED; EXPECTED_REPORT_COMPLETE=false; EXPECTED_READONLY_RC=3 ;;
  vm.start|vm.restart|cluster.deploy|cluster.start|cluster.restart|node.add|node.remove)
    EXPECTED_ACTION=$VECTOR; POSTCONDITION_KIND=ACTIVE_HEALTH_VERIFIED
    EXPECTED_VERIFY_STATUS=VERIFIED; EXPECTED_REPORT_COMPLETE=true; EXPECTED_READONLY_RC=0 ;;
  PREPARED|ACTIVE_MIXED|ACTIVE_ALL_AFTER|COMMITTED_ACTIVE|COMMITTED)
    EXPECTED_ACTION=node.remove; POSTCONDITION_KIND=ACTIVE_HEALTH_VERIFIED
    EXPECTED_VERIFY_STATUS=VERIFIED; EXPECTED_REPORT_COMPLETE=true; EXPECTED_READONLY_RC=0 ;;
  *) echo "unsupported evidence vector: $VECTOR" >&2; exit 2 ;;
esac
[ "$VERIFY_RC" -eq "$EXPECTED_READONLY_RC" ]
[ "$REPORT_RC" -eq "$EXPECTED_READONLY_RC" ]

jq -n -e \
  --arg caseId "$CASE_ID" \
  --arg vector "$VECTOR" \
  --arg expectedAction "$EXPECTED_ACTION" \
  --arg preflightEvidenceSha256 "$PREFLIGHT_EVIDENCE_SHA256" \
  --arg postconditionKind "$POSTCONDITION_KIND" \
  --arg expectedVerifyStatus "$EXPECTED_VERIFY_STATUS" \
  --arg evidenceManifestSha256 "$EVIDENCE_MANIFEST_SHA256" \
  --arg evidenceTrust "HUMAN_REVIEWED_PRIVATE_EVIDENCE" \
  --arg reviewer "$REVIEWER" \
  --arg verifiedAt "$VERIFIED_AT" \
  --arg mutationReceiptSetBeforeSha256 "$MUTATION_RECEIPT_SET_BEFORE_SHA256" \
  --arg mutationReceiptSetAfterSha256 "$MUTATION_RECEIPT_SET_AFTER_SHA256" \
  --argjson expectedReportComplete "$EXPECTED_REPORT_COMPLETE" \
  --argjson applyExitCode "$APPLY_RC" \
  --argjson faultExitCode "$FAULT_RC_JSON" \
  --argjson mutationReceiptCount "$MUTATION_RECEIPT_COUNT_JSON" \
  --slurpfile plan "$PLAN_JSON" \
  --slurpfile approval "$APPROVAL_JSON" \
  --slurpfile preflight "$PREFLIGHT_JSON" \
  --slurpfile apply "$APPLY_JSON" \
  --slurpfile claim "$CLAIM_JSON" \
  --slurpfile operation "$OPERATION_JSON" \
  --slurpfile verify "$VERIFY_JSON" \
  --slurpfile report "$REPORT_JSON" '
    ($plan[0].data) as $p |
    ($approval[0].data) as $a |
    ($preflight[0].data) as $f |
    ($apply[0].data) as $x |
    ($claim[0]) as $c |
    ($operation[0].data) as $o |
    ($verify[0].data) as $v |
    ($report[0].data) as $r |
    select(
      $plan[0].kind == "Plan" and $approval[0].kind == "Approval" and
      $preflight[0].kind == "PreflightResult" and $apply[0].kind == "ApplyResult" and
      $claim[0].kind == "PlanClaim" and $operation[0].kind == "OperationInspection" and
      $verify[0].kind == "VerificationResult" and $report[0].kind == "Report" and
      $p.action == $expectedAction and $a.action == $expectedAction and
      $c.action == $expectedAction and $o.operation.action == $expectedAction and
      $a.planId == $p.planId and $a.planDigest == $p.planDigest and
      $f.planId == $p.planId and $f.planDigest == $p.planDigest and
      $c.planId == $p.planId and $c.planDigest == $p.planDigest and
      $c.approvalId == $a.approvalId and $c.approvalDigest == $a.approvalDigest and
      $a.approvalId == ("approval-" + ($a.approvalDigest | ltrimstr("sha256:"))) and
      $c.claimId == ("claim-" + ($c.claimDigest | ltrimstr("sha256:"))) and
      $c.operationId == $o.operation.operationId and
      $x.operation.operation.operationId == $o.operation.operationId and
      $o.claim.claimId == $c.claimId and
      $o.operation.planBinding.planId == $p.planId and
      $o.operation.planBinding.planDigest == $p.planDigest and
      $o.operation.approvalBinding.approvalId == $a.approvalId and
      $o.operation.approvalBinding.approvalDigest == $a.approvalDigest and
      $v.status == $expectedVerifyStatus and $v.complete == $expectedReportComplete and
      $r.verification.status == $v.status and $r.verification.complete == $v.complete and
      $r.complete == $expectedReportComplete
    ) |
    {
      vector: $vector,
      planId: $p.planId,
      planDigest: $p.planDigest,
      approvalId: $a.approvalId,
      approvalDigest: $a.approvalDigest,
      approvalSource: $a.approver.source,
      approvalAuthMethod: $a.approver.authMethod,
      humanPresenceMethod: $a.humanPresence.method,
      preflightStatus: $f.preflightStatus,
      applyDecision: $f.applyDecision,
      executionAvailable: $f.executionAvailable,
      preflightEvidenceSha256: $preflightEvidenceSha256,
      applyExitCode: $applyExitCode,
      claimId: $c.claimId,
      claimDigest: $c.claimDigest,
      operationId: $o.operation.operationId,
      operationDigest: $o.operation.operationDigest,
      operationStatus: $o.status,
      operationPhase: $o.phase,
      journalIntegrity: $o.journal.integrity,
      journalHeadDigest: $o.journal.headDigest,
      postconditionKind: $postconditionKind,
      verifyStatus: $v.status,
      reportComplete: $r.complete,
      evidenceManifestSha256: $evidenceManifestSha256,
      evidenceTrust: $evidenceTrust,
      reviewer: $reviewer,
      verifiedAt: $verifiedAt
    } +
    (if $caseId == "G6-004" then {
      faultExitCode: $faultExitCode,
      mutationReceiptSetBeforeSha256: $mutationReceiptSetBeforeSha256,
      mutationReceiptSetAfterSha256: $mutationReceiptSetAfterSha256,
      mutationReceiptCount: $mutationReceiptCount
    } else {} end) |
    select(
      .approvalSource == "human-cli" and
      .approvalAuthMethod == "interactive-tty" and
      .humanPresenceMethod == "typed-challenge" and
      .preflightStatus == "PASSED" and .applyDecision == "READY" and
      .executionAvailable == true and .applyExitCode == 0 and
      .operationStatus == "SUCCEEDED" and .operationPhase == "TERMINAL" and
      .journalIntegrity == "VALID" and
      .postconditionKind == $postconditionKind and
      .verifyStatus == $expectedVerifyStatus and
      .reportComplete == $expectedReportComplete and
      .evidenceTrust == "HUMAN_REVIEWED_PRIVATE_EVIDENCE" and
      (.planId | test("^plan-[0-9a-f]{64}$")) and
      (.planDigest | test("^sha256:[0-9a-f]{64}$")) and
      (.approvalId | test("^approval-[0-9a-f]{64}$")) and
      (.approvalDigest | test("^sha256:[0-9a-f]{64}$")) and
      (.claimId | test("^claim-[0-9a-f]{64}$")) and
      (.claimDigest | test("^sha256:[0-9a-f]{64}$")) and
      (.operationId | test("^operation-[0-9a-f]{64}$")) and
      (.operationDigest | test("^sha256:[0-9a-f]{64}$")) and
      (.journalHeadDigest | test("^sha256:[0-9a-f]{64}$")) and
      (.preflightEvidenceSha256 | test("^[0-9a-f]{64}$")) and
      (.evidenceManifestSha256 | test("^[0-9a-f]{64}$")) and
      (.reviewer | test("^[A-Za-z0-9][A-Za-z0-9._@-]{1,127}$")) and
      (.verifiedAt | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]+)?Z$")) and
      ($caseId != "G6-004" or (
        .faultExitCode == 86 and .mutationReceiptCount == 3 and
        (.mutationReceiptSetBeforeSha256 | test("^[0-9a-f]{64}$")) and
        .mutationReceiptSetAfterSha256 == .mutationReceiptSetBeforeSha256
      ))
    )
  ' >"$VECTOR_JSON"
test -s "$VECTOR_JSON"
```

`jq -e` 没有输出或返回非零即表示原始证据断链，不能手填缺失字段补救。对每个 vector 运行一次，
生成十五个独立 object。`postconditionKind` 是 reviewer 对已核验 Operation action-specific
postcondition 的显式人工投影，不是用映射字符串代替原始 journal/after-state 证明；
`evidenceManifestSha256`、`preflightEvidenceSha256` 和 G6-004 的两个 receipt-set SHA 同样是私有
证据摘要声明，CI 不会重算。`REVIEW_ATTESTATION` 只在真实复核完成时创建一次，随后只读复用，
使重新投影保持相同 `reviewer`/`verifiedAt`；若复核人、时间或原始证据需要变化，必须废弃该
vector 的脱敏 object 和 attestation 后重新取证/复核，不得原地编辑 JSON。

### 6.4 组装、嵌入与人工逐项复核

十五个 vector 全部生成后按固定顺序组装 root。每个 `--slurpfile` 必须只读取一个 vector object：

```sh
ROOT_JSON="$REDACTED_DIR/release-case-evidence.json"
jq -n -e --arg candidateId "$CANDIDATE_ID" \
  --slurpfile g4001 "$REDACTED_DIR/G4-001-vm.start.json" \
  --slurpfile g4002 "$REDACTED_DIR/G4-002-vm.stop.json" \
  --slurpfile g4003 "$REDACTED_DIR/G4-003-vm.restart.json" \
  --slurpfile g5001 "$REDACTED_DIR/G5-001-cluster.deploy.json" \
  --slurpfile g5002 "$REDACTED_DIR/G5-002-cluster.destroy.json" \
  --slurpfile g5004stop "$REDACTED_DIR/G5-004-cluster.stop.json" \
  --slurpfile g5004start "$REDACTED_DIR/G5-004-cluster.start.json" \
  --slurpfile g5004restart "$REDACTED_DIR/G5-004-cluster.restart.json" \
  --slurpfile g6001 "$REDACTED_DIR/G6-001-node.add.json" \
  --slurpfile g6002 "$REDACTED_DIR/G6-002-node.remove.json" \
  --slurpfile g6004prepared "$REDACTED_DIR/G6-004-PREPARED.json" \
  --slurpfile g6004mixed "$REDACTED_DIR/G6-004-ACTIVE_MIXED.json" \
  --slurpfile g6004all "$REDACTED_DIR/G6-004-ACTIVE_ALL_AFTER.json" \
  --slurpfile g6004committedActive "$REDACTED_DIR/G6-004-COMMITTED_ACTIVE.json" \
  --slurpfile g6004committed "$REDACTED_DIR/G6-004-COMMITTED.json" '
    def one($value):
      if ($value | length) == 1 then $value[0] else error("vector file must contain one JSON value") end;
    {
      apiVersion: "upmctl.release/evidence/v1alpha1",
      candidateId: $candidateId,
      cases: {
        "G4-001": [one($g4001)],
        "G4-002": [one($g4002)],
        "G4-003": [one($g4003)],
        "G5-001": [one($g5001)],
        "G5-002": [one($g5002)],
        "G5-004": [one($g5004stop), one($g5004start), one($g5004restart)],
        "G6-001": [one($g6001)],
        "G6-002": [one($g6002)],
        "G6-004": [
          one($g6004prepared), one($g6004mixed), one($g6004all),
          one($g6004committedActive), one($g6004committed)
        ]
      },
      coverage: {
        "G5-003": {
          kind: "shared-execution-alias",
          sourceCaseId: "G5-004",
          vectors: ["cluster.stop", "cluster.start", "cluster.restart"]
        }
      }
    }
  ' >"$ROOT_JSON"

jq -e --arg candidateId "$CANDIDATE_ID" '
  .apiVersion == "upmctl.release/evidence/v1alpha1" and
  .candidateId == $candidateId and
  (.cases | keys) == ["G4-001", "G4-002", "G4-003", "G5-001", "G5-002", "G5-004", "G6-001", "G6-002", "G6-004"] and
  ([.cases["G4-001"][].vector] == ["vm.start"]) and
  ([.cases["G4-002"][].vector] == ["vm.stop"]) and
  ([.cases["G4-003"][].vector] == ["vm.restart"]) and
  ([.cases["G5-001"][].vector] == ["cluster.deploy"]) and
  ([.cases["G5-002"][].vector] == ["cluster.destroy"]) and
  ([.cases["G5-004"][].vector] == ["cluster.stop", "cluster.start", "cluster.restart"]) and
  ([.cases["G6-001"][].vector] == ["node.add"]) and
  ([.cases["G6-002"][].vector] == ["node.remove"]) and
  ([.cases["G6-004"][].vector] == [
    "PREPARED", "ACTIVE_MIXED", "ACTIVE_ALL_AFTER", "COMMITTED_ACTIVE", "COMMITTED"
  ]) and
  .coverage == {
    "G5-003": {
      "kind": "shared-execution-alias",
      "sourceCaseId": "G5-004",
      "vectors": ["cluster.stop", "cluster.start", "cluster.restart"]
    }
  } and
  ([.cases[][]] as $vectors |
    [
      "planId", "approvalId", "claimId", "operationId",
      "preflightEvidenceSha256", "evidenceManifestSha256"
    ] | all(. as $field |
      ([$vectors[] | .[$field]]) as $ids | ($ids | length) == ($ids | unique | length)
    )) and
  all(.cases["G6-004"][];
    .faultExitCode == 86 and
    .mutationReceiptCount == 3 and
    (.mutationReceiptSetBeforeSha256 | test("^[0-9a-f]{64}$")) and
    .mutationReceiptSetAfterSha256 == .mutationReceiptSetBeforeSha256
  ) and
  ([.cases["G6-004"][].mutationReceiptSetBeforeSha256] as $receiptShas |
    ($receiptShas | length) == ($receiptShas | unique | length))
' "$ROOT_JSON"
```

生成待嵌入片段；片段本身不能放在 test-run 的 Markdown code fence 中：

```sh
BLOCK_FILE="$REDACTED_DIR/release-case-evidence.block"
{
  printf '%s\n' '<!-- upmctl-release-case-evidence:v1:start -->'
  jq . "$ROOT_JSON"
  printf '%s\n' '<!-- upmctl-release-case-evidence:v1:end -->'
} >"$BLOCK_FILE"
```

发布负责人必须逐一复核十五个 vector，而不是只看组装后的 PASS：

1. 在每个 `CASE_DIR` 重新运行 `sha256sum -c evidence-sha256.txt`，确认
   `evidenceManifestSha256` 等于该私有清单实际摘要；这是 reviewer 的核验动作，不是 CI 行为。
2. 按 6.1 的来源表把 vector JSON 与 Plan、Approval、PreflightResult、PlanClaim、Apply exit、
   OperationInspection、VerificationResult、Report 逐字段对照；G6-004 还对照 fault audit event、
   checkpoint、`apply-crash.exit-code=86` 以及 before/after mutation receipt projection；确认两份
   projection 均恰有三个 receipt、原始字节 SHA-256 与 block 两字段分别相等且 before=after。
   对 stop/destroy 必须检查 Operation 的关机/absence postcondition 与预期 `BLOCKED`/incomplete
   只读结果；不得伪造 ACTIVE 健康。
3. 只读复用同一个 `REVIEW_ATTESTATION`，设置
   `VECTOR_JSON_OVERRIDE="$REDACTED_DIR/recheck-$CASE_ID-$VECTOR.json"` 后重新运行 6.3 的投影，
   并与待嵌入 vector `cmp`；每个 vector 完成后 `unset VECTOR_JSON_OVERRIDE`。任何差异都回到原始
   证据调查，不得直接编辑 JSON。
4. 确认十五组四类 ID、十五个 Preflight 摘要、十五个私有清单摘要分别全局唯一，五个 G6-004
   before receipt-set SHA 也互不相同；root `candidateId` 等于 `CANDIDATE_ID`，每个 vector 都有实际
   复核时间与非 PII reviewer handle，且 block 不含 reason、challenge 原文、kubeconfig、私钥或
   宿主机秘密。

把片段放入 test-run 后，用以下命令证明 marker 唯一、body 是唯一 JSON，并与本地生成 root
逐字段相同：

```bash
TEST_RUN=/absolute/path/to/new-test-run.md
EMBEDDED_JSON="$REDACTED_DIR/embedded-release-case-evidence.json"
START_MARKER='<!-- upmctl-release-case-evidence:v1:start -->'
END_MARKER='<!-- upmctl-release-case-evidence:v1:end -->'
[ "$(grep -Fxc -- "$START_MARKER" "$TEST_RUN")" -eq 1 ]
[ "$(grep -Fxc -- "$END_MARKER" "$TEST_RUN")" -eq 1 ]

ruby -rjson -rpsych - "$TEST_RUN" >"$EMBEDDED_JSON" <<'RUBY'
path = ARGV.fetch(0)
start_marker = "<!-- upmctl-release-case-evidence:v1:start -->"
end_marker = "<!-- upmctl-release-case-evidence:v1:end -->"
def reject_duplicate_json_keys!(node, path = "$")
  case node
  when Psych::Nodes::Stream, Psych::Nodes::Document
    node.children.each { |child| reject_duplicate_json_keys!(child, path) }
  when Psych::Nodes::Mapping
    seen = {}
    node.children.each_slice(2).with_index do |(key_node, value_node), index|
      abort "JSON object key at #{path}[#{index}] is not a string" unless
        key_node.is_a?(Psych::Nodes::Scalar)
      key = key_node.value
      abort "duplicate JSON object key at #{path}: #{key}" if seen.key?(key)
      seen[key] = true
      reject_duplicate_json_keys!(value_node, "#{path}.#{key}")
    end
  when Psych::Nodes::Sequence
    node.children.each_with_index do |child, index|
      reject_duplicate_json_keys!(child, "#{path}[#{index}]")
    end
  end
end
lines = File.readlines(path)
starts = lines.each_index.select { |index| lines[index].chomp == start_marker }
ends = lines.each_index.select { |index| lines[index].chomp == end_marker }
abort "case evidence markers must each appear exactly once" unless starts.length == 1 && ends.length == 1
abort "case evidence marker order is invalid" unless starts.first < ends.first
source = lines[(starts.first + 1)...ends.first].join
reject_duplicate_json_keys!(Psych.parse_stream(source))
document = JSON.parse(source)
STDOUT.write(JSON.pretty_generate(document))
STDOUT.write("\n")
RUBY

cmp <(jq -S -c . "$ROOT_JSON") <(jq -S -c . "$EMBEDDED_JSON")
```

只有逐 vector 原始证据复核、重新投影、嵌入内容对比和 evaluator 全部成功，才能把 block 提交到
E。旧版逐 case `CandidateId` marker、人工编写的“证据摘要”或 catalog 的
`VERIFIED_REAL_E2E` 状态都不能替代该块。evaluator 只验证 committed schema、vector 覆盖、候选
绑定和人审声明格式；对于私有 runtime truth，它不能访问 `CASE_DIR`，也不能声称已经机器证明
真实 TTY、no-replay 或重算私有摘要。

## 7. 收口、evidence-only commit 与门禁

1. 为本次候选新建脱敏 test-run；不得覆盖旧 test-run，也不得提交宿主机秘密、kubeconfig、
   Approval reason/challenge 或私钥。
2. 只有实际完成且字段齐全的 case 才将 `approvalEvidenceMode` 更新为 `human-local-tty`、状态更新
   为 `VERIFIED_REAL_E2E`，并把 `evidenceRef` 指向同一份新 test-run。严格 block root 的
   `candidateId` 必须等于 `releaseCandidateId`；不得重新加入旧版逐 case marker。组级汇总从逐
   case 计算，不能手工掩盖缺口。保留每个 case 在 R 中既有的精确 `level`，以及
   `destructive=true`、`humanTTY=true`、`requiresApproval=true`；不得发明不存在的
   `evidenceLevel` 或把 catalog 字段写成 `human-cli`。精确 level 是：G5-001=`REAL_E2E`；
   G4-001、G4-002、G4-003、G5-002、G5-003、G5-004、G6-001、G6-002=`DESTRUCTIVE_E2E`；
   G6-004=`DESTRUCTIVE_FAULT_INJECTION_E2E`。
3. release binding 的版本、R、`candidateId`、`checksumsSha256` 和两个 archive SHA-256 必须与
   `release-candidate.json`、`SHA256SUMS` 及 test-run 机器标记完全一致；G6-004 另绑定测试二进制
   的 version、R 和 SHA-256。
4. 创建 E 后，在 clean E checkout 中确认 R→E 只修改 canonical catalog 和其新引用的 test-run，
   先运行 evidence-only commit verifier，再分别运行 Make wrapper 与保留语义退出码的 direct
   evaluator：

```sh
REPO_ROOT=$(git rev-parse --show-toplevel)
EVIDENCE_COMMIT=$(git rev-parse HEAD)
[ -z "$(git status --porcelain=v1)" ]
"$REPO_ROOT/upmctl/scripts/tests/verify-release-evidence-commit.sh" \
  --repository "$REPO_ROOT" \
  --source-commit "$SOURCE_COMMIT" \
  --evidence-commit "$EVIDENCE_COMMIT" \
  --version "$VERSION"

cd "$REPO_ROOT/upmctl"
REQUIRE_COMPLETE=1 \
CHECKSUMS="$DIST/SHA256SUMS" \
CANDIDATE_MANIFEST="$DIST/release-candidate.json" \
  make release-gate-status

./scripts/tests/evaluate-release-gate.sh \
  --require-complete \
  --expected-version "$VERSION" \
  --expected-commit "$EVIDENCE_COMMIT" \
  --checksums "$DIST/SHA256SUMS" \
  --candidate-manifest "$DIST/release-candidate.json"
```

direct evaluator 的 exit 0 表示完整门禁通过，exit 2 表示参数/输入路径错误，exit 3 表示输入可读
但发布证据不完整；其它非零表示 evaluator 自身或依赖失败。Make wrapper 只以 exit 0 表示成功，
`make` 可能把 recipe 的 exit 3 映射为自身 exit 2，因此不得声称 Make 必然“返回 3”。两条命令
任一非零都必须保持 `NOT_RELEASE_READY`，不得创建 Tag。

最后按 `R -> E -> Tag(E)` 创建 annotated `upmctl-v0.1.3` Tag。Tag Pipeline 必须再次验证同一
ReleaseCandidate，并且所有发布 Job 成功后才允许创建 GitLab Release。
