# M1: Administrator CLI

状态：`Accepted`

## 1. 目标

M1 先交付完整、可独立使用的 Go `upmctl`。管理员应能在不依赖
`libvirt_kubespray_setup.sh` 日常编排入口的前提下，更高效、准确地管理单个受管
Vagrant/libvirt/Kubespray 环境中的虚拟机、Kubernetes 集群和普通 Worker。

M1 的产品价值不是把 Shell 逐行翻译成 Go，而是提供：

- 类型化输入、确定性计划和明确影响范围；
- Vagrant、libvirt、Kubespray 和 Kubernetes 的关联观察；
- `plan -> approval -> apply -> operation -> verify -> report` 变更闭环；
- 稳定 text、JSON、JSONL、错误码、进度、日志、证据和恢复指引；
- 可重复、可中断、可查询、可恢复且默认 fail-closed 的管理行为。

Codex Skill 和未来 MCP 只能调用该 CLI 的同一 Application Service，不是 M1 核心能力的
替代实现。M1 完成前不得用 Skill、旧 Shell 回退或人工底层命令补足缺失的产品能力。

## 2. M1 必须完成

### 2.1 环境与配置

- 新环境类型化配置的创建、读取、校验和摘要绑定；
- legacy 工作区发现与本地人类 TTY adopt；
- 宿主机、工作区、Vagrant、libvirt、Kubespray、kubeconfig 和 Kubernetes 上下文检查；
- NAT/条件支持 Bridge、Calico/Cilium、Cilium KPR、LB IPAM 和 L2 Announcement 的安装期配置；
- 安装期拓扑、网络、版本和资源配置锁定，禁止在线静默改变。

### 2.2 虚拟机管理

- `vm list/status/inspect`；
- 受管 VM `start/stop/restart`；
- 固定顺序的 cluster `start/stop/restart`；
- 人类真实控制 TTY 的 `vm ssh`；
- VM create/destroy 只作为 node add/remove 和 cluster deploy/destroy 的内部步骤，不公开为通用接口。

### 2.3 Kubernetes 集群管理

- `cluster deploy/start/stop/restart/destroy`；
- 复用锁定的 Vagrant/libvirt 和 Kubespray `cluster.yml`，不重写上游实现；
- kubeconfig 生成、身份绑定和安全使用；
- API、Node、etcd/control plane、DNS、CNI、DaemonSet、网络和工作负载的实时验证；
- `verify` 和带前后证据的 `report generate`。

### 2.4 Worker 生命周期

- `node list/status`；
- 每个 Plan 只添加下一个连续编号普通 Worker；
- 每个 Plan 只删除当前最高编号普通 Worker；
- R3添加固定执行 VM no-provision、摘要绑定Vagrantfile的精确命名 Guest Baseline、配置要求时的mutation前安全by-id allowlist证据、Kubespray facts、
  `scale.yml`和最终verify；Guest Baseline必须结构化证明typed时区、UTC RTC、NTP/chronyd、
  swap、firewalld及声明要求的数据盘VG，失败后只允许独立`recover-add` Plan；
- 删除执行 PDB、Pod、容量、PV/PVC、VolumeAttachment、LocalPV 和 hostPath 检查，复用
  `remove_node.yml`，确认 Node 消失后才允许删除受管 VM；
- 总节点数保持 3 至 8，不支持控制面扩缩、中间节点删除或一次多节点变化。

### 2.5 通用安全执行底座

- 所有变更都消费不可变 Plan，并绑定 Config、Managed State 和 Observed State；
- 所有 R1、R2、R3 变更都由本地人类控制 TTY 批准；
- 单 Environment 排他锁、单次 Claim、durable Operation intent 和不可变 journal；
- `operation get/cancel/resume` 具有冻结、实现并验证的安全语义；
- 外部命令只允许绝对路径、固定 argv、最小环境、Runner不调用本地Shell、有界输出和进程组取消；
  `node.add`唯一例外是Vagrant执行摘要绑定的固定命名shell provisioners，调用方仍不能传入脚本或参数；
- `PARTIAL` 和 `INTERRUPTED` 不得报告成功或由普通 Apply 盲目重放；
- 成功由实时后置条件决定，不能只使用外部命令退出码。

## 3. 输入与交互要求

管理员输入必须同时支持：

- 可版本化的声明式配置文件，适合复用和代码评审；
- 针对首次配置的交互向导，最终生成同一份声明式配置；
- 明确的命令参数，但禁止底层 Vagrant、Ansible、kubectl 或 Shell 参数透传；
- `plan` 预览目标、现状差异、步骤、风险、预计影响、阻断项和后置条件；
- 人工审批前再次展示不可变 Plan 摘要和高风险影响。

敏感值不得进入 Plan、运行日志、Operation journal 或命令行历史。需要凭据时只绑定
secret reference 或不可逆摘要，并在 Apply 时从受支持的秘密来源读取。

## 4. 输出与反馈要求

- 人类默认使用分层清晰的 text 输出；自动化使用稳定 JSON/JSONL；
- 长操作显示当前阶段、已完成步骤、耗时和剩余动作，但不得用进度替代持久 Operation；
- 每个错误返回稳定 code、message、details、remediation 和 request ID；
- 状态同时呈现 Vagrant、libvirt、SSH、Kubernetes Node、CNI 和当前 Operation，不隐藏来源冲突；
- `NOOP`、`BLOCKED`、`FAILED`、`PARTIAL`、`INTERRUPTED` 和 `SUCCEEDED` 必须明确区分；
- report 包含版本、身份、前后状态、变更步骤、验证证据和未知项，不包含明文秘密。

## 5. M1 不包含

- OpenEBS LVM LocalPV、Prometheus、UPM Engine、UPM Platform 和 Nginx 产品化安装；
- Codex Skill 的完整功能验收；
- MCP adapter/server 发布；
- Kubernetes 升级、CNI 在线切换、HA control plane、多集群、多宿主管理；
- 通用 VM create/destroy、snapshot、clone、live migration 或任意远程命令。

Addon 在 M1 中只允许被动观察其对 VM/Node 安全操作的影响；其安装和生命周期管理属于 M2。

## 6. 完成标准

M1 只有同时满足以下条件才能宣称完成：

1. 本文全部命令路径不再返回 `UPMCTL_NOT_IMPLEMENTED`；
2. unit、race、contract、schema、fault-injection、安全负向、build 和 packaging 门禁全部通过；
3. 部署到指定 Rocky Linux 9 测试环境，按管理员功能故事覆盖全部 M1 命令；
4. 真实验证 VM 启停/重启、集群生命周期、Worker add/remove、失败中断和安全 resume；
5. 测试结束后环境恢复到批准基线，并保存 Operation、日志、报告和前后身份摘要；
6. 部署、使用、日志、监控和故障排除手册与实际 CLI 行为一致；
7. 管理员无需运行 legacy Shell 或底层变更命令即可完成 M1 支持范围内的日常运维。
