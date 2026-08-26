# upmctl v0.1.3

v0.1.3 是发布资格纠正版本。它不增加 onboarding、最小操作系统接管、环境规格或容量预设
能力；这些原计划占用 v0.1.3 的产品功能统一顺延到 v0.1.4，并且仍须独立完成设计、实现和
验收。

## 纠正内容

- 将发布版本收敛到单一 `RELEASE_VERSION` 文件，分支候选使用
  `0.1.3-ci.<pipeline IID>`，正式补证候选使用精确的 `0.1.3`。
- 新增 `ReleaseCandidate` 清单，以稳定 `candidateId` 绑定版本、源码提交、顶层
  `SHA256SUMS` 摘要，以及 Linux amd64 upmctl/bootstrap 两个 archive 的实际字节摘要。
- 正式发布把该清单作为独立的第六个长期 GitLab Package/Release 资产，并在 Release 描述中
  记录 candidateId 与清单 SHA-256；已有人工 advisory、SBOM 或签名链接不会被协调器删除。
- 普通候选部署和补证候选部署使用独立 CI 链。补证链只能从受保护默认分支的 Web Pipeline
  手工启动，部署前必须重新验证 `ReleaseCandidate`，只读 CD 只能消费该专用部署。
- 修正 Tag 场景的部署 provenance：部署与只读验收校验 release archive 内嵌的 runtime
  source commit，不再把 evidence-only Tag commit 误当成 runtime commit。
- 将可复现发布工具链从 Go `1.26.5` 更新到精确的 `1.26.7`，纳入 Go `1.26.6` 的安全修复和
  Go `1.26.7` 的 `net/http` 修复；`.go-version`、`go.mod` 与发布规格继续保持同一精确值。
- v0.1.2 的 Tag、Release 与 Registry 资产保持不变；其当前发布资格已撤回，不进行覆盖、
  移动或复用。

## 不包含的功能

- 不提供 `onboard check/plan/apply`。
- 不提供 `EnvironmentSpecification`、preset、typed override 或最小 OS 接管。
- 不新增 `addon.manage`、`mcp.server` 或其他 AI Agent 能力。
- 不取消本地人类控制 TTY Approval，也不把 test-auto 证据提升为发布证据。

## 发布门禁

v0.1.3 在满足以下条件前不得创建 Tag 或 GitLab Release：

1. `dist/release-candidate.json` 对精确候选 archive 验证成功；
2. v0.1.0/v0.1.1 退役后，不继承旧版人类 TTY PASS；按
   `docs/release-human-tty-e2e-runbook.md` 使用普通 release binary 完成
   G4-001/002/003、G5-001/002/003/004 与 G6-001/002，并使用同源码提交的隔离
   `upmctl_test` 候选完成人工 TTY 授权的 G6-004 故障注入；
3. 每个破坏性 case 的实际 `approvalEvidenceMode` 都是 `human-local-tty`，证据中保存
   Plan、Approval、fresh Preflight、ApplyResult、Operation journal、终态 verify/report 和
   候选身份；
4. canonical catalog 的逐 case 状态由真实证据更新，`--require-complete` 对精确 archive
   返回成功；
5. 单个 evidence-only commit E 必须以 R 为唯一直接父提交，只修改门禁允许的 canonical
   evidence 路径；annotated Tag 指向 E，并由 Tag Pipeline 从绑定的 R 重建相同字节制品。

test-run 中的结构化 case evidence 是 reviewer 对私有原始证据的 attestation。CI 会拒绝字段、
覆盖、唯一性、候选身份或摘要关系不一致的提交，但不会读取私有原件，也不能仅凭该 JSON 独立证明
真实控制 TTY、reviewer 身份或运行时事实；这些事实仍须按 runbook 在受控维护窗口执行并人工复核。

本说明在runtime与打包输入提交R中定稿。R对应的补证前基线保留
`NOT_RELEASE_READY`与`PENDING_AUTHORIZED_E2E`是预期门禁结果，不是待自动修正的文档
错误；随后只有evidence-only提交E可以按真实证据更新canonical catalog和其指向的test-run，
无需也不得回写R中的release note。
