# upmctl V1 Requirements

优先级：`MUST`、`SHOULD`、`WONT_V1`。状态：`accepted`、`implemented`、`verified`。

## 产品和上下文

| ID | Priority | Requirement |
| --- | --- | --- |
| UPMCTL-SCOPE-001 | MUST | 只管理单台专用支持宿主机上的一个受管环境 |
| UPMCTL-CTX-001 | MUST | 从显式路径、当前工作区或标准嵌套路径发现部署工作区 |
| UPMCTL-CTX-002 | MUST | 区分受管环境、legacy 可读环境和未知环境 |
| UPMCTL-CTX-003 | MUST | 仅允许本地人类控制TTY将安全完整、仅含libvirt metadata且无既有控制状态的legacy工作区原子接管为Managed Environment |
| UPMCTL-CFG-001 | MUST | 安装期拓扑、网络、CNI、版本和资源配置必须锁定 |
| UPMCTL-CFG-002 | MUST | `config validate`必须只解析允许的有限语法并拒绝不安全Ruby、摘要和路径漂移 |
| UPMCTL-CFG-003 | MUST | 新环境非交互配置必须只从显式YAML/JSON文件读取，严格默认化后以无覆盖、私有普通文件发布；显式静态校验不得访问workspace或执行外部命令，并且所有公开结果必须脱敏秘密引用 |
| UPMCTL-CFG-004 | MUST | 新环境交互配置只能从本地控制TTY读取人工键入的非秘密字段，显示脱敏摘要并经随机challenge确认后，以与非交互配置相同的无覆盖私有文件边界发布；非TTY和取消必须失败关闭 |

## CLI和状态

| ID | Priority | Requirement |
| --- | --- | --- |
| UPMCTL-CLI-001 | MUST | 提供稳定 text、JSON、JSONL 输出 |
| UPMCTL-CLI-002 | MUST | `version` 和 `capabilities` 可在无环境时运行 |
| UPMCTL-OBS-001 | MUST | VM 状态必须关联 Vagrant、libvirt 和 Kubernetes 状态 |
| UPMCTL-OBS-002 | MUST | 顶层`status`必须聚合Context、Config Validation和VM Observed State |
| UPMCTL-ERR-001 | MUST | 错误包含稳定 code、message、details、remediation 和 requestId |

## 发布与候选身份

| ID | Priority | Requirement |
| --- | --- | --- |
| UPMCTL-REL-001 | MUST | 当前纠正发布版本必须只从`RELEASE_VERSION`读取；开发构建从它派生`<version>-dev`，正式候选、证据和Tag使用同一个精确版本且不允许独立硬编码漂移 |
| UPMCTL-REL-002 | MUST | `ReleaseCandidate`必须以确定性`candidateId`绑定版本、runtime源码提交、顶层`SHA256SUMS`摘要及两个Linux amd64实测archive的实际字节摘要，在消费边界重新验证文件类型、清单和字节，并作为独立长期Release资产保存 |
| UPMCTL-REL-003 | MUST | 已发布的v0.1.2 Tag、Release和Registry资产保持不可变；v0.1.3只承接发布资格纠正，onboarding、环境规格和容量预设等新功能顺延到v0.1.4 |
| UPMCTL-REL-004 | MUST | 正式Release PASS必须由授权人逐case执行并复核受影响破坏性场景的人类本地控制TTY Approval、fresh Preflight、Operation和终态私有证据，并提交与同一ReleaseCandidate绑定的reviewer attestation；CI必须fail-closed校验attestation结构、覆盖、唯一性和候选/摘要一致性，但不得把该结构校验描述为对未提交私有字节、真实TTY或reviewer身份的独立机器认证；test-auto或组级汇总不得满足该门禁 |
| UPMCTL-REL-005 | MUST | v0.1.3发布工具链必须由`.go-version`、`go.mod`的`toolchain`和`versions.yaml`的`release_toolchain`唯一且一致地固定为精确Go `1.26.7`；CI和本地release必须拒绝其他实际编译器版本，任何工具链升级都视为runtime发布输入变化并要求重建候选、制品和真实验收证据 |

## Plan、审批和执行

| ID | Priority | Requirement |
| --- | --- | --- |
| UPMCTL-PLAN-001 | MUST | 所有变更先生成只读计划 |
| UPMCTL-PLAN-002 | MUST | Apply 必须校验计划有效期、配置摘要和现场摘要 |
| UPMCTL-SAFE-001 | MUST | R1、R2、R3 变更必须由本地人类控制TTY批准，Skill和MCP不得代批 |
| UPMCTL-OP-001 | MUST | 操作支持 journal、cancel 和重新观察后的 resume |
| UPMCTL-OP-002 | MUST | PARTIAL 和 INTERRUPTED 不得当作成功 |

## VM生命周期

| ID | Priority | Requirement |
| --- | --- | --- |
| UPMCTL-VAGR-001 | MUST | `vm list/status/inspect` 严格只读 |
| UPMCTL-VAGR-002 | MUST | 单 VM start 不得隐式执行 provision |
| UPMCTL-VAGR-003 | MUST | 单节点 stop/restart 必须先完成 PDB、Pod、剩余容量、PV/PVC、VolumeAttachment、LocalPV 和 hostPath 的角色感知检查，再执行固定 cordon/drain |
| UPMCTL-VAGR-004 | MUST | M1 不支持独立 stop/restart 唯一 control-plane/etcd 节点 `k8s-1`；`k8s-2` UPM/存储约定节点为 R3，普通 Worker 为 R2，且必须从锁定 inventory 证明角色 |
| UPMCTL-VAGR-005 | MUST | M1 Cluster start/stop/restart 仅支持锁定的单 control-plane/单 etcd 拓扑并使用固定串行顺序；start 先恢复 `k8s-1` 及 API/control plane，stop 最后停止 `k8s-1` |
| UPMCTL-VAGR-006 | MUST | 不公开 VM create/destroy |
| UPMCTL-VAGR-007 | MUST | `vm ssh` 仅人类交互 TTY，不暴露给 Skill/MCP |
| UPMCTL-VAGR-008 | MUST | stop 只允许固定 `vagrant halt NODE`，restart 只允许受控 halt 后执行固定 `vagrant up NODE --provider=libvirt --no-provision`；禁止 reload、force、provision、virsh power mutation 和参数透传 |
| UPMCTL-VAGR-009 | MUST | 单节点 restart 必须证明 boot ID 变化且全部节点健康后，才可恢复 Apply 前的 schedulable 状态；失败不得自动 power-on、power-off 或 uncordon |
| UPMCTL-VAGR-010 | MUST | cluster stop 的成功以全部受管 domain 安全停机且身份不变为准，不依赖已不可用的 Kubernetes API；cluster start/restart 的成功必须完成全集群 verify |
| UPMCTL-VAGR-011 | MUST | 普通Worker lifecycle resume 不得猜测、重放或补偿已开始的 stop/restart步骤；固定cluster start/stop/restart resume必须依据durable receipt和fresh观察从第一个未证明步骤继续，不能重放已完成cluster步骤；当前已交付的固定workflow仍必须通过 fresh Preflight、TTY Approval、一次性 Claim 和 durable Operation 后才可执行 |
| UPMCTL-VAGR-012 | MUST | 同一 canonical workspace 中由 upmctl 发起的 Vagrant 观察、受控变更和交互 SSH 必须跨进程串行化；只读观察不得因并发 Vagrant 暂态失败伪造 VM 降级，也不得写入 Plan、Approval、Operation 或 workspace 控制状态 |

## Worker增减

| ID | Priority | Requirement |
| --- | --- | --- |
| UPMCTL-NODE-001 | MUST | 每个计划只添加下一个连续编号普通 Worker |
| UPMCTL-NODE-002 | MUST | 每个计划只删除当前最高编号普通 Worker |
| UPMCTL-NODE-003 | MUST | 节点总数保持 3-8 |
| UPMCTL-NODE-004 | MUST | R3 添加必须固定执行 `VAGRANT_UP_NO_PROVISION -> VAGRANT_GUEST_BASELINE -> KUBESPRAY_FACTS -> KUBESPRAY_SCALE -> VERIFY_NODE_ADD`。Guest Baseline 只能以参数数组执行绝对Vagrant路径，并以`--provision-with`精确选择`upmctl-rocky-network`、配置要求VG时的`upmctl-safe-storage-vg`、`upmctl-disable-swap`、`upmctl-disable-firewalld`、`upmctl-set-rtc-utc`、`upmctl-set-timezone`；不得选择泛化`shell`、Vagrant`ansible`或完整`cluster.yml`。配置要求VG时，任何baseline mutation前必须持久化digest绑定的只读`STORAGE_PRECONDITION`：只接受配置声明数量的连续`/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-N`，验证映射恰好匹配且唯一、容量逐字节相等、非root、未挂载、无签名/文件系统、无已有PV/VG且目标VG不存在；脚本复核同一allowlist后只对精确设备数组执行`pvcreate`/`vgcreate`，禁止扫描其他非root磁盘、force、wipe、复用或扩展已有VG。命令成功后还必须通过独立只读结构化观察证明typed/legacy配置要求的时区、`LocalRTC=no`、NTP active/synchronized、chronyd active/enabled、swap disabled、firewalld inactive，以及配置要求时的Volume Group。前置、命令或后置证据任一失败/未知/不完整必须以`PARTIAL/MAY_HAVE_STARTED`终止且不得进入facts/scale。 |
| UPMCTL-NODE-005 | MUST | 删除使用安全检查、`remove_node.yml` 后再销毁 VM |
| UPMCTL-NODE-006 | MUST | LocalPV/hostPath 数据不可安全迁移时拒绝删除 |
| UPMCTL-NODE-007 | MUST | 终态PARTIAL/INTERRUPTED的node.add/remove只能通过绑定原Operation的独立R2 recovery Plan恢复；fresh观察必须决定固定清理或控制状态修复边界，禁止旧Operation重放、自动补偿、猜测步骤或任意命令透传 |
| UPMCTL-NODE-008 | MUST | 普通`node.remove`在成功VM-destroy receipt之后、四份 allowlist topology 工件（inventory、`config.rb`、typed EnvironmentConfig、Managed State）发布期间崩溃时，只能由同一已Claim的Plan重复`apply`作内部本地续接；必须精确绑定Plan、Approval、Claim、Operation、target、原始fencing和manifest before/after向量。续接不得创建新Plan/Approval/Claim/Operation/attempt，不得重放Vagrant、Kubespray、Ansible或kubectl mutation；只允许本地四文件收敛、fresh只读缺失证明、缺失journal suffix和最终只读verify。任何绑定、marker、digest或三源证明异常均fail-closed。 |

## 网络、磁盘和Addon

| ID | Priority | Requirement |
| --- | --- | --- |
| UPMCTL-NET-001 | MUST | 支持 NAT 和条件支持 Bridge |
| UPMCTL-NET-002 | MUST | 支持 Calico、Cilium、KPR、LB IPAM 和 L2 Announcement |
| UPMCTL-NET-003 | MUST | 安装后禁止在线切换网络和 CNI 决策 |
| UPMCTL-SAFE-002 | MUST | 磁盘必须显式 allowlist，禁止扫描初始化全部非根磁盘 |
| UPMCTL-ADDON-001 | MUST | 支持 LVM LocalPV、Prometheus、UPM Engine、UPM Platform |
| UPMCTL-ADDON-002 | MUST | `addon all` 使用固定依赖顺序，Nginx 不包含其中 |
| UPMCTL-VERIFY-001 | MUST | Helm 或外部命令退出 0 不等于成功 |

## Agent接口

| ID | Priority | Requirement |
| --- | --- | --- |
| UPMCTL-SKILL-001 | MUST | Skill 只通过 upmctl 执行变更能力 |
| UPMCTL-SKILL-002 | MUST | Skill 固定使用 discover-status-plan-preflight-explain-human-approval-apply-verify-report，并在人工审批处暂停 |
| UPMCTL-SKILL-003 | MUST | Skill 不得 SSH、调用底层工具或自主批准风险操作 |
| UPMCTL-MCP-001 | MUST | CLI 和未来 MCP 共用 Application Service |
| UPMCTL-MCP-002 | MUST | V1 冻结 Schema 和 adapter 边界，不要求发布 Server |
| UPMCTL-MCP-003 | MUST | MCP 不提供 Shell、SSH 或审批绕过接口 |
