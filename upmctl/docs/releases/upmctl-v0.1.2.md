# upmctl v0.1.2

`upmctl-v0.1.2` 是面向新宿主机交付可靠性的维护版本，不改变 CLI 业务命令、
`upmctl.upm.io/v1alpha1` API 契约、Approval/Apply 安全边界，也不重构 Vagrant 或
Kubespray。本版本把宿主机 bootstrap 脚本作为可校验的 companion 制品正式交付。

## 本版本变更

- `vagrant-libvirt` 插件安装遇到瞬态失败时最多尝试 3 次，失败后依次等待 5 秒、
  10 秒；第三次失败仍返回非零状态。
- pyenv installer 不再只相信上游脚本退出码；它会同时校验 `pyenv`、
  `pyenv-update` 和 `pyenv-virtualenv` 三个可执行文件。残缺安装会被清理后重试，
  不会误报成功。
- `pyenv update` 和 Python 3.12.11 安装分别执行同样的三次有界重试与 5/10 秒退避，
  重试耗尽后保持 fail-closed。
- 发布资产新增 Linux amd64 bootstrap companion archive，绑定
  `libvirt_kubespray_setup.sh`、`Vagrantfile`、网络模板、`upm_setup.sh` 和运维文档；
  该 archive 与三个 upmctl 平台包一起进入顶层 `SHA256SUMS`、manifest、release
  smoke、GitLab Generic Package Registry 和 GitLab Release 校验。

## 测试证据边界

仓库内故障注入测试会确定性覆盖四个组件的“首次失败、后续成功”和“重试耗尽”路径；
这证明重试控制流，但不能伪称真实公网中断。正式发布还必须把最终候选 commit、Linux
amd64 upmctl archive、bootstrap companion archive、192.168.20.91 的 Rocky Linux 9
真实 bootstrap/集群验收，以及成功 Tag Pipeline 绑定到同一份脱敏测试记录。
绑定必须使用两个完整 archive 在顶层 `SHA256SUMS` 中的摘要，而不是解包后的 upmctl
二进制摘要；evaluator 还会重新计算 archive 实际字节摘要。平台archive采用显式交付
allowlist并排除整个`upmctl/doc`，因此release catalog和历史test run不会反向改变已测
制品。发布按`R(runtime source) -> E(evidence-only) -> Tag(E)`收口：真实验收绑定R的
archive，E只提交canonical catalog、catalog指向的test-run和本版本release note，Tag
Pipeline仍以R的commit和epoch重建同字节制品。

## 平台与供应链边界

- Linux amd64 upmctl archive 和 bootstrap companion 是 Rocky Linux 9 真实 E2E 的
  发布候选。
- Darwin arm64 与 Linux arm64 upmctl archive 仅经过可复现构建和包结构校验，仍属于
  `experimental-build-only`。
- 本版本延续首发约束，不提供制品签名、SBOM 或 SLSA provenance。`SHA256SUMS` 只提供
  传输完整性和不可变资产绑定，不能替代来源签名。

## 兼容与升级

- upmctl 可按部署手册使用 `install.sh --replace` 从 v0.1.1 升级。
- bootstrap companion 不是 upmctl 二进制安装器；管理员应先校验顶层和包内
  `SHA256SUMS`，在专用 Rocky/RHEL 9 x86_64 宿主机解包后按随包文档运行。
- 已有 workspace、环境接管、Plan、Approval、fresh Preflight、Apply、Operation journal
  和 verify/report 语义保持不变。
