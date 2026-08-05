# `cluster.start` 真实验证记录（2026-08-05，远端观测中断）

本记录保留一次真实 `cluster.start` Apply 在测试主机极端负载下失去 SSH 可观测性的证据。
它不是成功验收，也不把已返回的 Vagrant 命令回执解释为完整 Operation 成功。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 测试候选 | `/root/upmctl-test/bin/upmctl-rc5-postcondition-20260805-test-linux-amd64` |
| 报告目录 | `/root/upmctl-test/reports/g5-cluster-lifecycle-20260805` |
| Plan | `plan-34778c1e9c0d90a17899f228d9a95e370735d6e8a8560909d5cba26f049fd12b` |
| Approval | `approval-e3baf50588d4eedebab5e9cec8ad447969f29c667ad4597b86c8b02a0e32d` |
| Operation | `operation-e7b99f3742a67124ae46a0d8a722bf54b8b2b3d4bc3ae5553f9771a170beb1bb` |
| Apply requestId | `g5-start-apply-20260805` |

测试 Approval 是带精确环境授权和私有 runtime 日志的隔离 `upmctl_test --test-auto` 入口，
只能证明功能性测试意图，不替代发布所需的人类本地 TTY Approval。

## 1. Plan、Approval 和 Preflight

三步均在远端成功落盘：

```text
Plan disposition=ACTION_REQUIRED risk=R3 blockers=[]
Approval decision=APPROVED policyVersion=test-auto-approval-v1
Preflight preflightStatus=PASSED applyDecision=READY executionAvailable=true blockers=[]
```

Plan 过期时间为 `2026-08-05T10:19:52.560907599Z`。Apply 于
`2026-08-05T09:51:50.878447199Z` 进入 runtime 日志。

## 2. 已知的 Operation journal 证据

在远端 SSH 仍可观测时，最后一条 journal 为：

```text
sequence=28
payload.type=COMMAND_COMPLETED
payload.stepId=cluster-07-start
payload.outcome=EXITED
payload.exitCode=0
payload.finishedAt=2026-08-05T09:57:59.905158574Z
```

前六台及第七台的固定 `vagrant up NODE --provider=libvirt --no-provision` 命令均曾返回
exit `0`。此后用于全量 Vagrant/libvirt/Kubernetes 观察和健康后置条件的 SSH 会话长期
无返回；主机端口仍可建立 TCP，但新的 SSH 会话在 banner 阶段被远端关闭，节点 SSH
也同样不可观测。

本地控制连接在等待超过 50 分钟后断开，SSH 返回 `255`。没有发送第二个 Apply、
`virsh`、`kubectl`、Vagrant 补偿命令或手工修改 `.upmctl`。因此当前结果必须标记为
`INTERRUPTED/UNKNOWN`，不能标记为 `SUCCEEDED`、`VERIFIED` 或 `ACTIVE`。

## 3. 恢复要求

测试主机恢复管理面后，第一步只能读取同一个 Operation：

```bash
upmctl operation get \
  operation-e7b99f3742a67124ae46a0d8a722bf54b8b2b3d4bc3ae5553f9771a170beb1bb \
  --workspace /root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm \
  --output json --request-id g5-start-operation-recover-20260805 \
  --log-file /var/log/upmctl/runtime.jsonl
```

依据 `status/phase/terminal/journal.integrity` 和现场快照决定是否进入受控
`operation resume`；不得重新运行原 Plan 的 `apply`，也不得用 `vagrant up`、`virsh start`
或 `kubectl` 猜测性补偿。只有 fresh recovery observation 证明身份、UUID、Node UID/IP、
电源状态和健康后置条件后，才能继续测试并重新记录 `verify/report`。

## 4. 当前发布判定

本记录不改变既有 G5 `PARTIAL_REAL_E2E` 和整体 `NOT_RELEASE_READY`。在取得完整成功的
`cluster.start`、`cluster.restart` 闭环、人类 TTY Approval 证据、干净提交和正式制品前，
不得创建 `upmctl-v0.1.0` tag 或对外发布。
