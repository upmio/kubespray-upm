# GitLab CI 运维说明

本项目的 GitLab CI 只负责验证和打包 `upmctl`。GitLab 项目配置将 CI 配置路径指向
`upmctl/ci/gitlab-ci.yml`，因此不会执行仓库根目录 Kubespray 上游的 `ffci`/Vagrant 流水线。
这样可以在不改写上游目录结构的前提下，让 `upmctl` 的代码、规格、Skill 和制品独立交付。

## Runner 安全边界

- 使用专用的非 root Shell Runner，标签为 `upmctl-test`，并将 `concurrent` 设置为 `1`。
- Runner 不加入 Docker socket，不使用 privileged executor，不以 GitLab 实例管理员身份运行。
- 普通验证 Job 只运行 Go 单测、race、vet、契约审计、交付脚本 fixture 和交叉构建。
- `environment-readonly` 是受保护的手动 Job，只能在设置受保护变量后运行；它只读调用
  `vagrant`、`virsh` 和 `kubectl`，不会执行 `environment adopt`、Approval grant/revoke、
  `apply`、`vm start/stop/restart` 或任何 Kubespray 变更。
- 真实变更型 E2E 不接入非交互 CI。`upmctl` 的高风险操作仍要求人类直接控制 TTY，按审批和
  维护窗口执行。

## 项目设置

GitLab 项目管理员应确认以下设置：

1. CI/CD 配置文件路径：`upmctl/ci/gitlab-ci.yml`。
2. Runner 标签：`upmctl-test`，只允许运行该项目。
3. 项目可见性：Private。
4. `UPMCTL_TEST_WORKSPACE`：保护变量，值为测试环境中已接管的 workspace 绝对路径。
5. `UPMCTL_TEST_NODE`：可选保护变量，默认 `k8s-3`；只填写 `k8s-1` 至 `k8s-8`。
6. 允许的构建来源为项目分支和 Merge Request；不要把密码、kubeconfig、SSH 私钥或 Approval
   challenge 放入 CI 变量。

## Job 说明

| Job | 触发 | 作用 |
| --- | --- | --- |
| `go-test` | 分支/MR | 全量 Go 单测 |
| `go-race` | 分支/MR | race 检查 |
| `go-vet` | 分支/MR | 静态检查 |
| `cli-contract` | 分支/MR | 构建后执行离线 CLI 契约审计 |
| `delivery-fixtures` | 分支/MR | 测试验证脚本的 fixture 回归 |
| `skill-static-contract` | 分支/MR | Skill 文件结构和 front matter 门禁 |
| `build-linux-amd64` | 分支/MR | Linux amd64 可执行文件冒烟 |
| `release-candidate` | 分支/MR/Tag | 可复现多平台候选制品和校验和 |
| `environment-readonly` | 默认分支/Tag，手动 | 测试环境只读验收，保存报告工件 |

`release-candidate` 的 Tag 版本优先使用 `upmctl-v<version>` 或 `upmctl-<version>`；普通分支使用
`0.1.0-ci.<pipeline IID>`。正式发布仍须从已审核的干净提交创建 Tag，并由人类签署真实环境验收报告。

## 常用排查

- Pipeline `pending`：确认 Runner 在线、标签完全匹配 `upmctl-test`，并确认 Runner 没有被锁定到其他项目。
- `go version` 失败或版本低于 1.24：在 Runner 主机安装 Go 1.24+，不要在 Job 中下载未知二进制。
- `environment-readonly` 未出现：确认 `UPMCTL_TEST_WORKSPACE` 已设置为受保护变量，并且当前是默认分支或 Tag。
- 只读 Job 返回 `BLOCKED`：查看 `validation-report.md` 和 `dependencies.txt`；这表示环境前提不足，不是把
  阻塞改写成 PASS。
- 任何 Job 输出密码、kubeconfig、私钥、Approval reason/challenge：立即停止流水线并按凭据泄露流程处理。

CI 日志和报告不替代 `.upmctl/operations/` Operation journal，也不授予执行权限。发布时应保留
Pipeline ID、提交 SHA、候选制品 SHA-256 和独立验收报告目录。
