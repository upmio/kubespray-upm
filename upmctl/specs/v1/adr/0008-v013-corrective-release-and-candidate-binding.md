# ADR-0008: v0.1.3 纠正发布与候选身份绑定

## 状态

已接受（2026-08-25）。在真实的人类控制 TTY 证据完成前，发布状态保持阻塞。

## 背景

`upmctl-v0.1.2` 已经创建 Tag、GitLab Release 和 Registry 资产，但发布时使用的组级汇总
门禁不能证明当前 catalog 中每个破坏性 case 都经过人类控制 TTY。v0.1.0/v0.1.1 退役后，
当前门禁把 G4-001/002/003、G5-001/002/003/004 与 G6-001/002/004 标为
`PENDING_AUTHORIZED_E2E`。覆盖旧资产或移动 Tag
会破坏供应链可追溯性；继续把新的 onboarding 功能称为 v0.1.3 又会把资格纠正和功能开发
混入同一发布。

CI 过去还存在两个容易漂移的浅层接口：版本 `0.1.2` 分散在多个调用点；候选身份依靠调用方
同时传递版本、commit、文件名和摘要。删除任何一个调用点都只会把同一复杂度扩散到其他 Job，
缺乏 locality。

## 决策

1. v0.1.3 只用于发布资格纠正。此前规划的最小 OS onboarding、环境规格和容量预设功能改为
   v0.1.4，且本 ADR 不授权其实现。
2. `upmctl/RELEASE_VERSION` 是纠正发布线的版本 seam。Makefile 和 CI 从该文件读取版本；
   分支候选追加 `-ci.<IID>`，补证候选使用精确版本。
3. `scripts/release-candidate.rb` 是候选身份的 deep module。它只暴露 `write` 和 `verify`
   两个 interface，却集中完成文件类型/符号链接检查、`SHA256SUMS` 解析、实际 archive
   重算、版本与提交校验、确定性序列化和 `candidateId` 计算。调用方不得自行拼装等价 JSON。
4. `ReleaseCandidate` 必须绑定版本、runtime source commit、顶层 `SHA256SUMS` 摘要和两个
   Linux amd64 实测 archive。任何字节、版本或提交变化都会产生新身份并使旧清单验证失败。
5. `release-evidence-candidate -> deploy-release-evidence-candidate ->
   cd-release-evidence-environment` 构成专用补证链。后两者不得消费普通 `release-candidate`；
   全链仅允许受保护默认分支 Web Pipeline 手工启动，部署后只读 Job 不授予 Approval、
   不执行 Apply。
6. G6-004 的 crash injector 继续只存在于 `upmctl_test` 候选，且不进入正式 archive、
   `SHA256SUMS` 或 Release。它必须与 ReleaseCandidate 使用同一个 source commit，由人类本地
   TTY 授权执行，只能证明故障注入 case；普通 release binary 仍负责其余发布验收。
7. v0.1.2 的 Tag、Release 和 Registry 资产保持不可变。在 Release 描述和仓库 release note
   中追加资格撤回通知，由 v0.1.3 承接纠正。
8. evidence-only 提交 E 必须是 R 的单一直接子提交（不接受 merge 或用多提交先修改再回滚），
   并在 `latestRun.realEvidence.releaseBinding` 和其 test-run 中同时记录
   `candidateId`、`checksumsSha256`、R 及两个 Linux amd64 archive；完整 evaluator 必须调用
   `release-candidate.rb verify` 验证同一份 `release-candidate.json`，并逐 case 对照十项
   当前候选的人类 TTY 状态；exact JSON 对九项保存独立 vector，并用机器可校验的 alias 将
   G5-003 绑定到 G5-004 的同组三条串行执行，从而覆盖全部十项。提交内的
   case evidence block 是 reviewer 对私有原始证据的 attestation：CI
   fail-closed 校验其结构、覆盖、唯一性、候选绑定以及 Approval/Claim 标识与摘要关系，但不声称
   能重放人类控制 TTY、认证 reviewer 身份，或从未提交的私有字节独立证明运行时事实。
9. Tag 发布把 `release-candidate.json` 作为独立的第六个长期 Package/Release 资产，并在
   Release 描述记录 candidateId 与清单原始字节 SHA-256。清单不得写入自身所绑定的
   `SHA256SUMS`，避免摘要递归；发布器只管理固定资产同名链接，保留人工 advisory、SBOM、
   签名等未知链接。

## 后果

- 候选身份成为可传递、可验证的单一工件；CI Job 和人工 runbook 不再分别解释摘要集合。
- `ReleaseCandidate` 是证据链的身份，不是签名、SBOM、SLSA provenance 或人类 Approval。
- `HUMAN_REVIEWED_PRIVATE_EVIDENCE` 明确信任边界：运行时真实性来自受控维护窗口中的人类执行与
  reviewer 对私有原件的复核；仓库门禁只能证明所提交 attestation 的完整结构与一致绑定。若要
  让机器独立验证运行时事实，必须把可验证原件扩入 E 的受控边界，或引入不可变证据存储与签名身份。
- CI artifact 过期后，最终清单仍可从对应 GitLab Release 取回并以描述中的独立 SHA-256
  校验；这仍只提供完整性和候选绑定，不提供来源签名。
- v0.1.3 可以在不混入新产品功能的情况下重新获得发布资格；如果真实验收失败，版本继续阻塞，
  不得通过修改 catalog 汇总或复用历史 test-auto 结果绕过。
- 后续版本升级只修改一个版本 seam，但仍须同步 release note、真实候选证据和 Tag；
  `RELEASE_VERSION` 本身不能替代这些门禁。
