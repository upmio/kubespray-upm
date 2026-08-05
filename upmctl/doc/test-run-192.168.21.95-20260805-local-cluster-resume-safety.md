# cluster lifecycle resume 本地安全验证（2026-08-05）

本记录覆盖固定 `cluster.start/stop/restart` Operation resume 的本地 fixture 和并发
安全边界；它不替代 Rocky Linux/libvirt 测试环境的真实破坏性 E2E，也不改变正式
release gate。

## 验证范围

| 场景 | 预期 |
| --- | --- |
| 已完成 step 有成功 durable receipt | resume 只追加 recovery/step-completed，并继续首个未证明 step，不重复已完成 Vagrant |
| VM/libvirt identity 漂移 | 在 recovery journal 写入前拒绝，保持 hash-chain 和目标环境不变 |
| 未知命令 receipt | 保持 `INTERRUPTED`，只记录 fresh recovery observation，不重放命令 |
| 两个并发 resume | 环境锁和递增 fencing 保证只有一个 recovery attempt，另一个在终态后拒绝 |

## 命令与结果

在 `upmctl/` 模块目录执行：

```bash
go test ./internal/app -run 'TestClusterStopResume(IdentityDrift|UnknownReceipt|ConcurrentCallsAreFenced)' -count=1
go test -race ./...
```

结果：

```text
TestClusterStopResumeIdentityDriftFailsClosedBeforeRecoveryJournal  PASS
TestClusterStopResumeUnknownReceiptRemainsInterruptedWithoutReplay  PASS
TestClusterStopResumeConcurrentCallsAreFenced                       PASS
go test -race ./...                                                   PASS
```

本地测试只使用 `internal/testkit` 的精确命令脚本和临时工作区；没有调用真实
Vagrant、virsh、kubectl、SSH，也没有写入测试环境。

## 发布判定

该记录的状态为 `VERIFIED_LOCAL`。真实测试环境的 `cluster.start` 仍处于
`INTERRUPTED/UNKNOWN`，待 `192.168.21.95` 管理面恢复后必须先运行同一 Operation 的
`operation get`，再依据 journal 和现场决定是否执行受控 `operation resume`。在此之前
不得把 cluster lifecycle 标记为完整成功，也不得创建 `upmctl-v0.1.0` tag。
