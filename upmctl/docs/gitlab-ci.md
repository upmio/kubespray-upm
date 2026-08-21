# GitLab CI 运维说明

本项目的 GitLab CI 负责验证、打包、部署候选制品并在测试主机执行只读 CD 验收。GitLab 项目配置将 CI 配置路径指向
`.gitlab/ci/dispatcher.yml`；dispatcher 先运行仓库 bootstrap 检查，并在分支包含 `upmctl/go.mod` 时条件包含
`/upmctl/ci/gitlab-ci.yml`。仓库根目录的 Kubespray 上游 `.gitlab-ci.yml` 不是该项目流水线入口，因而不会执行其
`ffci`/Vagrant 流水线。这样可以在不改写上游目录结构的前提下，让 `upmctl` 的代码、规格、Skill 和制品独立交付。

## Runner 安全边界

- 使用专用的非 root Shell Runner，标签为 `upmctl-test`，并将 `concurrent` 设置为 `1`。
- Runner 不加入 Docker socket，不使用 privileged executor，不以 GitLab 实例管理员身份运行。
- 普通验证 Job 只运行 Go 单测、race、vet、契约审计、交付脚本 fixture 和交叉构建；所有 Job
  先执行 `scripts/check-go-toolchain.sh`，要求 Runner 使用仓库 `.go-version` 声明的 Go `1.26.5`。
- `deploy-test-artifact` 是默认分支或 Tag 上的受保护手动 Job。它把 Linux amd64 候选二进制复制到
  `/var/lib/upmctl/ci/releases/<commit>/<pipeline>/`，校验 SHA-256、版本、commit 和平台；绝不覆盖
  `/usr/local/bin/upmctl`，也不写入受管工作区。
- `cd-real-environment` 是受保护的手动 Job，消费上一个 Job 的候选制品，在设置受保护变量后执行
  `cd-real-environment.sh`。它对 Vagrant/libvirt/Kubernetes 做只读观察，比较前后快照，并保存每个命令
  的 stdout/stderr、运行日志和证据摘要；不会执行 `environment adopt`、Approval grant/revoke、Apply、
  `vm start/stop/restart` 或任何底层变更。
- 真实变更型 E2E 默认不接入非交互 CI。发布结论中的破坏性 E2E 必须使用正常候选制品，并由人类在本地控制 TTY
  完成 reason/challenge、fresh Preflight 和 Approval；`--test-auto` 证据只能作为故障注入或执行器回归的补充，
  不能替代人类 TTY 证据，也不能把 release catalog 中的待验收案例提升为 `PASS`。若需要在一次性、隔离的测试窗口中运行补充型变更回归，必须另建
  受保护的手动 Job，使用 `make build-linux-amd64-test` 生成带 `upmctl_test` 标签的候选制品，并只在
  同时设置 `UPMCTL_TEST_AUTO_APPROVAL=1`、精确 `UPMCTL_TEST_ENVIRONMENT_ID` 和私有 `--log-file` 时调用
  `approval grant --test-auto`。该 Job 必须保存 stdout、runtime.jsonl、Approval/Plan/Operation journal，
  并将 `resource_group` 锁定到专用测试环境；该结果始终标记为 supplemental，生产、普通构建和正式发布验收仍要求人类直接控制 TTY。
- `gitlab-release` 只在匹配 `upmctl-v<semver>` 的 Tag 上自动运行。它消费同一 Pipeline 的
  `release-candidate` artifact，先校验外层 `SHA256SUMS`，再将三个upmctl平台包、一个
  Linux amd64 bootstrap companion包和 `SHA256SUMS`
  上传到 GitLab Generic Package Registry，最后通过 `CI_JOB_TOKEN` 创建或幂等补齐对应
  GitLab Release 的资产链接。它显式等待全部 verify Job，且对 Registry 中已有的
  同名资产重新计算 SHA-256；不覆盖已有 Release 描述，只在内容一致时幂等补齐链接。
  发布前还会获取 GitLab 默认分支并验证 Tag commit 是其祖先，禁止从未合并的 feature
  commit 直接创建正式 Release。
- verify阶段的`release-gate-status`只做catalog/source结构预检；package阶段的
  `release-artifact-gate`才要求 G0..G8 完整且分别处于明确的 release-complete 状态，并校验
  `realEvidence.releaseBinding.testedArtifacts` 中 Linux amd64 upmctl archive 与 bootstrap
  companion archive 各自的版本、SHA-256、source commit 和真实 E2E 记录。完整检查必须
  通过 `--checksums` 提供同一候选目录的顶层 `SHA256SUMS`；evaluator 会同时计算 archive
  实际字节摘要，不能用解包后的二进制 SHA-256 替代。`--require-complete` 同时逐项读取
  当前 canonical catalog；组级 `latestRun.groupStatus` 即使仍为 PASS，也不能掩盖新增、待授权
  或仅实现但未真实验收的 case。每个 case 必须进入允许的终态，且每个 destructive case
  必须有 `VERIFIED_REAL_E2E`。Tag 所在证据提交 E 必须与已测
  runtime 提交 R 不同，且 R 必须是 E 的祖先。当前版本 release note 必须在 R 定稿；R..E
  只允许修改 canonical catalog 和 catalog 明确指向的单个 test-run。任何其他路径都直接阻断，其中包括
  `.go-version`、`go.mod`、`go.sum`、`cmd/`、`internal/`、`vendor/`，bootstrap builder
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
6. `UPMCTL_VAGRANT_HOME`：可选保护变量，默认 `/var/lib/upmctl/ci/vagrant-home`；指向 Runner 可读写的 Vagrant 插件上下文。
7. `UPMCTL_TEST_NODE`：可选保护变量，默认 `k8s-3`；只填写 `k8s-1` 至 `k8s-8`。
8. 允许的构建来源为项目分支和 Merge Request；不要把密码、kubeconfig、SSH 私钥或 Approval
   challenge 放入 CI 变量。

## Job 说明

| Job | 触发 | 作用 |
| --- | --- | --- |
| `go-test` | 分支/MR | 全量 Go 单测 |
| `go-race` | 分支/MR | race 检查 |
| `go-vet` | 分支/MR | 静态检查 |
| `cli-contract` | 分支/MR | 构建后执行离线 CLI 契约审计 |
| `delivery-fixtures` | 分支/MR | 测试验证脚本 fixture 与正式发布 DAG 门禁 |
| `skill-static-contract` | 分支/MR | Skill 文件结构和 front matter 门禁 |
| `build-linux-amd64` | 分支/MR | Linux amd64 可执行文件冒烟 |
| `build-linux-amd64-test` | 仅隔离补充测试 Job | 带 `upmctl_test` 标签、不可用于生产或正式发布验收的自动批准候选制品 |
| `release-candidate` | 分支/MR/Tag | 可复现的三个upmctl平台包、Linux amd64 bootstrap companion和校验和 |
| `release-evidence-candidate` | 受保护分支的手动 Web Pipeline | 从运行输入提交 R 构建供真实 E2E 使用的精确 0.1.2 候选 |
| `release-artifact-gate` | 正式 Tag | 比对 catalog/testRun、顶层 SHA256SUMS 和两份 Linux amd64 archive 实际字节 |
| `gitlab-release` | `upmctl-v<semver>` Tag | 上传长期制品并创建/同步 GitLab Release |
| `deploy-test-artifact` | 默认分支/Tag，手动 | 部署并校验版本化 Linux amd64 候选制品，产生 dotenv 路径 |
| `cd-real-environment` | 默认分支/Tag，手动 | 用候选制品执行真实测试主机只读验收，保存完整报告 |

`release-candidate` 的 Tag 版本优先使用 `upmctl-v<version>` 或 `upmctl-<version>`；普通分支使用
`0.1.2-ci.<pipeline IID>`。正式发布仍须从已审核的干净提交创建 Tag，并由人类签署真实环境验收报告。

正式 Tag Pipeline 成功后，可从项目 Releases 页面取得长期资产。资产实际存储在 Generic
Package Registry 的 `upmctl/<version>/` 路径，Release 只保存其稳定链接；因此不依赖 30 天
CI artifact 保留期。项目必须允许 Job Token 写入 Package Registry，并保护 `upmctl-v*` Tag。
不要在 CI 变量中配置个人 Access Token；`gitlab-release` 只使用短生命周期的 `CI_JOB_TOKEN`。

## 常用排查

- Pipeline `pending`：确认 Runner 在线、标签完全匹配 `upmctl-test`，并确认 Runner 没有被锁定到其他项目。
- `check-go-toolchain.sh` 失败：在 Runner 主机安装并选择仓库 `.go-version` 中声明的 Go `1.26.5`；
  不要通过关闭 `GOTOOLCHAIN=local` 或下载未审计二进制绕过门禁。
- `gitlab-release` 失败：先检查同一 Pipeline 的 `release-candidate` artifact、外层
  `SHA256SUMS`、Job Token 对 Generic Package Registry/Release API 的权限，以及 Tag 是否受保护；
  不要手工把临时 CI artifact 链接写进 Release。
- `deploy-test-artifact` 未出现：确认当前是默认分支或 Tag，并检查 Runner 对 `/var/lib/upmctl/ci` 有写权限。
- `cd-real-environment` 未出现：确认当前是默认分支或 Tag、Runner 的默认镜像可读，并确认上一个部署 Job 的 dotenv artifact 可用。
- CD 报告为 `BLOCKED`：查看 `coverage/validation-report.md` 和 `dependencies.txt`；这表示环境前提不足，不是把阻塞改写成 PASS。
- 只读 Job 返回 `BLOCKED`：查看 `validation-report.md` 和 `dependencies.txt`；这表示环境前提不足，不是把
  阻塞改写成 PASS。
- 任何 Job 输出密码、kubeconfig、私钥、Approval reason/challenge：立即停止流水线并按凭据泄露流程处理。

CI 日志和报告不替代 `.upmctl/operations/` Operation journal，也不授予执行权限。发布时应保留
Pipeline ID、提交 SHA、候选制品 SHA-256 和独立验收报告目录。
