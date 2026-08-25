# upmctl V1 Master Spec

状态：`Accepted; M1 source implementation is complete, while the v0.1.3 corrective release remains gated on exact-candidate human-TTY E2E and artifact binding.`

> 本文定义V1最终目标范围，不等同于任意后续制品的正式发布证明。当前源代码交付能力必须以运行时`capabilities`和`cli-contract.md`的“当前阶段可用性”为准；现阶段已实现普通Worker `k8s-3..k8s-8`的R1 `vm.start`、R2 `vm.stop`/`vm.restart`，固定拓扑R3 cluster deploy/start/stop/restart/destroy，普通Worker尾部R3 node.add与R2 node.remove/recovery，以及只读`verify`/`report generate`的受控Apply/证据闭环。所有变更仍必须经过本地人类TTY Approval和fresh Preflight；R3 node.add配置要求VG时必须在mutation前保存安全by-id allowlist证据；`k8s-1`单节点lifecycle始终拒绝，R3 `k8s-2`仍仅限只读Plan；固定cluster start/stop/restart支持按durable step receipt和fresh identity/topology observation执行action-specific resume，普通Worker lifecycle、node和environment Operation不支持resume。Addon执行和MCP Server仍未实现。旧候选曾对Guest Baseline引入前的R2四步G6完成真实E2E，但它不能认证当前R3五步`node.add`。已经发布的v0.1.2 Tag、Release和Registry资产保持不可变，其发布资格不通过移动或覆盖旧资产恢复；v0.1.3纠正发布必须把唯一ReleaseCandidate、runtime source commit、两个Linux amd64 archive、成功Pipeline和逐case人类TTY证据绑定为同一份可审计结论。此前规划的onboarding、环境规格和容量预设顺延至v0.1.4。

第一阶段产品交付以 [M1: Administrator CLI](milestone-m1.md) 为准。M1优先完成
Vagrant/libvirt虚拟机、Kubespray Kubernetes集群和普通Worker的完整管理员CLI闭环；Addon、
Codex Skill完整验收和MCP交付不作为M1完成条件。

## 1. 产品定义

`upmctl` 是在单台专用 Rocky Linux/RHEL 9 x86_64 宿主机上管理单个实验、研发或 PoC Kubernetes 环境的确定性 CLI。它复用 Vagrant/libvirt 创建和管理 VM，复用 Kubespray 管理 Kubernetes，复用 Helm/kubectl 安装和验证 UPM 组件。

Go 负责配置、现场发现、计划、审批、执行状态、验收证据和审计；不重写 Vagrant、Kubespray 或现有 Ansible roles/playbooks。

## 2. V1 必须交付

- Go `upmctl` CLI。
- 受管环境发现、配置校验、预检、状态、计划、审批、执行、验证和报告。
- 集群 deploy/start/stop/restart/destroy 的领域契约。
- Vagrant VM list/status/inspect/start/stop/restart 和人类交互 SSH。
- 普通 Worker 尾部单节点添加和减少。
- NAT/Bridge、Calico/Cilium、Cilium KPR、LB IPAM 和 L2 Announcement。
- OpenEBS LVM LocalPV、Prometheus、UPM Engine、UPM Platform。
- Codex Skill 固定工作流。
- MCP Application Service 和 Schema 预留。
- text、JSON、JSONL、稳定错误码和操作审计。

## 3. 支持矩阵

| 项目 | V1 边界 |
| --- | --- |
| 宿主机 | Rocky Linux 9.x、RHEL 9.x，专用主机 |
| 架构 | x86_64，KVM/libvirt |
| 环境 | 每宿主机一个受管环境 |
| VM | 3-8 台，默认 5 台，连续 `k8s-1..k8s-N` |
| Control plane/etcd | 固定 `k8s-1` |
| UPM/存储约定节点 | 固定 `k8s-2` |
| 可变拓扑 | 仅普通 Worker 尾部增减，每计划一个节点 |
| Guest | 产品版本矩阵中认证的 Rocky Linux 9 box |
| Kubernetes | 版本矩阵中固定版本，containerd |
| 网络 | NAT 或条件支持 Bridge；Calico 或 Cilium |

## 4. 硬性安全原则

- 只读命令可以直接执行；所有变更必须 `plan -> approval -> apply`。
- Plan 必须绑定 ConfigDigest 和 ObservedStateDigest。
- R1、R2、R3 操作均必须由本地人类控制TTY批准，Skill/MCP和非交互调用不得代批。
- Managed State、Vagrant metadata、libvirt domain 和 Kubernetes Node 身份不一致时拒绝变更。
- 默认禁止强制关机、跳过 drain、绕过 PDB、任意磁盘扫描和通用 Shell。
- 成功必须由实时后置条件和证据决定，不能只依据命令退出码。
- 失败不承诺事务级回滚，但必须保留 journal、现场状态和恢复入口。

## 5. 明确不支持

- 生产 SLA、多宿主机、多集群、HA control plane/etcd。
- Control plane/etcd 增减、角色转换、中间节点删除、一次多节点扩缩、自动伸缩。
- 通用 libvirt/Vagrant 管理、接管未受管 VM、公开 VM create/destroy。
- Snapshot、clone、suspend/resume、live migration、rename、在线资源调整。
- Kubernetes 升级、在线变更 CNI/网络模式/安装期拓扑。
- 自动迁移 LocalPV/hostPath 数据、失联节点强制删除。
- Agent SSH、通用远程命令、通用 sudo 或任意 Vagrant provisioner。
- 自动恢复宿主机 firewalld、SELinux、RPM、Bridge 或 shell 配置到安装前状态。

## 6. 成功定义

需要保持或恢复运行态的集群动作（deploy/start/restart、node add/remove 及其规定续接）成功时，必须同时满足 VM 身份和状态正确、API 可达、预期 Node Ready、控制面/etcd/DNS/CNI 健康、kubeconfig 可用并生成带证据报告。cluster stop 的成功以全部受管 domain 安全停止且身份不变为准，终态 verify 因 API 不可达必须明确为 `BLOCKED`；cluster destroy 的成功以全部受管 domain 消失且 Managed State 为 `DESTROYED` 为准，不能伪造运行态 Kubernetes 健康。Addon 成功必须验证 Helm release、工作负载、CRD discovery、存储依赖和实际 endpoint。

## 7. 冻结条款

> V1 只管理由 upmctl 在单台专用 Rocky Linux/RHEL 9 x86_64 宿主机上创建的单个 Vagrant/libvirt/Kubespray 集群；当前源代码已覆盖固定 VM 生命周期、cluster deploy/start/stop/restart/destroy、普通 Worker 尾部增减、verify/report，以及规定网络组合的只读/规划边界。Addon 执行、MCP Server、通用 VM 管理、控制面扩缩、本地数据自动迁移或 Agent 自治高风险操作均不属于当前交付。M1 源码与fixture门禁完成不等于v0.1.3 Release PASS；正式发布仍必须把最终runtime输入提交、ReleaseCandidate、发布制品SHA-256、成功Pipeline和适用的人类TTY测试证据绑定为同一份可审计结论。
