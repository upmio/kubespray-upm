# Worker Node Lifecycle

## Add

只添加下一个连续编号普通Worker，每计划一个，总数不得超过8。

```text
observe/capacity/address checks
-> update planned topology
-> create VM without full provision
-> guest baseline
-> Kubespray facts
-> playbooks/scale.yml
-> Node Ready
-> addon reconciliation
-> verify
```

不得简单执行普通`vagrant up`触发最后节点上的完整Ansible provisioner。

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

Add成功需要VM、Guest、Node、CNI、DaemonSet、labels/taints、Addon和Managed State全部一致。Remove成功需要Node、inventory、VM、domain、受管磁盘和metadata均达到计划状态且其余集群健康。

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
