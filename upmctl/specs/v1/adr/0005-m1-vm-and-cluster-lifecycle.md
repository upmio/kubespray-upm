# ADR-0005: M1 VM and Cluster Lifecycle Boundary

状态：Accepted

## 背景

Legacy 安装脚本只在部署后提示 `vagrant halt`/`vagrant up`，没有实现工作负载安全、角色、顺序、恢复和后置验收。Vagrantfile 自带的回退默认值可以表达多个 control plane/etcd，但脚本生成的 NAT/Bridge `config.rb` 当前把两者都固定为一个。M1 不能依赖文件中的回退值或节点编号猜测现场角色，必须绑定最终生成的 Kubespray inventory。

## 决策

1. 节点角色只从 Plan 摘要绑定的 Kubespray inventory 闭包推导。M1只接受`k8s-1`为唯一`kube_control_plane`和`etcd`成员、`k8s-2`为UPM/存储约定节点、`k8s-3..N`为普通Worker的锁定拓扑；其他拓扑可以只读观察，但所有生命周期变更必须阻断。
2. 单节点普通Worker stop/restart为R2；`k8s-2`单节点stop/restart为R3；`k8s-1`不提供单节点stop/restart。普通Worker不能只凭编号判断，必须同时证明不属于`kube_control_plane`、`etcd`或UPM/存储约定角色。
3. stop 的唯一 VM 变更命令是 `<absolute-vagrant> halt NODE`；start 保持 ADR-0002 的 `<absolute-vagrant> up NODE --provider=libvirt --no-provision`。restart 是这两个受控动作的显式复合，不使用 `vagrant reload`。任何 `-f`、`virsh destroy`、provision 或参数透传均禁止。
4. 单节点 stop/restart 通过固定 kubectl cordon/drain 执行负载保护。restart 只在已证明新 boot ID、Node/CNI/关键 DaemonSet 健康且节点 Apply 前可调度时执行固定 uncordon；Apply 前已 cordon 的节点始终保持 cordon。stop 成功后节点保持 cordon。
5. cluster stop 是已批准的全面中断，不逐节点 drain，避免在即将全部停机的节点间反复迁移 Pod 并在最后节点上必然违反 PDB。它使用倒序、串行、客户机优雅停机，不改写 Node schedulability。
6. cluster start使用锁定角色串行启动：先启动`k8s-1`并验证唯一etcd、API和control plane健康，再启动`k8s-2`，最后按编号升序启动普通Worker并逐台验证。任何环境若观察到多control-plane或多etcd拓扑，M1必须在副作用前拒绝，不能套用这一固定顺序。
7. cluster restart 是同一 Operation 内的完整 stop 后 start，两个阶段共用不可变身份快照。stop 未全部完成时不进入 start；start 失败时不自动再次关机。
8. 不做事务级回滚。cordon/drain、逐台停机和逐台启动都是 journal 中的独立持久边界；失败保留现场并进入 `PARTIAL`/`INTERRUPTED`，只允许按本动作冻结的 resume 规则继续。

## 结果

M1 的 VM/cluster 生命周期不是一个通用 Vagrant 包装器。它只执行固定命令，但比 Legacy 脚本增加真实角色、工作负载、存储、etcd quorum、后置验收、幂等和恢复边界。
