# upmctl v0.1.2

> **资格撤回通知（2026-08-25）**：`upmctl-v0.1.2` 的 Tag、GitLab Release 和 Registry
> 资产已经发布且保持不可变，但该版本是在旧的组级证据门禁下发布。v0.1.0/v0.1.1 退役后，
> 当前逐 case 门禁把 G4-001/002/003、G5-001/002/003/004 与 G6-001/002/004 判定为
> `PENDING_AUTHORIZED_E2E`，因此 v0.1.2
> 目前是“已发布但不具备当前发布资格”，不得作为新的生产安装或升级基线。不要移动或复用
> Tag，也不要覆盖 Registry 资产；修正后的证据和发布链转入 v0.1.3。

`upmctl-v0.1.2` 是面向新宿主机交付可靠性和中断恢复安全性的维护版本，不重构 Vagrant
或 Kubespray。本版本把宿主机 bootstrap 脚本作为可校验的 companion 制品正式交付，
并以向后兼容的方式扩展内部 `upmctl.upm.io/v1alpha1` Plan/Operation 工件，使普通
`node.remove` 能在严格限定的本地 topology publication 崩溃点安全续接，并使新
`node.add` 在进入 Kubespray 前强制完成可审计的 Guest Baseline。

## 本版本变更

- `vagrant-libvirt` 插件安装遇到瞬态失败时最多尝试 3 次，失败后依次等待 5 秒、
  10 秒；第三次失败仍返回非零状态。
- pyenv installer 不再只相信上游脚本退出码；它会同时校验 `pyenv`、
  `pyenv-update` 和 `pyenv-virtualenv` 三个可执行文件。残缺安装会被清理后重试，
  不会误报成功。
- Rocky/RHEL 9 的 Python libvirt 依赖修正为发行版实际提供的 `python3-libvirt`，避免 fresh
  bootstrap 在创建 VM 前因不存在的 `libvirt-python3` 包失败。
- `cluster.deploy` 不再依赖 clean mutation `PATH` 发现 bootstrap 安装在用户 pyenv 中的
  Ansible。upmctl 会解析并校验 canonical `ansible-playbook`，把其摘要写入不可变
  Operation execution binding，再通过专用 allowlist 环境字段显式交给 Vagrant host
  provisioner；固定命令、受信 `PATH` 和 legacy 直接 Vagrant 行为保持不变。
- 每次只读 Kubernetes Node inventory 观察增加固定 30 秒子超时。Apply 保留 admission、
  Claim 及每个 workflow step 前后的全部 fresh observation，不缓存或删减安全边界；失败或
  已销毁集群的 API 不可达时不再让每次查询消耗整个父 Operation 超时。
- Guest Baseline 的 10 分钟后置条件总 deadline 现在覆盖第一次及后续所有只读探针；底层
  30 分钟单命令预算不能再绕过 Operation 的总收敛窗口。
- `node.add` 在 Vagrant 创建 VM 后继续沿用调用方 context 观察并绑定新身份；取消信号在
  Managed State 原子替换前再次校验，取消后的 Apply 不再发布新增节点状态。
- 固定 cluster start/restart 在启动下一台 VM 前，必须证明当前目标节点的 Node、CNI 和关键
  DaemonSet 健康；普通业务 Pod 的 Pending/Failed 留给最终 full verify，不再扩大逐节点启动
  阻断范围。恢复路径使用相同判定，已持久化成功的 Vagrant receipt 仍不得重放。
- bootstrap Vagrantfile 将 guest 优雅关机窗口固定为 180 秒，为 kubelet 的 60 秒 graceful
  node shutdown 和 systemd/containerd 收尾保留余量；guest provisioning 同时明确将硬件时钟
  设为 UTC，并继续把系统时区配置为 `Asia/Shanghai`，与 libvirt UTC RTC 契约保持一致。
- 新生成的 R3 `node.add` 从旧R2四步升级为固定五步：
  `VAGRANT_UP_NO_PROVISION -> VAGRANT_GUEST_BASELINE -> KUBESPRAY_FACTS ->
  KUBESPRAY_SCALE -> VERIFY_NODE_ADD`。Guest Baseline 只选择
  `upmctl-rocky-network`、配置要求VG时的`upmctl-safe-storage-vg`、
  `upmctl-disable-swap`、`upmctl-disable-firewalld`、`upmctl-set-rtc-utc`和
  `upmctl-set-timezone`，不运行泛化`shell`或`ansible` provisioner。配置要求VG时，在任何
  baseline mutation前把稳定QEMU by-id allowlist、数量、逐字节容量及root/mount/signature/
  PV/VG状态作为digest绑定证据写入journal；脚本只对同一精确设备数组执行
  `pvcreate`/`vgcreate`，不扫描其他非root磁盘、不force/wipe/复用VG。随后独立只读探针证明
  typed 时区、`LocalRTC=no`、NTP/chronyd、swap、firewalld 和配置要求的数据盘 VG。前置、
  命令或后置结构化证据不完整时仍以
  `PARTIAL/MAY_HAVE_STARTED` 终止，facts/scale 不会开始。
- bootstrap 在任何可能修改宿主机的检查前验证运行身份和 sudo：完整流程拒绝 root
  操作者，密码型 sudo 缺少控制 TTY 时给出明确错误；普通用户的 Vagrant、pyenv、
  Kubeconfig 和工作区所有权不会被 root 上下文污染。
- 部署、使用和故障排除手册明确接管后的声明式配置门禁：`environment adopt`只建立环境
  身份，管理员还必须评审并发布与legacy `config.rb`一致的
  `.upmctl/environment-config.json`；手册同时将Approval、fresh READY和Apply范围与已开放的
  VM、固定cluster和连续尾Worker node workflow保持一致。
- `pyenv update` 和 Python 3.12.11 安装分别执行同样的三次有界重试与 5/10 秒退避，
  重试耗尽后保持 fail-closed。
- 发布资产新增 Linux amd64 bootstrap companion archive，绑定
  `libvirt_kubespray_setup.sh`、`Vagrantfile`、网络模板、`upm_setup.sh` 和运维文档；
  该 archive 与三个 upmctl 平台包一起进入顶层 `SHA256SUMS`、manifest、release
  smoke、GitLab Generic Package Registry 和 GitLab Release 校验。
- bootstrap 执行时，网络模板、工作区 `Vagrantfile` 和工作区 `upm_setup.sh` 固定取自
  已校验 companion；clone/update 的远端仓库只提供 Kubespray 基础代码，不能用其中
  的同名文件静默替换随包资产。
- Plan schema 新增恢复动作及其窄化绑定字段，Operation journal 新增 topology publication
  fencing 证据、`NODE_ADD_GUEST_BASELINE` 命令前的结构化 `storagePrecondition` 以及命令后的
  `guestBaseline` 观察。配置要求VG时缺失、重复、不完整或不匹配的storage witness均不能完成
  baseline；配置未要求VG时出现该witness同样拒绝。旧四步
  `node.add` Operation 仍可读取，但缺少 Guest Baseline 的历史 Operation 不能作为新契约通过
  证据，也不能被重放；新二进制只创建五步 Operation。升级前未 Claim 的旧四步 Plan 必须
  从当前现场重新生成并重新 Approval。
- 普通 `node.remove` 在已持久化成功 VM destroy receipt 后，如进程在四文件本地发布期间
  崩溃，重复执行同一已 Claim Plan 可续接同一 Operation/attempt。该能力不开放通用
  resume，不创建新 Claim，不重放 Vagrant、Kubespray、Ansible 或 kubectl mutation，
  任一 Plan/Approval/Claim/Operation/fencing/manifest/非发布文件绑定漂移都会 fail-closed。

## 测试证据边界

仓库内故障注入测试会确定性覆盖四个组件的“首次失败、后续成功”和“重试耗尽”路径；
这证明重试控制流，但不能伪称真实公网中断。正式发布还必须把最终候选 commit、Linux
amd64 upmctl archive、bootstrap companion archive、192.168.20.91 的 Rocky Linux 9
真实 bootstrap/集群验收，以及成功 Tag Pipeline 绑定到同一份脱敏测试记录。
绑定必须使用两个完整 archive 在顶层 `SHA256SUMS` 中的摘要，而不是解包后的 upmctl
二进制摘要；evaluator 还会重新计算 archive 实际字节摘要。平台archive采用显式交付
allowlist并排除整个`upmctl/doc`，因此release catalog和历史test run不会反向改变已测
制品。发布按`R(runtime source) -> E(evidence-only) -> Tag(E)`收口：本版本 release note
必须在 R 定稿，真实验收绑定 R 的 archive，E 只提交 canonical catalog 和 catalog 指向的
test-run，Tag Pipeline仍以R的commit和epoch重建同字节制品。

正式 `--require-complete` 门禁除校验 G0..G8 的组级汇总外，还会逐项校验当前
canonical catalog。case 的显式状态优先于组默认状态；新增或仍处于
`PENDING_AUTHORIZED_E2E`、`IMPLEMENTED_NOT_REAL_E2E`、`PARTIAL_REAL_E2E`、
`NOT_SUPPORTED` 的 case 会阻断发布，所有 destructive case 必须逐项达到
`VERIFIED_REAL_E2E`，并声明实际 `approvalEvidenceMode=human-local-tty`。test-auto 真实环境
功能证据不能提升破坏性案例。历史 test-run 的组级 PASS 因而不能覆盖当前版本新增的验收缺口。

2026-08-24 的 Linux amd64 候选已在 `192.168.20.91` 完成五步 `node.add`、node.remove、
cluster lifecycle 和 publication checkpoint 功能闭环，但其破坏性套件使用 `upmctl_test`
的 test-auto Approval，只能保留为功能证据。重新发布仍须用修复后候选和人类控制 TTY
完成授权验收。发布 PASS 必须保存新候选的 Plan/Approval/ApplyResult/Operation journal、
`guestBaseline.complete=true` 全字段、VM/Node 身份、CNI/关键 DaemonSet、verify/report，
并在同一维护窗口内通过受控 node.remove 恢复基线。若启用VG，还必须保存命名provisioner
之前的`STORAGE_PRECONDITION` / `storagePrecondition.complete=true`全字段，并证明allowlist
数量、容量、设备安全属性和typed配置一致。

## 平台与供应链边界

- Linux amd64 upmctl archive 和 bootstrap companion 是 Rocky Linux 9 真实 E2E 的
  发布候选。
- Darwin arm64 与 Linux arm64 upmctl archive 仅经过可复现构建和包结构校验，仍属于
  `experimental-build-only`。
- 本版本延续首发约束，不提供制品签名、SBOM 或 SLSA provenance。`SHA256SUMS` 只提供
  传输完整性和不可变资产绑定，不能替代来源签名。

## 兼容与升级

- v0.1.0/v0.1.1 已退役，不再作为受支持的直接升级来源；遗留部署必须按当前部署手册
  重新校验配置、workspace 和制品摘要后执行受控替换。
- bootstrap companion 不是 upmctl 二进制安装器；管理员应先校验顶层和包内
  `SHA256SUMS`，在专用 Rocky/RHEL 9 x86_64 宿主机解包后按随包文档运行。
- 已有 workspace、环境接管、Approval、fresh Preflight 和 verify/report 语义保持不变；
  Plan/Operation 增加上述兼容读取字段与严格限定的已 Claim 续接行为。旧四步 node.add
  Operation 只保证历史可读；旧 Plan/Approval 不获得新五步执行语义。
