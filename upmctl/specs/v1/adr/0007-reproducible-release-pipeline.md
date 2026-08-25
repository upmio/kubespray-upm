# ADR 0007：可复现工具链与 GitLab Release 自动交付

## 状态

已接受（v0.1.0 发布后生效；2026-08-25 为 v0.1.3 修订工具链版本；不回写已发布版本）。

## 背景

v0.1.0 的候选包由 CI 生成，但 Release 资产曾需要人工补录；同时本机和 CI 的 Go patch
版本可能不同，导致相同源码的 archive 字节不一致。发布资产需要长期稳定 URL，不能依赖短期
CI artifact 保留期。

## 决策

1. `upmctl/.go-version` 和 `upmctl/go.mod` 的 `toolchain` 固定发布工具链为同一个精确版本；
   v0.1.3 的发布工具链为 Go `1.26.7`。
   所有 CI Job 先运行 `scripts/check-go-toolchain.sh`，`make release` 也强制执行同一门禁；
   `go 1.24.0` 仍表示最低语言/模块兼容版本。所有名为 `linux_amd64` 的正式制品和测试
   二进制同时固定 `GOAMD64=v1`，不得继承构建主机的微架构级别；该文件名因此始终表示
   Go 支持的通用 amd64 基线，而不是仅适用于 Runner CPU 的 v2/v3/v4 变体。
2. `release-candidate` 生成并验证三个upmctl平台archive，以及一个Linux amd64
   `kubespray-upm-bootstrap_<version>_linux_amd64.tar.gz` companion archive；后者把宿主机
   bootstrap脚本、Vagrantfile、网络模板、运维文档和回归入口作为正式资产交付。仅匹配
   `upmctl-v<semver>` 的 Tag 进入 `gitlab-release`。
3. `gitlab-release` 使用短生命周期 `CI_JOB_TOKEN` 将 archive 和外层 `SHA256SUMS` 上传到
   Generic Package Registry，再通过 Releases API 创建或更新资产链接。重跑同一 Tag 采用
   同名覆盖链接、保留已有描述的幂等 reconcile，不写入个人 Token。
4. CI artifact 仅作为 Pipeline 内传递介质，Release 链接指向 Package Registry；真实环境验收
   和人工批准仍是发布认证门禁，Release 自动化不授予 Apply 权限。
5. 正式 release binding 必须分别记录 Linux amd64 upmctl archive 和 bootstrap companion
   archive 的 version、SHA-256 与 source commit，并把这些字段与同一候选目录的顶层
   `SHA256SUMS` 及 archive 实际字节摘要交叉验证。解包后二进制摘要不能替代 archive 摘要。
   平台 archive 只打包`upmctl/docs`中的显式交付 allowlist，整个`upmctl/doc`证据目录均不
   打包，且 release gate 的`releaseInputPaths`同样排除该目录。发布采用`R(runtime source)
   -> E(evidence-only) -> Tag(E)`：R构建并接受真实验收，E只写入`upmctl/doc`证据；Tag
   Pipeline以R的version、commit和epoch重建并验证同字节archive，从而消除证据自引用。

## v0.1.3 修订（2026-08-25）

本 ADR 最初将工具链固定为 Go `1.26.5`。v0.1.3 的真实候选和 evidence-only 提交尚未产生前，
Go `1.26.6` 已发布安全修复，Go `1.26.7` 又修复了 `net/http`；因此发布输入整体更新为精确的
Go `1.26.7`。该修订不放宽精确版本门禁，也不改变最低语言/模块兼容版本。旧版本发布记录继续
保留其实际使用的 Go `1.26.5`，不得回写。

## 后果

- 同一源码、版本、commit、构建时间、Go 工具链和目标平台会得到可复现的发布输入；升级工具链
  或 amd64 微架构基线必须显式修改 `.go-version`、`go.mod`、构建脚本、文档并重新验证。
- GitLab 项目必须允许 Job Token 写入 Package Registry，并保护 `upmctl-v*` Tag。
- 已有 v0.1.0 的手工资产保持不变；后续 Tag 自动拥有长期资产链接。
- bootstrap companion 与upmctl平台包绑定同一版本和commit，但只声明Linux amd64
  Rocky/RHEL 9候选资格；它不把Darwin或Linux arm64提升为真实环境认证平台。
- bootstrap 的 clone/update 工作区只提供 Kubespray 基础代码；网络模板、工作区
  `Vagrantfile` 和工作区 `upm_setup.sh` 从已校验 companion 安装，不能从远端分支中的
  同名文件读取。
- release binding 的`releaseInputPaths`覆盖upmctl Go runtime、CI、构建/打包脚本、交付
  手册与Skill、bootstrap companion builder的全部实际源文件和根LICENSE；任一输入在
  真实验收后变化都要求重新生成并验证制品。
- `upmctl/doc`只保存发布判定输入，不随平台archive分发；面向管理员的手册仍从
  `upmctl/docs`精确allowlist进入每个平台包。
