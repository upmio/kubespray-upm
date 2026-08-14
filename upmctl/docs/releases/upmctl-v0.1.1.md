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
- `83f23da16314ed6c2ef183f64de07408e5a957bf`：将所有 libvirt 只读观察显式绑定到
  `qemu:///system`，修复非 root 管理员默认落入空的 `qemu:///session`、进而把 5 台
  正常 VM 误报为不可观察的问题；Vagrant、Kubernetes 和 mutation 语义不变。
- `c22f5405720dcc13a41bc7040ec1d768fc77c3f1`：隔离 dispatcher 的 bootstrap Job
  `before_script`，避免被 include 的 upmctl 全局工作目录污染仓库根目录 Shell 校验，并
  增加 dispatcher 防回归测试。
- `e0877856f278736d270e216d76bf1f6f9c76055f`：隔离非生产 composition 的 host
  mutation environment，防止单元测试或注入 Runner 意外继承宿主机代理等进程环境；
  production composition 继续读取受控宿主机 mutation 环境。

## 真实环境验收

提交 `e0877856f...` 构建的候选二进制 SHA-256 为
`af71299f4db527070e9bef455f5bf728b327f0f9eb7ce0fb1fd15c8022b860bd`。它已在
192.168.20.91 的 Rocky Linux 9 x86_64 主机上由非 root 用户完成：

- 对既有 5 节点 Vagrant/libvirt/Kubespray 环境的人类 TTY adopt，资源身份无变化；
- 在未设置 `LIBVIRT_DEFAULT_URI` 时执行 7 条只读命令，得到 5/5 VM、5/5 Node 健康、
  `verify=VERIFIED`、`report complete=true`，无 libvirt unavailable finding；
- 使用人类本地控制 TTY 完成 Plan、Approval、fresh Preflight、Apply 和 Operation，真实
  重启普通 Worker `k8s-3`；Operation 为 `SUCCEEDED`，journal `VALID`（23 条），bootID
  更新而 libvirt UUID、Node UID 和 InternalIP 保持不变，最终集群恢复 5/5 健康。

详细的脱敏记录和远端证据哈希见
[v0.1.1 候选真实验收](../../doc/test-run-192.168.20.91-20260814-v0.1.1-candidate.md)。
该记录绑定源码候选，不替代最终 Tag/archive、成功发布 Pipeline 和人工签署之间的
不可变绑定。

## 平台认证与供应链边界

| 制品平台 | manifest validation tier | v0.1.1 认证状态 |
| --- | --- | --- |
| Linux amd64 | `rocky9-e2e-candidate` | 唯一可进入 Rocky Linux 9 真实 E2E 和最终人工签署的平台 |
| Darwin arm64 | `experimental-build-only` | 仅证明可复现构建/包结构；没有本轮真实环境认证 |
| Linux arm64 | `experimental-build-only` | 仅证明可复现构建/包结构；没有本轮真实环境认证 |

`rocky9-e2e-candidate` 是候选资格，不是 manifest 自证。只有最终 Tag 对应的 Linux amd64
archive SHA-256、成功 Pipeline、测试记录和人工签署完全绑定后，才能宣称正式认证。

v0.1.1 按首发约束不提供制品签名，也不生成 SBOM 或 SLSA provenance。`SHA256SUMS`
只提供传输完整性与制品绑定，不能替代来源签名、组件清单或可验证构建证明；需要这些
供应链保证的环境不得把本版本视为已满足相应合规要求。

## 兼容与升级

- 支持范围、workspace 布局、Approval 和 Apply 安全边界与 `upmctl-v0.1.0` 一致。
- 可按部署手册使用 `install.sh --replace` 升级；安装器会在原目录保留旧二进制备份。
- 本版本不重构、不内置 Vagrant 或 Kubespray，仍通过受控命令调用现有核心能力。
