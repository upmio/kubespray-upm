# Acceptance and Release Gates

## Phase 3a 当前发布必须通过的场景

| ID | Scenario |
| --- | --- |
| AC-CTX-001 | 从仓库根目录发现标准嵌套部署工作区 |
| AC-CTX-002 | 本地人类TTY可将安全完整的现有libvirt legacy workspace接管为MANAGED_VALID，且唯一写入为0700/0600的`.upmctl/state.json` |
| AC-CTX-003 | adopt绑定Vagrantfile、config、存在的受支持kubeconfig、全部预期机器UUID及actor/reason/typed-challenge审计证据 |
| AC-CTX-004 | adopt拒绝非TTY、Skill/MCP/pipe/CI、其他或混合provider、缺失/未知节点、非法/重复UUID、symlink和不安全config，且不运行外部命令 |
| AC-CTX-005 | 已有任意`.upmctl`状态时adopt原子拒绝且不覆盖；并发adopt只有一个成功，失败清理和readback回滚不删除替换工件 |
| AC-CLI-001 | version/capabilities在无集群时输出合法JSON |
| AC-CFG-001 | 当前NAT模板通过安全config validate |
| AC-CFG-002 | 不安全Ruby、重复字段、摘要或路径漂移被拒绝 |
| AC-CFG-003 | Managed State拒绝未知字段、重复JSON key、非法文件身份和重复UUID |
| AC-M1-CFG-INIT-001 | `config init --file FILE --from SOURCE --non-interactive`严格解析YAML/JSON、默认化后只发布0600普通目标文件；不创建workspace或控制状态，不调用Runner |
| AC-M1-CFG-INIT-002 | 目标已存在、source/target symlink、目录、FIFO、超限、父目录缺失、路径替换、并发竞争和无效内容均fail-closed；失败不留下有效目标，且任何公开输出不含秘密值或完整引用路径 |
| AC-M1-CFG-WIZ-001 | `config init --file FILE --interactive`只从本地控制TTY读取人工键入的非秘密字段；空输入采用显示的默认值，脱敏摘要经随机challenge确认后，以0600无覆盖边界发布与非交互init同构的规范化JSON |
| AC-M1-CFG-WIZ-002 | 非TTY调用返回`UPMCTL_INTERACTIVE_REQUIRED`且不发布；输入`cancel`、关闭终端或challenge不匹配返回`UPMCTL_INTERRUPTED`且不留下有效目标，不从stdin、环境变量、workspace或现场状态补值 |
| AC-M1-CFG-VAL-001 | `config validate --file FILE`与legacy workspace validate完全分流；有效文件固定输出schema/semantics通过与capacity/network/secrets的NOT_CHECKED，静态无效文件返回脱敏findings和exit 3 |
| AC-STATUS-001 | status聚合context、trust、config和VM摘要 |
| AC-VM-001 | VM list关联Vagrant、libvirt UUID/domain和Kubernetes Node |
| AC-VM-002 | 健康running VM执行 `plan vm start` 返回NOOP |
| AC-VM-006 | vm inspect返回身份、电源、InternalIP、资源、磁盘和SSH endpoint元数据 |
| AC-VM-007 | Vagrant/libvirt/Kubernetes不一致产生INCONSISTENT或finding |
| AC-VM-008 | kubeconfig缺失时仍返回VM观察且Kubernetes为unknown |
| AC-VM-009 | legacy工作区不执行Vagrantfile或kubeconfig |
| AC-VM-010 | Managed State登记但metadata缺失的libvirt domain仍可观察并标记不一致 |
| AC-VM-011 | SSH endpoint配置不能被解释为SSH可达；只有固定执行`vagrant ssh NODE -c true`成功后才标记`reachable`并参与完整健康判定 |
| AC-VM-012 | 两个独立upmctl进程并发观察同一canonical workspace时，所有Vagrant访问按工作区串行化；两次观察均保留完整Vagrant状态而不产生伪造的`VAGRANT_STATUS_UNAVAILABLE`或VM降级，且workspace控制状态不新增工件 |
| AC-VM-013 | 所有virsh观察固定使用C locale，宿主机语言不得改变domain state、dominfo或健康判定；不在virsh稳定枚举内的state必须变为`unknown`、来源不可用并产生`LIBVIRT_DOMAIN_STATE_INVALID` finding，禁止跳过SSH探针后静默报告完整观察 |
| AC-PLAN-001 | 当前阶段开放 `plan vm start|stop|restart --node NODE`、固定拓扑 `plan cluster deploy|start|stop|restart|destroy`、尾部 `plan node add|remove`，以及绑定终态失败Operation的 `plan node recover-add|recover-remove --operation-id OPERATION_ID`；lifecycle Plan绑定 inventory/disruption/boot ID 证据，cluster/environment Plan绑定固定 topology、inventory和全体VM观察。只有受管libvirt普通Worker `k8s-3..k8s-8`的R2 lifecycle、固定 cluster workflow、one-tail-Worker node workflow及满足独立恢复边界的node recovery Plan可在完整 Approval/Preflight/Admission后进入目标环境执行 |
| AC-PLAN-002 | 普通Worker start产生R1规划结果，`k8s-1`/`k8s-2` start产生R2规划结果 |
| AC-PLAN-003 | 已满足start目标返回NOOP且不写Plan文件 |
| AC-PLAN-004 | 上下文、配置、观察完整性、身份或安全前置条件异常返回BLOCKED且不写Plan文件 |
| AC-PLAN-005 | ACTION_REQUIRED原子持久化不可执行Plan到 `.upmctl/plans/`，TTL严格为30分钟 |
| AC-PLAN-006 | NOOP、BLOCKED、ACTION_REQUIRED均返回合法planId和语义稳定planDigest；只有ACTION_REQUIRED存在Plan文件 |
| AC-PLAN-007 | 生成任一规划结果都不调用Vagrant、virsh、kubectl、SSH或其他目标环境变更命令 |
| AC-PLAN-008 | `plan get`读取合法Plan并返回原Plan；exit 0，且不运行外部命令、不写文件 |
| AC-PLAN-009 | 非法、缺失或不存在的Plan ID被安全拒绝；禁止绝对路径、分隔符和路径逃逸 |
| AC-PLAN-010 | Plan未知字段、重复key、尾随JSON、超限或非普通文件被完整拒绝，不返回部分内容 |
| AC-PLAN-011 | 已存Plan的内容、planDigest或planId被篡改时，严格Store读取返回顶层UPMCTL_PLAN_INVALID和exit 3，不返回部分Plan；内存校验投影使用UPMCTL_PLAN_TAMPERED blocker |
| AC-PLAN-012 | `plan validate`检查Schema、内容绑定、严格30分钟TTL以及Environment、Config和Managed State绑定，且不观察现场 |
| AC-PLAN-013 | `now == expiresAt`或晚于expiresAt时Plan返回EXPIRED和exit 3 |
| AC-PLAN-014 | Plan属于其他Environment或Workspace时返回ENVIRONMENT_MISMATCH和exit 3 |
| AC-PREFLIGHT-001 | 对有效未过期Plan执行preflight会重新读取Context、Config、Managed State并重新观察现场 |
| AC-PREFLIGHT-002 | 三个basis摘要一致、Approval为APPROVED且目标属于受支持普通Worker R1 `vm.start`或R2 `vm.stop`/`vm.restart`时，preflightStatus为PASSED、applyDecision为READY且executionAvailable为true；任一执行门槛不满足则为BLOCKED/false |
| AC-PREFLIGHT-003 | ConfigDigest变化时返回UPMCTL_CONFIG_DRIFT并指出configDigest差异 |
| AC-PREFLIGHT-004 | ManagedStateDigest变化时返回BLOCKED并指出Managed State漂移 |
| AC-PREFLIGHT-005 | ObservedStateDigest变化时返回BLOCKED和计划值/当前值，且不扩大或重写Plan |
| AC-PREFLIGHT-006 | 身份冲突、orphan或观察不完整时返回BLOCKED和结构化检查及blockers |
| AC-PREFLIGHT-007 | Plan在preflight检查过程中到期时最终结果为BLOCKED |
| AC-PREFLIGHT-008 | Preflight只运行既有只读观察命令，禁止Vagrant、virsh、kubectl和SSH变更 |
| AC-PREFLIGHT-009 | Preflight本身不创建Operation、lock或Claim，不回退legacy脚本；Operation控制必须由显式`operation cancel/resume`进入 |
| AC-PREFLIGHT-010 | Preflight取消或超时时exit 6，不写Operation或临时控制面状态，也不报告PASSED |
| AC-PREFLIGHT-011 | `k8s-1`、R3 `k8s-2`、非精确allowlist或不满足拓扑/身份/disruption/schedulability门槛的 `vm.stop` / `vm.restart` Plan固定返回 `preflightStatus=BLOCKED`、`applyDecision=BLOCKED`、`executionAvailable=false`；R3/范围外lifecycle Plan包含 `UPMCTL_PLAN_ONLY_CAPABILITY`，不得返回READY或RETURN_EXISTING |
| AC-APR-001 | 当前可审批的普通Worker R1 `vm.start`、普通Worker `k8s-3..k8s-8` R2 `vm.stop`/`vm.restart`、固定拓扑R3 cluster Plan、尾部Worker node add/remove及满足终态证据约束的独立node recovery Plan只能由本地人类控制TTY执行approval grant，非TTY、Skill和MCP调用被拒绝；`k8s-1`、R3 `k8s-2`和范围外lifecycle Plan必须在TTY读取前拒绝。开发/测试仅允许显式`upmctl_test`、精确环境授权和私有日志的`--test-auto`入口，并生成独立自动化审计标签；Approval不赋予Apply权限 |
| AC-APR-002 | grant/revoke拒绝subject、reason和actor参数；reason与typed challenge从控制TTY读取，UID、用户名、主机名和终端由OS观察 |
| AC-APR-003 | Approval完整绑定Plan ID、摘要、Environment、action、target、riskLevel、approvalScope和basis，并记录policyVersion、requestId及cliVersion |
| AC-APR-004 | Approval TTL严格为min(approvedAt+10m, plan.expiresAt)，confirmedAt等于approvedAt，now等于expiresAt时状态为EXPIRED |
| AC-APR-005 | 每个Plan最多原子创建一个Approval；已有、撤销、过期或无效Approval都不能覆盖、续期或重新批准 |
| AC-APR-006 | approval get/list只读、稳定排序并对已存Approval返回APPROVED、CLAIMED、REVOKED、EXPIRED或INVALID；Plan无Approval时由Preflight返回MISSING |
| AC-APR-007 | revoke APPROVAL_ID仅由本地人类控制TTY原子创建与Approval和Plan绑定的ApprovalRevocation，不修改Approval；已有Admission槽时拒绝覆盖 |
| AC-APR-008 | Revocation与Plan Claim共享`admissions/<planId>.json`互斥槽；并发claim/revoke恰好一个成功，合法Claim投影为CLAIMED |
| AC-APR-009 | Approval、Revocation、Admission和状态投影拒绝symlink、路径逃逸、非普通文件、重复key、未知字段、尾随JSON、超限、摘要和绑定篡改 |
| AC-APR-010 | Preflight报告六态approvalStatus；只有APPROVED且其他门槛全部通过时才可READY，CLAIMED/REVOKED/EXPIRED/INVALID/MISSING均BLOCKED，且Preflight不创建Operation、lock或Claim |
| AC-M1-CLUSTER-004 | 有效R3 cluster Plan可在本地TTY获得唯一Approval；每次prepare/grant/apply前均重新观察config、Managed State、全体VM identity、固定inventory topology和目标初始统一电源状态。Approval与全部门槛满足时，Preflight返回`PASSED`、`applyDecision=READY`、`executionAvailable=true`；任一门槛不满足则阻断 |
| AC-M1-CLUSTER-005 | 对已获批且 fresh admission 通过的cluster Plan，Apply在canonical环境锁内持久化Operation intent、Plan Claim和`CLAIM_RECORDED` journal后，按固定节点序列执行Vagrant步骤；每步均有命令回执、fresh postcondition和终态journal，最终执行full verify。执行失败必须保留现场并分类为FAILED/PARTIAL/INTERRUPTED，不调用legacy脚本或自动补偿 |
| AC-M1-ENV-001 | cluster deploy/destroy与node add/remove/recover的Plan必须绑定canonical Environment、Config、Managed State、inventory和fresh observation；只允许该action的精确固定步骤、风险、目标和Approval scope，任何漂移或未知合同在Claim前阻断 |
| AC-M1-ENV-002 | environment Apply必须在锁内先持久化一次性Claim和durable Operation intent，再以绝对可执行文件、固定argv、最小环境和无本地shell的Runner调用Vagrant/Kubespray/kubectl；每一步都保存有界receipt和fresh postcondition |
| AC-M1-ENV-003 | environment workflow只有在全部固定步骤、状态发布和最终verify完成后才可SUCCEEDED；失败、未知或中断必须保留已发生副作用、写入FAILED/PARTIAL/INTERRUPTED，不自动补偿或重放 |
| AC-NODE-ADD-BASELINE-001 | 新node.add Plan和Operation精确包含`VAGRANT_UP_NO_PROVISION -> VAGRANT_GUEST_BASELINE -> KUBESPRAY_FACTS -> KUBESPRAY_SCALE -> VERIFY_NODE_ADD`；删除、交换、重复或插入任一步骤均不得进入Approval/Apply，新创建的Operation也不得采用历史四步合同 |
| AC-NODE-ADD-BASELINE-002 | R3 Guest Baseline只能以canonical workspace、clean allowlist environment和参数数组执行绝对Vagrant路径，并以`--provision-with`精确选择`upmctl-rocky-network`、配置要求VG时的`upmctl-safe-storage-vg`、`upmctl-disable-swap`、`upmctl-disable-firewalld`、`upmctl-set-rtc-utc`和`upmctl-set-timezone`；Runner不得调用本地shell，也不得选择泛化`shell`、`ansible`、完整`cluster.yml`、force、其他provider/provisioner或任意参数透传 |
| AC-NODE-ADD-BASELINE-003 | 配置要求创建VG时，在任何baseline mutation前必须把`phase=STORAGE_PRECONDITION`的digest绑定结构化观察写入journal：expected count/byte size/VG、matched stable-ID count、target-VG存在性及每个stableId/device/size/root/mounted/signature/PV/VG状态。只允许配置声明数量的连续受管QEMU by-id映射；缺失、额外、重复、容量不符、root、mounted、签名/文件系统、已有PV/VG或目标VG已存在必须以`ENVIRONMENT_STORAGE_PRECONDITION_FAILED`、`PARTIAL/MAY_HAVE_STARTED`停止且零facts/scale。Vagrantfile须复核同一allowlist并只对精确设备数组执行`pvcreate`/`vgcreate`，禁止扫描其他非root磁盘、force、wipe、复用或扩展VG |
| AC-NODE-ADD-BASELINE-004 | Guest Baseline命令exit 0后必须执行独立只读结构化观察；只有expected/observed timezone一致、`LocalRTC=no`、NTP active/synchronized、chronyd active/enabled、swap disabled、firewalld inactive且配置要求时VG存在，才可写baseline `STEP_COMPLETED`。Operation journal必须保存这些有界typed字段及稳定finding codes，不得只记录`complete=true`或原始命令输出。VM步骤成功后的存储前置、命令或后置观察任一失败、超时、未知或不完整都必须终结为`PARTIAL/MAY_HAVE_STARTED`，不得调用facts/scale/verify、自动补偿、resume、重放或回退底层命令 |
| AC-NODE-ADD-COMPAT-001 | 历史四步node.add Plan保持`plan get`可读，但`plan validate`和Preflight包含`UPMCTL_PLAN_CONTRACT_STALE`并阻断Approval/Claim/Apply；历史四步Operation保持`operation get`可读和journal可验证，但当前二进制不得新建、发布、resume或重放该合同 |
| AC-NODE-RECOVER-ADD-001 | `recover-add`只接受同Environment/target/action的终态PARTIAL/INTERRUPTED node.add Operation，且旧journal必须证明VM边界已成功、当前尾部VM身份仍可由Vagrant/libvirt观察；Node存在时固定执行remove-node后destroy，Node已不存在时不得重放remove-node，成功后目标VM/Node及尾部inventory/config/Managed State均消失 |
| AC-NODE-RECOVER-REMOVE-001 | `recover-remove`只接受同Environment/target/action的终态PARTIAL/INTERRUPTED node.remove Operation，并以fresh目标VM/Node缺失、旧尾部仍绑定inventory/Managed State及其余节点健康共同证明修复边界；执行只发布allowlist内的inventory与Managed State修复，不调用Vagrant、Ansible或kubectl mutation |
| AC-NODE-RECOVER-SAFE-001 | 两种recovery均创建新的30分钟R2 Plan并绑定`recoveryOfOperationId`、fresh basis、目标和固定步骤；仍须本地TTY Approval、fresh READY Preflight、Environment锁、一次性Claim和durable Operation/journal。错误Operation、非终态、action/env/target/identity/basis漂移或观察不完整时必须零副作用拒绝；失败保持PARTIAL/INTERRUPTED且不得自动resume或重放旧Operation |
| AC-NODE-REMOVE-PUBLICATION-001 | 普通`node.remove`在成功VM-destroy receipt之后的`PREPARED`、混合`ACTIVE`、四文件all-after但committed marker未写入的`ACTIVE`、`COMMITTED`和`COMMITTED_ACTIVE`崩溃点，重复同一已Claim Plan的Apply均只收敛该manifest四文件与缺失journal suffix；Plan/Approval TTL到期后仍复用同一Claim/Operation，绝不创建第二个Claim/Operation/attempt，绝不调用Vagrant、Kubespray、Ansible或kubectl mutation |
| AC-NODE-REMOVE-PUBLICATION-002 | manifest、active/committed marker、Plan、Approval、Claim、Operation、target、原始或有效fencing、canonical/staged digest、三源缺失证明任一不精确时，public Apply返回稳定fail-closed错误、零外部mutation、零新Claim；destroy `POST_EXECUTION`已经保存publication fencing时，后续suffix不得推进该publication token；失败的verify receipt必须终结为`PARTIAL/RECOVERY_VERIFY_FAILED`，不得写成功终态 |
| AC-SKILL-001 | Skill全程不直接调用底层变更命令 |

## Phase 2b2b1 Apply 与 Operation 场景

| ID | Scenario |
| --- | --- |
| AC-APPLY-001 | 只有闭合固定workflow可进入执行：R1普通Worker `vm.start`、R2普通Worker `vm.stop`/`vm.restart`、R3固定cluster deploy/start/stop/restart/destroy、R3尾部Worker node add、R2尾部Worker node remove，以及满足AC-NODE-RECOVER约束的独立R2 node recovery Plan；`k8s-1`单节点lifecycle、`k8s-2`单节点lifecycle、Addon和任意其他动作在副作用前拒绝 |
| AC-APPLY-002 | Approval缺失、过期、撤销、无效或已经被其他Operation消费时，Apply在副作用前拒绝且runner调用数为0 |
| AC-APPLY-003 | Config、Managed State或Observed State任一basis漂移，或者VM/Node身份漂移时，Apply在副作用前拒绝 |
| AC-APPLY-004 | durable Operation intent和PlanClaim均成功落盘前不得执行任何目标环境变更命令 |
| AC-APPLY-005 | Claim与revoke并发时共享同一Admission槽且恰好一个成功；失败方不得覆盖既有工件 |
| AC-APPLY-006 | Executor只以参数数组执行绝对Vagrant路径及`up NODE --provider=libvirt --no-provision`，使用canonical workspace为cwd、清洁环境、无shell、无额外参数 |
| AC-APPLY-007 | libvirt domain缺失、UUID不一致或Vagrant metadata不一致时拒绝；不得创建、provision、recreate或destroy VM |
| AC-APPLY-008 | 成功必须证明原domain UUID running、Vagrant running、固定SSH探针成功、原Node UID/InternalIP Ready、CNI和规定DaemonSet Ready；Config/Managed State保持不变且Observed State变化仅为Plan允许的目标转换 |
| AC-APPLY-009 | vm.start保持既有Node cordon状态，不执行kubectl写操作，不自动uncordon |
| AC-APPLY-010 | 同Plan重复或32路并发Apply最多执行一次Vagrant；终态Operation被原样复用，运行中Operation返回同一ID且不重放 |
| AC-APPLY-011 | `k8s-1`、R3 `k8s-2`、范围外或不满足普通Worker条件的R2 lifecycle目标，以及addon、通用create/provision/destroy、force及任意参数透传保持Executor unavailable；固定cluster/environment/node workflow不属于该拒绝项 |
| AC-APPLY-012 | Vagrant可能已启动但后置条件失败时Operation为PARTIAL，保留现场且绝不自动stop回滚 |
| AC-APPLY-013 | Vagrant非零退出后重新观察：明确仍STOPPED则FAILED，已running但不健康则PARTIAL，结果未知则INTERRUPTED |
| AC-APPLY-014 | 外部命令输出有界且脱敏；runtime log、Operation和journal均不保存reason、challenge、kubeconfig、token、私钥或无约束原始输出 |
| AC-APPLY-015 | 成功退出后以固定5秒间隔、10分钟总超时轮询后置条件；FakeClock/FakeWaiter证明边界，身份或cordon漂移必须在首次发现时立即停止且无后续等待 |
| AC-OP-001 | Operation使用不可变header和append-only hash-chain journal；每个状态转换原子落盘并能严格重建projection |
| AC-OP-002 | 在Operation intent、Claim、STEP_RUNNING、外部调用和终态等每个边界注入崩溃，普通Apply均不盲目重放；intent已落盘而Claim缺失时保持Approval=APPROVED、Admission=OPEN、Operation=CREATED但永久`ordinaryApplyAllowed=false`，Preflight阻断且重复Apply零Claim、零runner调用 |
| AC-OP-003 | PARTIAL、INTERRUPTED或步骤开始后崩溃的stale RUNNING只能由显式观察式resume恢复，普通Apply不得重放 |
| AC-OP-004 | cancel只在无STEP_RUNNING时产生CANCELLED/NOT_STARTED，步骤开始后零写入、零补偿 |
| AC-OP-005 | 超时、信号或无法判定外部结果时记录INTERRUPTED，并保存尽力而为的结构化恢复观察 |
| AC-OP-006 | Operation拒绝symlink、重复key、未知字段、尾随JSON、超限、hash-chain或绑定篡改及不安全权限 |
| AC-OP-007 | 单Environment跨进程锁互斥；锁含正fencing token，但锁不能替代每个副作用边界的新鲜观察；Linux/Darwin文件系统使用明确本地持久类型allowlist，未知、网络、FUSE、overlay和tmpfs均fail closed |
| AC-OP-008 | Claim成功后Plan/Approval TTL到期不终止同一Operation；不得产生第二个Operation或第二个Claim |
| AC-OP-009 | `operation get`严格只读并返回同一Operation projection；缺失、非法或篡改ID安全拒绝 |
| AC-OP-010 | 专用真实环境中由upmctl启动经安全停机的普通Worker，并证明5/5 VM健康、5/5 Node Ready、UUID/UID/磁盘/Managed State/cordon无非预期变化 |

## M1 Operation恢复与控制场景

下列场景是Phase 2b2b2当前验收项。

| ID | Scenario |
| --- | --- |
| AC-M1-OP-001 | `PARTIAL/INTERRUPTED`只能由显式`operation resume`进入新的连续attempt，且首事件必须为`RECOVERY`观察；普通Apply和resume均不得以`STEP_RUNNING`盲目开始恢复 |
| AC-M1-OP-002 | `vm.start`首个resume只重新观察和有界等待；已经满足全部身份与健康后置条件时零runner调用收敛为`SUCCEEDED` |
| AC-M1-OP-003 | resume遇到STOPPED、身份/basis漂移、观察不完整或超时均不重放Vagrant，并追加可审计的`PARTIAL`/`INTERRUPTED`恢复结果或安全拒绝 |
| AC-M1-OP-004 | `operation cancel`仅能把无`STEP_RUNNING`的CREATED/CLAIM_RECORDED Operation终结为`CANCELLED/NOT_STARTED` |
| AC-M1-OP-005 | `STEP_RUNNING`之后cancel零journal写入、零补偿命令，不终止进程且不伪造回滚；既有终态重复cancel返回原投影 |
| AC-M1-OP-006 | cancel/resume均取得同一Environment锁并严格验证Operation、Claim、journal、workspace、Config、Managed State及目标身份 |
| AC-M1-OP-007 | attempt跳号、倒退、不可恢复终态后追加、hash-chain篡改和并发resume/cancel均在副作用前fail-closed |

## Phase 3a 普通 Worker VM 生命周期场景

下列是当前Phase 3a的源代码、unit、race、contract、schema和故障注入验收契约。真实E2E仍只能在明确授权的维护窗口和可恢复普通Worker上执行；在该E2E证据存在前，任何发布说明不得把实际测试环境lifecycle验证报告为PASS。

| ID | Scenario |
| --- | --- |
| AC-M1-VM-STOP-001 | Plan、Preflight 和 Apply 均证明 M1 锁定 inventory 角色；`k8s-1` 单节点 stop/restart 阻止，`k8s-2` 为 R3，普通 Worker 为 R2，其他拓扑零副作用阻止 |
| AC-M1-VM-STOP-002 | stop 在任何 mutation 前完整检查 PDB、所有受影响 Pod、非 controller/static Pod、剩余调度容量、PV/PVC、StorageClass、VolumeAttachment、LocalPV、hostPath 和 emptyDir impact；未知项 fail-closed |
| AC-M1-VM-STOP-003 | Executor 仅按顺序无 shell 执行固定 `kubectl cordon`、`kubectl drain --ignore-daemonsets --delete-emptydir-data --timeout=10m` 和 `vagrant halt NODE`，不接受 force、disable-eviction、grace-period=0、virsh mutation 或参数透传 |
| AC-M1-VM-STOP-004 | stop 只在同 UUID domain 为 shut off、Vagrant poweroff、SSH 不可达、Node cordoned 且 Config/Managed State 未漂移时成功；单纯退出码0不构成成功 |
| AC-M1-VM-STOP-005 | cordon/drain 后任一失败保留 cordon 和现场并为 PARTIAL/INTERRUPTED；不自动 uncordon、force poweroff 或重新启动 |
| AC-M1-VM-RESTART-001 | restart 只是受控 stop 加固定 `vagrant up NODE --provider=libvirt --no-provision`，禁止 `vagrant reload`、provision 和额外参数 |
| AC-M1-VM-RESTART-002 | restart 必须证明同 UUID/Node UID/InternalIP、新 boot ID、Node Ready、CNI/关键 DaemonSet 健康；仅对 Apply 前可调度的节点在全部验收后 uncordon |
| AC-M1-VM-RESTART-003 | Phase 3a lifecycle Operation的resume必须返回 capability-unavailable；不得猜测、继续、重放或补偿cordon、drain、halt、start或uncordon边界 |
| AC-M1-CLUSTER-001 | cluster stop 不 drain/cordon，严格按 `k8s-N..k8s-3 -> k8s-2 -> k8s-1` 逐台优雅 halt 并验证；任一失败停止序列且不自动补偿启动 |
| AC-M1-CLUSTER-002 | cluster start 仅支持全停机且身份一致的 M1 拓扑，按 `k8s-1 -> API/control plane -> k8s-2 -> k8s-3..N -> full verify` 串行启动；部分 running 不被当作 reconcile |
| AC-M1-CLUSTER-003 | cluster restart 只在 stop 全部完成后进入 start，每个 Node boot ID 变化并通过全集群 verify；resume 从第一个未证明完成的持久步骤继续，不从头重放 |

## V1 Future 场景

以下场景已具备源代码与fixture/contract覆盖，但在授权破坏性真实E2E完成前不得报告为正式发布验收通过。

| ID | Scenario | Phase 3a status |
| --- | --- | --- |
| AC-VM-003 | 由upmctl完成普通Worker安全stop/restart | IMPLEMENTED_SOURCE_E2E_PENDING |
| AC-VM-004 | 独立stop/restart k8s-1被拒绝 | IMPLEMENTED_SOURCE_E2E_PENDING |
| AC-VM-005 | cluster stop/start按固定顺序且完成全链路verify | IMPLEMENTED_SOURCE_E2E_PENDING |
| AC-NODE-001 | 添加下一个连续Worker并通过完整Guest Baseline、固定Kubespray scale和verify workflow | IMPLEMENTED_SOURCE_E2E_PENDING |
| AC-NODE-002 | 删除无本地数据的最高编号Worker | IMPLEMENTED_SOURCE_E2E_PENDING |
| AC-NODE-003 | 有Bound LocalPV时拒绝删除 | IMPLEMENTED_SOURCE_E2E_PENDING |
| AC-SAFE-001 | 非固定workflow的stale plan、状态漂移和审批缺失均被拒绝 | IMPLEMENTED_SOURCE_E2E_PENDING |
| AC-ADDON-001 | LVM、Prometheus、Engine、Platform执行真实后置验证 | NOT_APPLICABLE_CURRENT_PHASE |

## v0.1.3 纠正发布场景

| ID | Scenario |
| --- | --- |
| AC-REL-001 | 无精确Tag的开发构建从`RELEASE_VERSION=0.1.3`得到`0.1.3-dev`；精确Tag必须与该文件一致，非法版本或不一致Tag均失败关闭 |
| AC-REL-002 | 相同版本、runtime提交、`SHA256SUMS`和archive字节产生相同`candidateId`；任一输入变化、缺失、符号链接、清单篡改或实际摘要不一致均使验证失败；最终清单作为独立长期Release资产发布并由描述记录其SHA-256 |
| AC-REL-003 | 发布流程只创建新的`upmctl-v0.1.3`纠正发布，不移动、覆盖或复用v0.1.2 Tag、Release或Registry资产，且候选中不包含顺延至v0.1.4的产品功能 |
| AC-REL-004 | 完整门禁逐项接受授权执行与reviewer复核后提交的`human-local-tty` attestation，并拒绝test-auto伪提升、待补证状态、候选身份/提交/archive漂移及仅修改组级汇总的绕过；机器门禁验证attestation的结构、覆盖和绑定，不把未提交私有证据、真实TTY或reviewer身份宣称为机器已认证；门禁成功前不得创建v0.1.3 Tag或Release |
| AC-REL-005 | `.go-version`、`go.mod toolchain`和`versions.yaml release_toolchain`各自仅声明一次且均为`1.26.7`；固定工具链下的check、单元测试、race、vet、测试标签构建及发布脚本门禁全部通过，实际Go版本不一致时在构建archive前失败关闭 |

## 发布门禁

- 所有MUST需求有实现和测试映射。
- Go格式化、单元测试、静态检查和构建通过。
- JSON Schema示例可验证。
- 无默认密码、私钥、token或未脱敏日志进入输出。
- destructive E2E只能在专用fixture环境运行且需要显式开关。
- Legacy差异已记录，README没有扩大Spec范围。
- Phase 3a在Phase 2b2b2基础上新增普通Worker `k8s-3..k8s-8`的R2 `vm.stop`/`vm.restart`受控执行；Phase 3c及环境mutation workflow已完成源代码executor与journal实现，但真实E2E仍是发布门禁。不得宣称lifecycle resume会重放或继续命令，也不得扩大到`k8s-1`、R3 `k8s-2`单节点、Addon或MCP。
- `IMPLEMENTED_SOURCE_E2E_PENDING`场景不得报告为正式Release PASS，直到专用环境证据完成。
- Preflight只有在APPROVED及全部执行能力门槛满足时才可报告READY/true；`approvalStatus`只能是MISSING、APPROVED、CLAIMED、REVOKED、EXPIRED或INVALID。
- Plan审计、approval get/list和Preflight前后的控制面状态不得发生变化；adopt、grant、revoke只能写各自规定的单个本地控制面工件。
- 正常自动化、Skill和MCP不能写审批；本地OS和TTY观察证据不得被描述为独立强认证。为开发/测试流水线保留一个显式隔离的例外：仅`upmctl_test`构建、精确`UPMCTL_TEST_ENVIRONMENT_ID`、`UPMCTL_TEST_AUTO_APPROVAL=1`和强制`--log-file`可以写入带`test-auto-approval-v1`/`automated-audit`标签的测试Approval；该路径不得进入正常发布制品或生产环境。
- v0.1.3发布还必须满足AC-REL-001至AC-REL-005；`RELEASE_VERSION`或`ReleaseCandidate`都不能替代逐case真实验收。

## 测试分层

- Unit：参数、状态归一化、摘要、策略、解析器。
- Contract：JSON/JSONL、错误码、退出码以及PlanInspection、PlanValidation、PreflightResult、Approval、Revocation、Admission和ApprovalStatus Schema。
- Adapter：线程安全ScriptedRunner模拟有序Vagrant/virsh/kubectl输出、阻塞、取消和状态序列。
- Integration：临时工作区、Plan/Approval/Admission/Operation/journal原子持久化、安全读取、TTY策略、TTL/漂移、环境锁、幂等与故障注入。
- E2E：专用Rocky Linux/libvirt宿主机上的真实环境。
