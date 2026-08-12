# upmctl v0.1.1

`upmctl-v0.1.1` 是首发版本后的交付可靠性补丁，不改变 CLI 业务命令、API 契约或
Vagrant/Kubespray 编排语义。

## 本版本变更

- 将正式发布工具链锁定为 Go 1.26.5，并兼容 Rocky/RHEL 发行版附加的 Go 版本后缀。
- Tag Pipeline 自动校验 `SHA256SUMS`，将三个平台包上传到 GitLab Generic Package Registry，
  并使用短生命周期 `CI_JOB_TOKEN` 创建 GitLab Release。
- 正式 Release 必须等待全部 verify Job 成功；Tag 的手动 CD 直接部署同一
  `release-candidate` 中的 Linux amd64 二进制。
- 重跑同一 Tag 时会校验 Registry 中已有资产的 SHA-256；内容不一致时拒绝复用。
- 修复 Release 包内 CLI 离线审计依赖调用者当前目录的问题；CI 会从非仓库目录执行
  同一审计入口，保证解包后的交付自检可独立运行。

## 兼容与升级

- 支持范围、workspace 布局、Approval 和 Apply 安全边界与 `upmctl-v0.1.0` 一致。
- 可按部署手册使用 `install.sh --replace` 升级；安装器会在原目录保留旧二进制备份。
- 本版本不重构、不内置 Vagrant 或 Kubespray，仍通过受控命令调用现有核心能力。
