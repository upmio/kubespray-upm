# Vagrant VM Lifecycle

## 只读观察

`vm list/status/inspect`聚合：受管拓扑、Vagrant machine状态、`.vagrant`中的libvirt UUID、libvirt domain状态、IP、SSH可达性、Kubernetes Node状态、资源规格和当前操作。

状态枚举：

```text
RUNNING_HEALTHY RUNNING_DEGRADED STARTING STOPPING STOPPED
PROVISIONING PROVISION_FAILED MISSING ORPHANED INCONSISTENT UNKNOWN
```

## Phase 1b字段来源

| 字段 | 来源 |
| --- | --- |
| name/index/expected/role | 安全解析的锁定config.rb |
| vagrantState | `vagrant status --machine-readable` |
| libvirt UUID/state/domain | 受限metadata读取、`virsh --connect qemu:///system domstate/dominfo` |
| Kubernetes Ready/UID/InternalIP | 摘要绑定kubeconfig的Node JSON |
| CPU/内存 | `virsh --connect qemu:///system dominfo`，不可用时回退到声明配置 |
| SSH endpoint | 可信工作区`vagrant ssh-config`；仅固定执行`vagrant ssh NODE -c true`成功后状态为`reachable` |

所有 `virsh` 观察必须固定使用 C locale，避免宿主机语言改变 `domstate`、`dominfo` 和磁盘
输出的机器语义。`domstate` 只接受 C locale 的稳定状态枚举；未知、本地化或未来未建模值必须
转为 `unknown`、标记来源不可用并产生结构化 finding，不能停留在 endpoint 已配置后静默把
观察报告为完整。
| block devices | `virsh --connect qemu:///system domblklist --details`，只报告观察结果，不声明归属或可删除性 |

M1 的 libvirt 连接契约仅支持本机系统连接 `qemu:///system`。全部只读 `virsh` 观察必须显式传入 `--connect qemu:///system`，固定 Vagrant mutation 必须使用同一 URI；非 root 用户默认的 `qemu:///session`、`qemu+ssh://...` 等远程连接和其他 URI 均不在支持范围内，也不得由调用方参数或环境覆盖。

单一来源不可用时必须返回`unknown`和finding，不能虚构健康。Phase 1b只允许固定、无参数注入的`true`命令探测SSH认证和Guest可达性；仅有endpoint配置仍不能判定`RUNNING_HEALTHY`。探针不读取Guest文件、不使用sudo、不接受用户命令，也不判断磁盘是否可删除。

同一canonical workspace上的Vagrant/libvirt provider不得被两个`upmctl`进程同时进入。CLI必须在已有workspace目录文件身份上取得本地跨进程排他访问窗口：`vm list/status/inspect`持有完整观察窗口，固定Vagrant mutation和`vm ssh`也使用同一窗口。该协调不得创建或修改`.upmctl`、Plan、Approval、Claim、Operation或任何目标环境资源；调用方指定`--timeout`时，等待必须服从该取消边界，避免将Vagrant的并发暂态错误伪造成`RUNNING_DEGRADED`。

## Start

### Phase 2b2b1支持范围（历史）

Phase 2b2b1只执行已经存在且已由Managed State绑定的普通Worker VM：

- action必须为`vm.start`，riskLevel必须为R1。
- target只允许字面值`k8s-3`至`k8s-8`，且config、Vagrant拓扑、Managed State和Kubernetes身份都必须证明其role为普通Worker。
- provider必须为libvirt，`.vagrant/machines/<node>/libvirt/id`中的唯一UUID必须与Managed State及现有libvirt domain完全一致。
- VM必须是同一个已存在实例，Vagrant和libvirt均能一致证明它处于可启动的停止状态；`MISSING`、`ORPHANED`、`INCONSISTENT`、`UNKNOWN`、正在转换、metadata不完整或domain不存在时拒绝，不能借start隐式create/recreate。
- Plan、Approval、fresh observation和三个basis摘要必须通过[State, Plan and Safety](state-and-safety.md)规定的Apply门禁，并先持久化Operation intent、PlanClaim和`STEP_RUNNING`事件。

`k8s-1`、`k8s-2`和任何非普通Worker目标即使拥有R1 Plan也必须拒绝。Phase 2b2b1不支持stop、restart、cluster start、node add/remove、create、destroy、provision、reconcile或reprovision，也不支持force、provider切换、参数透传和任意命令执行。

### 唯一变更命令

唯一允许的目标环境变更调用是：

```text
<absolute-vagrant-path> up NODE --provider=libvirt --no-provision
```

执行器必须直接启动绝对路径指向且已通过能力检查的Vagrant二进制，不经shell、不依赖`PATH`解析，argv必须严格为`[up, NODE, --provider=libvirt, --no-provision]`且顺序固定。`NODE`只能来自已校验Plan中的上述字面节点集合，不能拼接、展开或作为额外参数。不得增加`--force`、`--provision`、`--destroy-on-error`、provider参数、环境变量参数或任何用户输入的flag。

命令的cwd必须是Environment记录的canonical workspace；执行前必须再次确认该目录与Plan、Managed State和锁绑定的是同一文件身份。执行器使用固定最小环境白名单，不继承代理、Vagrant参数、Ruby选项、shell函数或其他可改变执行语义的调用方环境；需要的`HOME`、Vagrant/libvirt连接配置和locale必须来自已验证的安装配置。缺少必需环境时拒绝，不能回退继承整个父进程环境。

stdout/stderr必须分别有界采集、按运行日志规则脱敏并记录截断事实；不能把命令输出作为shell输入。超时或context取消必须终止整个受控进程组，随后用独立、有界的只读观察判断事实；无法证明最终状态时记录`INTERRUPTED`，不能仅因进程已退出就重放。

`--no-provision`是强制安全边界。Start不得运行provisioner、Kubespray、Ansible、kubectl变更、Guest脚本或任意SSH命令；SSH观察仍只允许固定的`vagrant ssh NODE -c true`探针。不得修改Vagrantfile、config、metadata、Kubernetes Node对象、cordon状态、label、taint或工作负载。

### 后置条件

Vagrant调用结束后必须执行新的、仅针对该NODE的有界轮询观察。总等待固定为10分钟、轮询间隔固定为5秒，CLI参数不能覆盖；只有同时证明以下条件才可记录`SUCCEEDED`：

1. canonical workspace、config、Managed State和目标身份仍与Operation绑定一致。
2. Vagrant machine报告running，libvirt domain报告running，且domain UUID仍是Apply前绑定的同一UUID。
3. 可信`ssh-config`可取得且固定`true`探针成功，证明Guest可达。
4. Kubernetes中是同名且同UID的既有Node，InternalIP与受管实例一致，Ready为`True`。
5. 该节点所需CNI和明确的关键DaemonSet恢复到既定健康条件；Calico要求`calico-node`，Cilium要求`cilium`，未启用Cilium kube-proxy replacement时还要求`kube-proxy`。无关Addon DaemonSet不进入本动作的成功门禁；观察期间没有身份冲突或orphan finding。

等待domain、SSH、Node Ready、CNI和DaemonSet必须使用产品固定的有界阶段超时和总超时；CLI不能覆盖等待命令或注入探针。任一轮观察发现domain UUID、Node名称/UID、InternalIP或cordon状态漂移时必须立即终止轮询，后续健康观察不能覆盖身份漂移。Start不会自动uncordon：Apply前已cordon的节点必须保持cordon，未cordon节点也不得被改写；调度状态原样进入Operation结果和finding，不能通过隐式Kubernetes写操作“修复”。

若新的观察发现目标已running但后置条件未全部满足，结果为`PARTIAL`且不得静默restart、stop、provision或uncordon。若能证明仍是原实例且仍`STOPPED`则为`FAILED`；身份漂移或无法证明最终状态时为`PARTIAL`/`INTERRUPTED`并保守阻止。Vagrant退出码只作为journal证据，不能替代上述现场事实。

健康running VM在规划阶段返回`NOOP`且不产生可Apply Plan。若从Plan创建到Apply之间目标已变为running，则属于Observed State漂移，Apply必须在执行器调用前`BLOCKED`，不能把旧Plan转换为隐式NOOP或对running但不健康的VM执行start。

## M1 Stop 和 Restart

### Phase 3a当前交付边界：受控普通Worker执行

`plan vm stop --node NODE` 和 `plan vm restart --node NODE`仍是只读证据收集与控制面Plan写入；Plan创建本身不会执行 `kubectl cordon/drain/uncordon`、`vagrant halt/up`、virsh电源操作、SSH命令或legacy Shell。Phase 3a已将满足全部门槛的R2 Plan接入受控执行闭环：仅受管libvirt普通Worker `k8s-3..k8s-8`可由本地人类控制TTY批准，并在fresh Preflight为`READY`后进入Admission、Apply和durable Operation。

- stop的唯一工作流是`cordon -> drain -> halt`；成功后目标保持cordoned；
- restart只在stop三步均有durable receipt与后置条件后执行`start -> health/new boot ID verification -> uncordon`；
- `k8s-1`始终拒绝单节点lifecycle；R3 `k8s-2`及非精确allowlist目标保留只读Plan，不得进入Approval、Admission、Apply或Operation；
- 任一inventory、identity、disruption、boot ID或初始schedulability证据未知、漂移或不安全时fail-closed；成功生成Plan不等于已批准或已改变环境。

以下唯一变更序列、后置条件和失败边界是Phase 3a已实现的源代码契约；真实E2E仍须在明确授权维护窗口完成，不能据此宣称已经通过测试环境验证。

### 角色与风险

节点角色必须来自 Plan 绑定的 Kubespray inventory，并在 Apply 内再次安全解析：

- M1 只接受 inventory 能证明 `k8s-1` 为唯一 `kube_control_plane`/`etcd`、`k8s-2` 为 UPM/存储约定节点、`k8s-3..N` 为普通 Worker 的锁定拓扑；其他拓扑只读，不可执行生命周期变更。
- 普通 Worker stop/restart 为 R2；`k8s-2` 因其 UPM/存储约定角色为 R3，并且只有本地数据和平台影响检查通过才能计划。
- `k8s-1` 是 M1 首要恢复节点，不支持单节点 stop/restart，只能进入 cluster stop/restart。

角色、inventory 成员集、Node UID/InternalIP、domain UUID、boot ID、schedulable 状态和受影响 Pod/存储摘要必须进入 Plan basis。

### 固定前置检查

Plan 和 Apply 的 fresh preflight 都必须以结构化 Kubernetes 查询完成以下检查；未知、查询不完整或摘要漂移均阻止：

1. 目标 VM running/healthy，Vagrant metadata、libvirt UUID/domain 与 Managed State 闭环一致。
2. 同名 Node UID、InternalIP 和角色一致，当前无其他 mutation Operation。
3. 每个静态 Pod 或不受 controller 管理的 Pod 都阻止；DaemonSet Pod 只在 drain 中忽略，不删除。
4. PDB 允许所有预计 eviction，且其他可调度节点的 CPU、内存、ephemeral-storage、taint/toleration、affinity 和拓扑约束能承载工作负载。
5. 受影响 Pod 不得挂载绑定目标节点的 LocalPV；不得使用 hostPath，除非该 Pod 是已知系统 DaemonSet 且不持有业务数据。PV/PVC、StorageClass、CSI node affinity 和 VolumeAttachment 必须可完整观察。
6. `k8s-2` 必须额外检查 UPM/存储约定工作负载、本地磁盘与存储拓扑；未知或不可迁移数据固定阻止。
7. drain 会丢失的 `emptyDir` Pod 和数据量必须列入 Plan impact；无法完整枚举时拒绝。

### 唯一变更序列

单节点 stop 使用固定顺序：

```text
<absolute-kubectl> --kubeconfig <bound-kubeconfig> cordon NODE
<absolute-kubectl> --kubeconfig <bound-kubeconfig> drain NODE --ignore-daemonsets --delete-emptydir-data --timeout=10m
<absolute-vagrant> halt NODE
```

kubectl/vagrant 均直接以固定 argv 调用，不经shell；`NODE` 只来自不可变 Plan，kubeconfig、cwd 和绝对可执行文件均已绑定。禁止 `--force`、`--disable-eviction`、`--grace-period=0`、`vagrant halt -f`、`virsh shutdown/destroy`、参数透传和用户自定义超时。drain 的 10 分钟、halt 的 5 分钟及停机观察的 2 分钟/5 秒轮询是产品常量。

stop 只有在 Vagrant 报告 poweroff、libvirt domain 报告 shut off、SSH 探针不可达、UUID 不变、Node 已 cordon 且配置/受管身份不漂移时才是 `SUCCEEDED`。Node Ready 变为 False/Unknown 是观察证据，但不能因 kubelet 状态传播延迟将已证明安全停机的 VM 误报 running。

restart 复用上述 stop，然后执行 ADR-0002 的固定 start 命令和 10 分钟后置轮询。它不得使用 `vagrant reload`。除 start 后置条件外，必须证明 Kubernetes Node `status.nodeInfo.bootID` 与 Apply 前不同。若 Apply 前节点可调度，在全部健康条件成立后才执行：

```text
<absolute-kubectl> --kubeconfig <bound-kubeconfig> uncordon NODE
```

Apply 前已 cordon 时禁止 uncordon。

### 失败、补偿与 resume

- cordon/drain 已产生任何变化后失败为 `PARTIAL`，保留 cordon 和现场；不自动 uncordon。
- halt 非零/超时后必须 fresh observe：已证明停机为成功，仍 running 且身份明确为 `FAILED`，状态不明为 `INTERRUPTED`。不得 force poweroff。
- restart 已停机但未恢复健康为 `PARTIAL`/`INTERRUPTED`，不得再次 halt/up、回退 boot 或 uncordon。
- Phase 3a lifecycle Operation不支持resume；它必须返回capability-unavailable，绝不猜测、继续、重放或补偿已有cordon、drain、halt、start或uncordon边界。身份漂移、journal边界不明或无法证明前一命令是否启动时同样固定阻止。
- cancel 只在安全步骤边界停止后续工作；若外部命令正在运行，取消进程组后必须重新观察并以 `INTERRUPTED`/`PARTIAL` 记录。cancel 不回滚 cordon、eviction 或电源状态。

## M1 Cluster Start/Stop/Restart

### Cluster stop

cluster stop/restart 为 R3 全集群中断。Plan 必须枚举全部受管 VM、角色、UUID、Node UID/InternalIP、boot ID、本地数据和预计中断，并在 Apply 前确认全集群当前健康、无其他 Operation、无节点身份漂移且没有进行中的 Kubernetes/etcd 成员变更。

cluster stop 不执行 cordon/drain：这是已批准的全面中断，逐节点驱逐只会反复迁移 Pod，并在最后容量上必然违反 PDB。它不改写原 schedulability，只按锁定 inventory 的倒序对每台执行固定 `vagrant halt NODE`：

```text
k8s-N .. k8s-3 (ordinary workers)
k8s-2 (UPM/storage convention node)
k8s-1 (the only control-plane/etcd member, last)
```

每一台都必须在进入下一台前证明 Vagrant poweroff、libvirt shut off、SSH 不可达、UUID 不变。在 API 仍可用的阶段同时检查 etcd/control-plane 健康；进入预期失去 quorum/API 的最后阶段后，只使用预先绑定的本地 Vagrant/libvirt 身份，不把 API 不可用误报为未完成。成功必须证明所有受管 domain 已停机、均未丢失/重建，且 Managed State/config 未变。

任一非首要节点停机失败必须立即停止序列并尽量保留 control plane。不自动重新启动已停 VM；一旦至少一台已停即为 `PARTIAL`，边界不明为 `INTERRUPTED`。

### Cluster start

cluster start 只允许对同一受管身份集的全停机集群规划；部分 running、UUID 缺失/变更、未知 domain 或 inventory 漂移均阻止，不把 start 用作 reconcile。所有 VM 使用固定 `vagrant up NODE --provider=libvirt --no-provision`并串行启动：

```text
1. start k8s-1; verify same UUID, libvirt/Vagrant/SSH, the single expected etcd member, API and control plane
2. start k8s-2; verify its same identity, Node Ready and required platform/storage node health
3. start ordinary workers k8s-3..N in ascending index and verify each node
4. run full cluster verify
```

每台 VM 使用 10 分钟的固定 VM/SSH 超时，并在下一台之前满足它的角色健康条件。最终 verify 固定检查：唯一预期 etcd member、API/control-plane/DNS 健康、全部同 UID/IP Node Ready、CNI、规定 DaemonSet、节点网络、非预期 Pod 故障和原 schedulability 均满足，才可 `SUCCEEDED`。start 失败不得停止已启动 VM。

### Cluster restart 与恢复

cluster restart 是单一 R3 Operation：先完整 cluster stop，只在全部 VM 已证明停机后进入 cluster start。它共用同一个 Plan 身份快照，最终要求每个 Node boot ID 变化并通过全集群 verify。stop 阶段失败时不进入 start；start 阶段失败时不自动关机。

cluster resume 必须依据每节点的 durable step receipt 和 fresh Vagrant/libvirt/SSH/Kubernetes 观察继续第一个未证明完成的节点；不得从头重放。已 running 的节点只能继续后置验收，已停机的节点才能执行一次 start。任一 UUID/Node UID/InternalIP/inventory 漂移、未知电源状态或无法证明命令边界时阻止。

## SSH

`vm ssh NODE`仅支持受管running VM和真实交互TTY。禁止`--command`、stdin脚本、自动sudo、后台模式、Skill和MCP调用。它是break-glass入口，不提供命令级审计保证。

## Create、Destroy和Provision

- 不公开VM create/destroy。
- Create仅是node add内部步骤。
- Destroy仅是node remove、cluster destroy或失败add清理的内部步骤。
- 内部动作`guest bootstrap`只允许新建或PROVISION_FAILED VM，不是公开CLI命令。
- 已加入集群节点的维护预留命名为`node reconcile`。
- 使用锁定安装期配置重新应用整个集群预留命名为`cluster reprovision`。
- `node reconcile`和`cluster reprovision`需要独立Spec后才能进入命令树；不得调用原始`vagrant provision`或透传任意provisioner。
