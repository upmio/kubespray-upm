# GitLab CI 运维说明

本项目的 GitLab CI 负责验证、打包、部署候选制品并在测试主机执行只读 CD 验收。GitLab 项目配置将 CI 配置路径指向
`.gitlab/ci/dispatcher.yml`；dispatcher 先运行仓库 bootstrap 检查，并在分支包含 `upmctl/go.mod` 时条件包含
`/upmctl/ci/gitlab-ci.yml`。仓库根目录的 Kubespray 上游 `.gitlab-ci.yml` 不是该项目流水线入口，因而不会执行其
`ffci`/Vagrant 流水线。这样可以在不改写上游目录结构的前提下，让 `upmctl` 的代码、规格、Skill 和制品独立交付。

## Runner 安全边界

- 使用专用的非 root Shell Runner，标签为 `upmctl-test`，并将 `concurrent` 设置为 `1`。
- Runner 不加入 Docker socket，不使用 privileged executor，不以 GitLab 实例管理员身份运行。
- 普通验证 Job 只运行 Go 单测、race、vet、`fmt-check`、契约审计、交付脚本 fixture 和交叉构建；所有 Job
  先执行 `scripts/check-go-toolchain.sh`，要求 Runner 使用仓库 `.go-version` 声明的 Go `1.26.7`；
  正式 CI 同时清除仅供 fixture 使用的 `UPMCTL_VALIDATOR` override。
- `deploy-test-artifact` 是默认分支或 Tag 上的受保护手动 Job；在正式 Tag Pipeline 中它是
  `gitlab-release` 的阻塞门禁。它把 Linux amd64 候选二进制复制到
  `/var/lib/upmctl/ci/releases/<commit>/<pipeline>/`，校验 SHA-256、版本、commit、平台、
  `candidateId` 和顶层校验和身份，并同时产生 `deployment.json` 和仅供诊断的 dotenv；绝不覆盖
  `/usr/local/bin/upmctl`，也不写入受管工作区。
- `cd-real-environment` 是受保护的手动 Job，消费上一个 Job 的候选制品，在设置受保护变量后执行
  `cd-real-environment.sh`。它对 Vagrant/libvirt/Kubernetes 做只读观察，比较前后快照，并保存每个命令
  的 stdout/stderr、运行日志和证据摘要；不会执行 `environment adopt`、Approval grant/revoke、Apply、
  `vm start/stop/restart` 或任何底层变更。开始观察前会重新计算部署二进制 SHA-256，并核对候选清单声明的
  `candidateId` 与顶层校验和身份，防止两个人工 Job 之间的 staged binary 被替换。CD 不把 dotenv 注入值当作权威：它直接下载
  `release-candidate.json`、`SHA256SUMS` 和部署 Job 的 `deployment.json`，拒绝重复 JSON key 或额外/缺失字段，逐项核对
  candidate、commit、version、checksums、pipeline 和固定部署路径，并对实际可执行文件重新计算 SHA-256；高优先级 Pipeline variable
  即使与同名 dotenv 变量冲突也不会参与这些判定。正式 Tag 上未启动该 Job、返回 `BLOCKED` 或执行失败时，
  Pipeline 都不会进入外部发布。
- v0.1.3 纠正发布使用独立的 `release-evidence-candidate ->
  deploy-release-evidence-candidate -> cd-release-evidence-environment` 链。它只在受保护默认分支的
  Web Pipeline 中手工开放，使用 `release-candidate.json` 绑定并验证精确候选，部署到独立的
  `UPMCTL_RELEASE_EVIDENCE_DEPLOYMENT_ROOT`；只读 Job 不创建 Approval 或执行 Apply。该链用于发布时必须
  得到 `PASS`；`BLOCKED` 只说明前置环境不足，不能作为 v0.1.3 发布证据继续推进。该 Web Pipeline
  显式排除普通 `deploy-test-artifact` / `cd-real-environment`，不会因第二套未启动的手动 Job 保持阻塞。
- 真实变更型 E2E 默认不接入非交互 CI。发布结论中的破坏性 E2E 必须使用正常候选制品，并由人类在本地控制 TTY
  完成 reason/challenge、fresh Preflight 和 Approval；`--test-auto` 证据只能作为故障注入或执行器回归的补充，
  不能替代人类 TTY 证据，也不能把 release catalog 中的待验收案例提升为 `PASS`。若需要在一次性、隔离的测试窗口中运行补充型变更回归，必须另建
  受保护的手动 Job，使用 `make build-linux-amd64-test` 生成带 `upmctl_test` 标签的候选制品，并只在
  同时设置 `UPMCTL_TEST_AUTO_APPROVAL=1`、精确 `UPMCTL_TEST_ENVIRONMENT_ID` 和私有 `--log-file` 时调用
  `approval grant --test-auto`。该 Job 必须保存 stdout、runtime.jsonl、Approval/Plan/Operation journal，
  并将 `resource_group` 锁定到专用测试环境；该结果始终标记为 supplemental，生产、普通构建和正式发布验收仍要求人类直接控制 TTY。
- `gitlab-release` 只在匹配 `upmctl-v<semver>`、`CI_COMMIT_REF_PROTECTED=true` 的 Tag push Pipeline 上自动运行；Web、API、schedule、
  parent/child 或非保护 Tag Pipeline 即使 Tag 名匹配也不会发布。它消费同一 Pipeline 的
  `release-candidate` artifact，先校验 `release-candidate.json` 和外层 `SHA256SUMS`，再将三个upmctl平台包、一个
  Linux amd64 bootstrap companion包、`SHA256SUMS` 和 `release-candidate.json`
  上传到 GitLab Generic Package Registry，最后通过 `CI_JOB_TOKEN` 创建或幂等补齐对应
  GitLab Release 的资产链接。它位于 Pipeline 最后一个 stage，显式等待 dispatcher 的
  `bootstrap-shell`、全部 verify Job、
  `release-artifact-gate`、`build-linux-amd64`、阻塞型 `deploy-test-artifact` 和
  `cd-real-environment`；上述任一门禁未运行或未成功时都不会写入 Package Registry 或 Release API。
  对 Registry 中已有的
  同名资产重新计算 SHA-256；不覆盖已有 Release 描述，只在内容一致时幂等补齐工具管理的链接，
  并保留未知的人工 advisory、SBOM 或签名链接。
  发布前还会获取 GitLab 默认分支并验证 Tag commit 是其祖先，禁止从未合并的 feature
  commit 直接创建正式 Release。紧邻第一笔 Package Registry 写入前，Job 会从 `origin` 重新 fetch 远端 Tag 到隔离 ref，要求其仍为
  annotated tag object，同时比较远端/checkout Tag object ID 和 peeled commit；Tag 被移动、换成 lightweight tag 或与当前
  `CI_COMMIT_SHA` 不一致都会 fail-closed。
- verify阶段的`release-gate-status`只做catalog/source结构预检；package阶段的
  `release-artifact-gate`才要求 G0..G8 完整且分别处于明确的 release-complete 状态，并校验
  `realEvidence.releaseBinding` 中的 `candidateId`、`checksumsSha256`，以及 Linux amd64 upmctl archive 与 bootstrap
  companion archive 各自的版本、SHA-256、source commit 和真实 E2E 记录。完整检查必须
  通过 `--checksums` 和 `--candidate-manifest` 提供同一候选目录的顶层 `SHA256SUMS` 与
  `release-candidate.json`；evaluator 会同时计算 archive
  实际字节摘要，不能用解包后的二进制 SHA-256 替代。`--require-complete` 同时逐项读取
  当前 canonical catalog；组级 `latestRun.groupStatus` 即使仍为 PASS，也不能掩盖新增、待授权
  或仅实现但未真实验收的 case。每个 case 必须进入允许的终态，且每个 destructive case
  必须有 `VERIFIED_REAL_E2E`。Tag 所在证据提交 E 必须与已测
  runtime 提交 R 不同，且 E 必须是 R 的单一直接子提交（`E^=R`，不接受 merge 或多提交范围）。当前版本 release note 必须在 R 定稿；R..E
  只允许修改 canonical catalog 和 catalog 明确指向的单个 test-run。任何其他路径都直接阻断，其中包括
  `RELEASE_VERSION`、`.go-version`、`go.mod`、`go.sum`、`cmd/`、`internal/`、`vendor/`，bootstrap builder
  的全部输入（两份 README、Vagrantfile、containerd 模板、两份脚本、network wizard
  测试、vagrant-config）或根 `LICENSE` 任一路径发生变化都会阻断。
- 三个平台archive只携带`upmctl/docs`中的显式交付allowlist，整个`upmctl/doc`均被排除；
  `releaseInputPaths`也不把该证据目录视为runtime source。发布采用`R(runtime source) ->
  E(evidence-only) -> Tag(E)`：在R上定稿 release note、构建并完成真实验收，E只更新上述两项证据路径，随后Tag
  Pipeline以R的version、commit和epoch重建。若R到E出现allowlist内源码变化，或重建
  archive与真实验收绑定的SHA-256不一致，门禁必须fail-closed。

## 项目设置

GitLab 项目管理员应确认以下设置：

1. CI/CD 配置文件路径：`.gitlab/ci/dispatcher.yml`；dispatcher 条件包含 `/upmctl/ci/gitlab-ci.yml`。
2. Runner 标签：`upmctl-test`，只允许运行该项目。
3. 项目可见性：Private。
4. `UPMCTL_TEST_WORKSPACE`：保护变量，值为测试环境中已接管的 workspace 绝对路径；若不设置，192.168.21.95
   的 Runner 使用固定的只读镜像 `/var/lib/upmctl/ci/workspace`。
5. `UPMCTL_TEST_DEPLOYMENT_ROOT`：可选保护变量，默认 `/var/lib/upmctl/ci`；必须是 Runner 专用、可写且非符号链接的目录。
6. `UPMCTL_RELEASE_EVIDENCE_DEPLOYMENT_ROOT`：可选保护变量，默认
   `/var/lib/upmctl/ci/release-evidence`；必须与普通候选部署目录隔离。
7. `UPMCTL_VAGRANT_HOME`：可选保护变量，默认 `/var/lib/upmctl/ci/vagrant-home`；指向 Runner 可读写的 Vagrant 插件上下文。
8. `UPMCTL_TEST_NODE`：可选保护变量，默认 `k8s-3`；只填写 `k8s-1` 至 `k8s-8`。
9. 允许的构建来源为项目分支和 Merge Request；不要把密码、kubeconfig、SSH 私钥或 Approval
   challenge 放入 CI 变量。
10. 保护 `upmctl-v*` Tag，仅允许发布 Maintainer 创建；在实际目标项目发起一次无外发的探针 Pipeline，确认 Tag push 时
    `CI_PIPELINE_SOURCE=push` 且 `CI_COMMIT_REF_PROTECTED=true`，并确认 Web/API 重跑不能进入 `gitlab-release`。
11. Generic Package Registry 对 `upmctl/<version>` 禁止重复 package file，或由实例管理员证明同名文件不可覆盖；同时确认项目/组级
    package protection rule 覆盖 `upmctl`，只有受保护 Tag Job 的 `CI_JOB_TOKEN` 可写。仓库内 publisher 会拒绝远端同名不同摘要，
    但不能替代 GitLab 侧的 duplicate/package protection 配置。
12. 在目标 GitLab 版本上现场验证 `CI_JOB_TOKEN` 对 Generic Package 上传、回读以及 Release API 创建/回读的权限，并检查 Job Token
    allowlist、项目可见性和跨项目访问范围；不要用长期个人 Access Token 放宽权限。
13. 将“最低可覆盖 Pipeline variables 的角色”限制为 Maintainer（可用时直接禁用非必要的 Pipeline variables），保护所有 Runner host
    路径变量。CD 身份门禁不信任同名 dotenv/变量，但 workspace、node 等运维输入仍需受保护。
14. 当前 GitLab 服务若仍只能通过 `http://gitlab-dify.bsgchina.com` 访问，`CI_JOB_TOKEN`、Package 和 Release API 流量缺少 TLS 传输保护，
    这是必须登记、限网并尽快整改的外部风险。切换 HTTPS 前应先在 Runner 上验证证书链、反向代理、Git LFS/Package/API 路径和回调；
    本 CI 配置不会擅自强制 HTTPS，以免在现网端点尚未就绪时造成发布不可用。正式发布授权人必须在变更单中记录所用端点及风险接受/整改状态。

## v0.1.2 远端资格撤回通知

仓库内的 v0.1.2 release note 只能记录治理决定，不会自动改写已经存在的 GitLab Release。该 Release
的描述通知必须由 Maintainer 在变更单下执行一次受控的 append-only 更新：先保存原描述、Tag object ID、
现有资产链接和 Generic Package 摘要，再只在描述末尾追加“当前发布资格已撤回、由 v0.1.3 纠正”的通知。
不得重跑 v0.1.2 发布流水线、移动或重建 Tag、替换 Registry 字节、删除链接或改写原说明。操作后再次记录
上述 object ID、链接和摘要，确认除描述追加外没有远端对象变化，并把变更单和验证结果作为 v0.1.3 发布治理证据。

## Job 说明

| Job | 触发 | 作用 |
| --- | --- | --- |
| `go-test` | 分支/MR | 全量 Go 单测 |
| `go-race` | 分支/MR | race 检查 |
| `go-vet` | 分支/MR | 静态检查 |
| `fmt-check` | 分支/MR | Go 格式门禁 |
| `cli-contract` | 分支/MR | 构建后执行离线 CLI 契约审计 |
| `delivery-fixtures` | 分支/MR | 测试验证脚本 fixture 与正式发布 DAG 门禁 |
| `skill-static-contract` | 分支/MR | Skill 文件结构和 front matter 门禁 |
| `build-linux-amd64` | 分支/MR | Linux amd64 可执行文件冒烟 |
| `build-linux-amd64-test` | 仅隔离补充测试 Job | 带 `upmctl_test` 标签、不可用于生产或正式发布验收的自动批准候选制品 |
| `release-candidate` | 分支/MR/Tag | 可复现的三个upmctl平台包、Linux amd64 bootstrap companion和校验和 |
| `release-evidence-candidate` | 受保护默认分支的手动 Web Pipeline | 从 `RELEASE_VERSION` 和运行输入提交 R 构建精确补证候选、ReleaseCandidate 与隔离 G6-004 测试二进制，并输出 candidate/test-binary 身份 dotenv |
| `release-artifact-gate` | 正式 Tag | 比对 catalog/testRun、顶层 SHA256SUMS 和两份 Linux amd64 archive 实际字节 |
| `gitlab-release` | `upmctl-v<semver>` Tag，所有门禁成功后 | 上传长期制品并创建/同步 GitLab Release |
| `deploy-test-artifact` | 非补证默认分支 Pipeline/Tag，阻塞型手动 | 部署并校验版本化 Linux amd64 候选制品，产生权威`deployment.json`与诊断dotenv；正式 Tag 上阻断发布直到成功 |
| `cd-real-environment` | 非补证默认分支 Pipeline/Tag，阻塞型手动 | 用候选制品执行真实测试主机只读验收，保存完整报告；正式 Tag 上阻断发布直到成功 |
| `deploy-release-evidence-candidate` | 受保护默认分支的手动 Web Pipeline | 只消费精确补证候选，验证 ReleaseCandidate 后部署到隔离目录 |
| `cd-release-evidence-environment` | 受保护默认分支的手动 Web Pipeline | 只消费专用补证部署并执行只读验收，不授予 Approval 或 Apply |

`release-candidate` 的 Tag 版本优先使用 `upmctl-v<version>` 或 `upmctl-<version>`；普通分支使用
`<RELEASE_VERSION>-ci.<pipeline IID>`；当前纠正发布为 `0.1.3-ci.<pipeline IID>`。正式发布仍须从
已审核的干净提交创建 Tag，并由人类签署真实环境验收报告。

正式 Tag push Pipeline 成功后，可从项目 Releases 页面取得包括 `release-candidate.json` 在内的长期资产。资产实际存储在 Generic
Package Registry 的 `upmctl/<version>/` 路径，Release 只保存其稳定链接；因此不依赖 30 天
CI artifact 保留期。项目必须允许 Job Token 写入 Package Registry，并保护 `upmctl-v*` Tag。
不要在 CI 变量中配置个人 Access Token；`gitlab-release` 只使用短生命周期的 `CI_JOB_TOKEN`。

## 常用排查

- Pipeline `pending`：确认 Runner 在线、标签完全匹配 `upmctl-test`，并确认 Runner 没有被锁定到其他项目。
- `check-go-toolchain.sh` 失败：在 Runner 主机安装并选择仓库 `.go-version` 中声明的 Go `1.26.7`；
  不要通过关闭 `GOTOOLCHAIN=local` 或下载未审计二进制绕过门禁。
- `gitlab-release` 失败：先检查同一 Pipeline 的 `release-candidate` artifact、外层
  `SHA256SUMS`、Job Token 对 Generic Package Registry/Release API 的权限，以及 Tag 是否受保护；
  不要手工把临时 CI artifact 链接写进 Release。
- Tag Pipeline 的 `gitlab-release` 尚未开始：先确认 `build-linux-amd64`、
  `release-artifact-gate` 已成功，再由授权人员依次运行阻塞型 `deploy-test-artifact` 和
  `cd-real-environment`。不要跳过或把手动门禁改成 `allow_failure:true`。
- `deploy-test-artifact` 未出现：确认当前是默认分支或 Tag，并检查 Runner 对 `/var/lib/upmctl/ci` 有写权限。
- `cd-real-environment` 未出现：确认当前是默认分支或 Tag、Runner 的默认镜像可读，并确认上一个部署 Job 的 `deployment.json` 以及对应
  candidate Job 的 `release-candidate.json`/`SHA256SUMS` artifact 均可下载；dotenv 只用于诊断，不是 CD 身份来源。
- 补证链未出现：确认是受保护默认分支的 Web Pipeline；三个补证 Job 不在普通 push/MR 或
  非保护分支开放，也不得改接普通 `release-candidate`。
- 只读 Job 返回 `BLOCKED`：查看 `validation-report.md` 和 `dependencies.txt`；这表示环境前提不足，不是把
  阻塞改写成 PASS。发布补证链必须排除前提问题后重跑到 `PASS`。
- 任何 Job 输出密码、kubeconfig、私钥、Approval reason/challenge：立即停止流水线并按凭据泄露流程处理。

CI 日志和报告不替代 `.upmctl/operations/` Operation journal，也不授予执行权限。发布时应保留
Pipeline ID、提交 SHA、候选制品 SHA-256 和独立验收报告目录。
