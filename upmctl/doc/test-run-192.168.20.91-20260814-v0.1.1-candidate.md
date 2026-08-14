# 192.168.20.91 v0.1.1 候选版非 root 真实验收

## 运行元数据

| 字段 | 值 |
| --- | --- |
| runId | `v0.1.1-candidate-192.168.20.91-20260814` |
| executedAtUTC | `2026-08-14T02:48:04Z` 至 `2026-08-14T04:57:38Z` |
| host / platform | `192.168.20.91` / Rocky Linux 9 x86_64 (`linux/amd64`) |
| operator | `upmops`，非 root 运维用户 |
| workspace | `/home/upmops/upmctl-validation/run-20260813-kvm-e2e/bootstrap/kubespray-upm` |
| environment | `env-newhost-91`，`ACTIVE` / `MANAGED_VALID` |
| candidate | `/home/upmops/upmctl-validation/candidates/e0877856f-20260814T0350Z/upmctl` |
| version / source commit | `0.1.1-dev` / `e0877856f278736d270e216d76bf1f6f9c76055f` |
| candidate SHA-256 | `af71299f4db527070e9bef455f5bf728b327f0f9eb7ce0fb1fd15c8022b860bd` |
| validation tier | `rocky9-e2e-candidate`；不是已发布 Tag 制品 |
| maintenance window | `yes`；仅重启普通 Worker `k8s-3` |

## 非 root 接管和只读观察

`upmops` 通过人类控制 TTY 完成 `environment adopt`，request-id 为
`newhost-adopt-human-20260814-001`。接管后的 Managed State 权限为
`0600 upmops:upmops`，5 台 VM 的 Vagrant ID、libvirt UUID、Kubernetes Node UID 和
bootID 与接管前基线一致，证明接管没有重建或替换既有资源。

正式 `upmctl-v0.1.0` 在该非 root 用户下暴露了一个观察缺陷：主机默认 libvirt URI
为 `qemu:///session`，其中没有 domain；5 台受管 VM 实际位于 `qemu:///system`。
因此正式版的 8 条只读命令虽然均退出 0，但 `status=DEGRADED`、
`observationComplete=false`、`libvirtDomains=0`，并产生
`LIBVIRT_DOMAIN_STATE_UNAVAILABLE`。修复提交
`83f23da16314ed6c2ef183f64de07408e5a957bf` 将全部 virsh 观察显式绑定到本机
`qemu:///system`，不再依赖调用者的默认 URI 或临时环境变量。

最终候选 `e0877856f...` 在 `LIBVIRT_DEFAULT_URI` 未设置的非 root 会话中依次执行
`version`、`status`、`vm list`、`vm inspect k8s-3`、`node list`、`verify` 和
`report generate`，7/7 退出 0、stderr 为空且 JSON kind/request-id 正确。结果为：

- `HEALTHY`、`observationComplete=true`，发现 5 个 system libvirt domain；
- 5/5 VM 为 `RUNNING_HEALTHY`，5/5 Node 健康；
- `verify=VERIFIED`、`complete=true`，`report complete=true`；
- findings 为 0，未出现任何 `LIBVIRT_*_UNAVAILABLE`；
- 正式 v0.1.0 二进制和 Managed State 的前后 SHA-256 均未变化。

## 人类 TTY Worker 重启 E2E

在授权维护窗口中，对普通 Worker `k8s-3` 完成了完整链路：

```text
Plan -> human local-TTY Approval -> fresh Preflight -> Apply
     -> Operation -> post-operation status/inspect/node/verify/report
```

- Plan：`plan-3a9733a5cbbb8ed638ed70ae82290de3dd24812999524f75d25aebf6429556d5`；
- Approval：由人类在本地控制 TTY 完成，本文不保存 reason 或 challenge；
- fresh Preflight：`PASSED`；
- Operation：`operation-a6d4a898955d1f5155c743a84c9a19c8a0f3058bc29f5d0056442cc192497609`；
- 结果：`SUCCEEDED` / `TERMINAL`，journal `VALID`，23 条记录，最后完成
  `lifecycle-uncordon`；
- 固定流程完成 cordon、drain、halt、start、健康验证和 uncordon；
- libvirt UUID、Node UID 和 InternalIP 保持不变；bootID 从
  `2b97587c-d892-47b7-80e2-94360a05fae8` 变为
  `c78eaaf9-5aaa-4054-99dd-10f6e37b83d7`，证明 VM 实际完成重启；
- `k8s-3` 恢复为 `RUNNING_HEALTHY`、Ready 且可调度；CNI、DNS 和关键
  DaemonSet 健康；最终环境为 5/5 VM、5/5 Node 健康；
- 最终 `verify=VERIFIED` / `complete=true`，`report complete=true`，findings 为 0。

## 证据绑定

原始证据仅保存在测试主机的受限目录：

- 接管前稳定基线：
  `/home/upmops/upmctl-validation/run-20260813-kvm-e2e/evidence/baseline-20260813`；
- 正式版接管后只读复现：
  `/home/upmops/upmctl-validation/run-20260813-kvm-e2e/evidence/post-adopt-readonly`；
- system URI 修复候选回归：
  `/home/upmops/upmctl-validation/run-20260813-kvm-e2e/evidence/libvirtfix-d91adaa3` 和
  `/home/upmops/upmctl-validation/run-20260813-kvm-e2e/evidence/libvirtfix-1f406c2a`；
- 最终提交候选只读证据：
  `/home/upmops/upmctl-validation/candidates/e0877856f-20260814T0350Z/evidence`；
- `k8s-3` 生命周期证据：
  `/home/upmops/upmctl-validation/candidates/e0877856f-20260814T0350Z/evidence/lifecycle-restart-k8s-3`。

生命周期目录内 `SHA256SUMS` 自身的 SHA-256 为
`84ff50d27c029ad62df7e0d264e5567bc9073e3b2af956b9f38c5118c39a0577`；生命周期审计日志
`runtime-lifecycle.jsonl` 的 SHA-256 为
`e107d40083f40db55aa1c72cdb4a6b432868865f1e35853ab5b46de7fc49feba`，权限为
`0600 upmops:upmops`。

本记录只包含可公开审计的 ID、结果、路径和摘要，不包含密码、SSH 私钥、kubeconfig、
token、Approval reason 或 challenge。

## 判定与边界

本轮结论为 `VERIFIED_REAL_E2E`，证明上述源码提交构建的 `linux/amd64`
`rocky9-e2e-candidate` 能在 Rocky Linux 9 上由非 root 管理员正确接管并观察
Vagrant/libvirt/Kubernetes 环境，并通过人类 TTY 完成普通 Worker 的受控重启。

该结论是 v0.1.1 候选的补充证据，不覆盖 release catalog 中已有的 canonical `PASS`，
也不自动认证后续 Tag/archive。Darwin arm64 和 Linux arm64 未执行本轮真实 E2E；Addon、
MCP、通用 VM create/destroy 和任意参数透传仍不在 M1 支持范围。
