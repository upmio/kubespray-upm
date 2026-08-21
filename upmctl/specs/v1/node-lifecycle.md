# Worker Node Lifecycle

## Add

只添加下一个连续编号普通Worker，每计划一个，总数不得超过8。由于该工作流可能初始化
声明的数据盘，当前 `node.add` 风险固定为 R3；`node.remove` 与两种独立 recovery 仍为 R2。

```text
observe/capacity/address checks
-> update planned topology
-> VAGRANT_UP_NO_PROVISION
-> VAGRANT_GUEST_BASELINE
-> KUBESPRAY_FACTS
-> KUBESPRAY_SCALE
-> VERIFY_NODE_ADD
```

新Plan和新Operation必须精确包含上述五步。`VAGRANT_UP_NO_PROVISION`固定执行
`vagrant up NODE --provider=libvirt --no-provision`；不得简单执行普通`vagrant up`触发
最后节点上的完整Ansible provisioner。

`VAGRANT_GUEST_BASELINE`是独立副作用和receipt边界。它只允许下列命名 provisioner：

```text
upmctl-rocky-network
upmctl-safe-storage-vg       # 仅 createVolumeGroup=true 时
upmctl-disable-swap
upmctl-disable-firewalld
upmctl-set-rtc-utc
upmctl-set-timezone
```

启用VG时固定 argv 是
`vagrant provision NODE --provision-with upmctl-rocky-network,upmctl-safe-storage-vg,upmctl-disable-swap,upmctl-disable-firewalld,upmctl-set-rtc-utc,upmctl-set-timezone`；
未启用VG时精确省略 `upmctl-safe-storage-vg`。它包含节点网络/DNS、swap、firewalld、时钟
和声明的数据盘VG基线，但明确排除泛化 `shell`、`ansible` 和完整Kubespray provisioner。
调用方不能选择provisioner、追加参数或替换命令。

配置要求创建VG时，在任何 baseline mutation 前必须先执行固定只读
`vagrant ssh NODE -c STORAGE_PRECONDITION_PROBE`，并把
`TargetObservation.storagePrecondition` 作为 `phase=STORAGE_PRECONDITION` journal证据
持久化且纳入Operation digest。证据至少包含：

- expected count、expected byte size、expected target VG、matched stable-ID count和目标VG存在性；
- 每个目标的stable ID、解析后的device、byte size、是否root/mounted/含signature/已有PV及已有VG；
- `complete`和稳定finding codes。

目标只能是配置声明数量的连续
`/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_drive-ua-disk-volume-N`（N从0开始）。映射必须恰好
匹配且唯一，容量必须逐字节相等，目标不得是root或mounted设备、不得含任何签名/文件系统、
不得是已有PV或属于任何VG，目标VG也不得已存在。缺失、额外、重复、未知或任一不安全结果
必须以`ENVIRONMENT_STORAGE_PRECONDITION_FAILED`终结为`PARTIAL/MAY_HAVE_STARTED`；由于VM
已经创建且 journal 已进入Guest Baseline步骤，不得把该失败降级为无副作用。

`upmctl-safe-storage-vg`在脚本内对同一stable-ID allowlist做fail-closed TOCTOU复核，然后只对
精确设备数组执行`pvcreate`和`vgcreate`。禁止扫描全部非root磁盘、接受`/dev/sdX`式调用方
目标、自动复用/扩展已有VG、force、wipe或忽略失败。

命名 provisioner exit 0之后必须再通过固定
`vagrant ssh NODE -c READ_ONLY_PROBE`取得新的、有界、结构化观察；原始stdout/stderr不进入
Operation journal。结构化证据至少包含expected/observed timezone、LocalRTC、NTP、
NTPSynchronized、chronyd active/enabled、swap disabled、firewalld inactive、是否要求VG、
期望VG、已观察VG和稳定finding codes。

Guest Baseline只有在证据完整且同时满足下列条件时才可保存`STEP_COMPLETED`并进入facts：

- observed timezone等于typed EnvironmentConfig，并与legacy `config.rb`绑定值一致；
- `LocalRTC=no`，NTP active且synchronized，chronyd active且enabled；
- swap disabled，firewalld inactive；
- 配置启用数据盘并要求创建VG时，期望Volume Group已存在。

存储前置、命令、超时、结果、探针、证据或任一条件失败/未知/不完整时，VM创建已经完成，
因此Operation必须终结为`PARTIAL`、`sideEffectState=MAY_HAVE_STARTED`；不得执行
`KUBESPRAY_FACTS`、`KUBESPRAY_SCALE`或最终verify，也不得自动补偿、重放或改用底层命令。

历史四步node.add Plan仍可由`plan get`做不可变审计读取，但`plan validate`和Preflight必须
返回`UPMCTL_PLAN_CONTRACT_STALE`并保持`executionAvailable=false`/`applyDecision=BLOCKED`；
它不能获得新的Approval、Claim或Apply，管理员必须基于fresh现场生成新五步Plan。历史四步
Operation仍可由`operation get`验证摘要并读取journal，但当前二进制不得创建、发布、resume
或重放这种Operation；所有新node.add Operation必须使用五步合同。

## Remove

只删除当前最高编号普通Worker，每计划一个，总数不得低于3。禁止删除`k8s-1`、`k8s-2`和中间编号节点。

```text
PDB/workload/storage/capacity checks
-> cordon/drain
-> playbooks/remove_node.yml
-> confirm Kubernetes Node absent
-> update inventory/topology
-> internal Vagrant destroy
-> remove owned disks/metadata
-> addon reconciliation
-> verify
```

发现Bound LocalPV、hostPath、未知磁盘数据、不可驱逐Pod、剩余容量不足或VolumeAttachment无法释放时硬拒绝。V1不自动迁移本地数据，不支持失联节点强制删除。

## 成功

Add成功需要R3五步receipt完整；配置要求VG时还需mutation前的安全存储allowlist证据完整；
Guest Baseline结构化后置证据满足上述全部条件，并且VM、Guest、
Node、CNI、DaemonSet、labels/taints和Managed State全部一致。Remove成功需要Node、inventory、
VM、domain、受管磁盘和metadata均达到计划状态且其余集群健康。

## 普通 node.remove 的本地 publication 崩溃续接

这不是公开的 `operation resume`，也不是 `recover-remove`。它只覆盖普通
`node.remove` 已经保存成功的 VM-destroy receipt 后，在下列四份 allowlist
文件的原子 publication 期间发生进程崩溃的窗口：Kubespray inventory、
`vagrant/config.rb`、typed EnvironmentConfig 和 `.upmctl/state.json`。其中
`state.json` 固定为最后一个 canonical artifact。

管理员只能重复执行**同一个已 Claim 的** `apply --plan-id PLAN_ID`；不得生成
新 Plan、重新 Approval、调用 `operation resume` 或直接运行底层工具。实现先验证
同一 Plan/Approval/Claim/Operation、target、原始 lock ID/token、manifest、active/
committed marker 和每份 before/after digest，再在同一 lock ID 的更高 token 下从
`PREPARED`、`ACTIVE`、`COMMITTED` 或 `COMMITTED_ACTIVE` 收敛。本地续接仅能：

```text
roll forward the exact four canonical files
-> fresh read-only Vagrant/libvirt/Kubernetes absence proof
-> append only missing destroy/verify journal suffix events
-> synthetic read-only environment verify
-> terminal projection
```

若 destroy-step `POST_EXECUTION` 已保存 publication fencing，不得再次推进该
publication token。Plan/Approval TTL 在 Claim 已存在后不会授权新操作，也不会阻止
该同一 Operation 的上述 suffix 收敛。任何 manifest、Plan、Approval、Claim、
Operation、target、fencing、marker、文件摘要或只读三源缺失证明不精确时必须停止，
不得重放 VM destroy、Kubespray、Ansible 或 kubectl mutation。

## 终态失败后的独立 Recovery Plan

node Operation 不支持 `operation resume`。只有同Environment、同target且状态为
`PARTIAL`/`INTERRUPTED`的旧Operation，才可通过显式
`plan node recover-add|recover-remove --operation-id OPERATION_ID [--node NODE]`
生成新的30分钟R2 Plan。新Plan绑定旧Operation、fresh Config/Managed State/Observed State、
inventory和固定步骤，仍须本地人类TTY Approval、fresh READY Preflight、一次性Claim、
Environment锁和独立durable Operation；禁止猜测、重放旧Operation或自动补偿。

`recover-add`只清理当前尾部的partial add：旧journal必须证明VM边界已经成功且VM身份仍可
观察。若Kubernetes Node仍存在，固定执行remove-node后destroy；若Node已不存在，fresh缺失
证据要求跳过remove-node，不能重放。成功后目标VM/Node及尾部inventory/config/Managed State
均消失。它不是普通node.remove或任意节点清理入口。

`recover-remove`只修复终态旧Operation绑定、fresh观察证明VM和Node已消失，但inventory或
Managed State发布未完成的边界。它仅发布allowlist内的本地topology状态，不调用Vagrant、
Ansible或kubectl mutation，也不是失联节点强制删除入口。错误Operation、非终态、
action/env/target不匹配、identity/basis漂移或观察不完整必须在新Operation或目标副作用前拒绝。
