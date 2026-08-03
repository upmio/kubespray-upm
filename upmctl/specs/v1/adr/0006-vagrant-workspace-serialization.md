# ADR-0006: Vagrant Workspace Serialization

状态：Accepted

## 背景

真实 Rocky/libvirt 环境证明，两个独立 `upmctl` 进程同时在同一工作区运行
`vagrant status --machine-readable` 时，vagrant-libvirt 可能返回非零或不完整输出。
若将该暂态错误直接投影为 VM 状态，就会出现一个调用报告
`VAGRANT_STATUS_UNAVAILABLE` / `RUNNING_DEGRADED`，而同时的 `verify` 仍报告集群健康的矛盾结果。

## 决策

1. 所有由 `upmctl` 发起的 Vagrant 访问按 canonical workspace 串行化，包括完整 VM
   观察窗口、固定 Vagrant mutation 和人类 `vm ssh`。
2. 锁使用已存在 workspace 目录的本地 advisory flock，不在 workspace 创建锁文件，也不修改
   `.upmctl`、Plan、Approval、Claim、Operation 或目标环境。
3. `vm list/status/inspect` 在整个 Vagrant 读取序列中持锁，以得到单一连贯快照；mutation
   executor 和交互 SSH 使用相同身份，因此不会与观察并发进入 Vagrant。
4. 调用方的 context/`--timeout` 是取消边界。只读观察达到产品等待上限时返回稳定
   `UPMCTL_VAGRANT_BUSY`，调用方取消时仍返回 `UPMCTL_INTERRUPTED`；不得把锁竞争降级为
   `VAGRANT_STATUS_UNAVAILABLE`。

## 后果

并发管理员/CI读取会排队而不是竞争 Vagrant provider。该协调只解决 upmctl 自己的进程间访问，
不声称能控制用户直接运行的 Vagrant 或其他外部工具；因此运维手册仍要求所有支持范围内的操作
通过 upmctl 执行。
