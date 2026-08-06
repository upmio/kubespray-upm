# upmctl v0.1.0 首发前真实验收记录（2026-08-06，rc7）

本记录是首发候选制品在 Linux/libvirt 测试环境的真实变更验收。所有破坏性动作均
使用本地人类控制 TTY、fresh Plan、fresh Preflight 和一次性 Claim；测试自动审批
证据不参与本记录的发布结论。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| 测试主机 | `192.168.21.95` |
| environmentId | `env-mg-95node` |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| 测试制品 | `/root/upmctl-test/bin/upmctl-v0.1.0-rc7-linux-amd64` |
| CLI 版本 | `0.1.0-rc7` |
| 制品 SHA-256 | `c28d8b949ef1896f3fa761346acd2fce8933ffc38548a6296ffbbfebeadd9308` |
| 运行时审计日志 | `/var/log/upmctl/runtime.jsonl` |
| 运行时日志 SHA-256（采集时） | `7de8c3a144f07c7ea0a1ac0a5832e31d97ce0259de7736bdc47baf63a67f02ad` |
| 维护窗口（UTC） | `2026-08-06T03:14:47Z` 至 `2026-08-06T05:09:32Z` |

## 1. 人类 TTY Approval

以下 Approval 均来自 `source=human-cli`、`authMethod=interactive-tty`、
`humanPresence.method=typed-challenge`。此处只记录可审计的 ID 和策略，不记录 reason、
challenge 或任何凭据。

| 动作 | Plan | Approval |
| --- | --- | --- |
| `cluster.restart` | `plan-d278dc1b871c937973ae55361cfd727d4ecbc8b5a2ce339b61013404b5dc839a` | `approval-165ae095d3affbe7125cf16cc529e3ae466a1822e7983c89f7c2c3ba90567dbd` |
| `vm.stop k8s-5` | `plan-60390d49944bd414cd4b536e91daf8f7b099ae1d47d137ffe63e85c3fdcee736` | `approval-ff35846ceea4801426f0f6ec1d61382415a114e28a8ec8a312a38494fef916f6` |
| `vm.start k8s-5` | `plan-ff3b1d0d3ea9d50ac44d3509a3aabd48a7f1272384ec38da12897524f25fe0a4` | `approval-02eef649a5fc5b872c00a945b482e3ab87f439b78013bf3a01b5784126abbaf3` |
| `vm.restart k8s-6` | `plan-75638dc93ec19f04e7c19ee2888b27dae101b741a1bc35010b70bb0b4fb219f1` | `approval-f378ffcf47b1843ff5a70971935e46317000cd946722087cf2cf38fbfb21870c` |
| `cluster.stop` | `plan-be8d83965ff61d003d55d4d4d73920768593919285aca1faeca01a1b226c63f1` | `approval-3ca4ca1a63b1d914ad8844c9a0416040350c394509d81a738f4ffe5386e332d1` |
| `cluster.start` | `plan-0f12f08a2b0a6ba384fce9483a21f02c10711a0f006304037bc0447da151af40` | `approval-28b1ce200f38b75a3fb94b1d58e7c41944fc27681ea96ed9d41ef3c900935d23` |

## 2. G4 普通 Worker VM 生命周期

每个 Operation 都完成了 Apply-time 重验证、固定 Vagrant/virsh/Kubernetes 工作流和
新鲜后置条件。远端 `.upmctl/operations/by-id/<operation-id>/` 目录保留完整
`operation.json` 与 append-only journal。

| 动作 | Operation | 结果 | Journal |
| --- | --- | --- | --- |
| `vm.stop k8s-5` | `operation-9ed31091142790048c0d39cf5415212259db46dce3b11c284b307ccf209b4ed6` | `SUCCEEDED / TERMINAL`，`LIFECYCLE_WORKFLOW_SUCCEEDED` | `VALID`，15 entries，last step `lifecycle-stop` |
| `vm.start k8s-5` | `operation-876cba1b713733257620047f7c3d923e2df7f143e2f2c375033970f6a96d556a` | `SUCCEEDED / TERMINAL`，`VM_START_SUCCEEDED` | `VALID`，6 entries，last step `start-worker-vm` |
| `vm.restart k8s-6` | `operation-a936a477781397e77d8c0cc3a889b4d216a7abcf0f64c5df97d33471bcf6ee0c` | `SUCCEEDED / TERMINAL`，`LIFECYCLE_WORKFLOW_SUCCEEDED` | `VALID`，23 entries，last step `lifecycle-uncordon` |

后置观察确认目标 VM 的 libvirt UUID、Kubernetes Node UID/IP 仍绑定，SSH、CNI、关键
DaemonSet 和 Node 健康门禁通过。`vm.stop` 成功后保留 cordon；`vm.start` 不自动
uncordon；`vm.restart` 只有在新的 boot ID 和健康后置条件通过后才 uncordon，符合固定
工作流设计。

## 3. G5 固定拓扑 Cluster 生命周期

| 动作 | Plan | Operation | 结果 | Journal |
| --- | --- | --- | --- | --- |
| `cluster.restart` | `plan-d278dc1b871c937973ae55361cfd727d4ecbc8b5a2ce339b61013404b5dc839a` | `operation-fbceca677d0ab5d33caaffa6c8f8c8c7a11702e2f78d7eac689cd0b7696f068c` | `SUCCEEDED / TERMINAL`，`CLUSTER_WORKFLOW_SUCCEEDED` | `VALID`，59 entries，last step `cluster-14-start` |
| `cluster.stop` | `plan-be8d83965ff61d003d55d4d4d73920768593919285aca1faeca01a1b226c63f1` | `operation-560c2757cea333c3b0d23f37d6977c35d43dd6cf307dd18ac1ea904d3d453d21` | `SUCCEEDED / TERMINAL`，`CLUSTER_WORKFLOW_SUCCEEDED` | `VALID`，31 entries，last step `cluster-07-halt` |
| `cluster.start` | `plan-0f12f08a2b0a6ba384fce9483a21f02c10711a0f006304037bc0447da151af40` | `operation-d86f4a007d6d72d356d9702f56b124d0729cc2ee120ae7628a271078184a1f3a` | `SUCCEEDED / TERMINAL`，`CLUSTER_WORKFLOW_RECOVERED` | `VALID`，33 entries，last step `cluster-07-start` |

`cluster.start` 首次 Apply 在中途返回 `PARTIAL` 后，使用同一 Operation 的
`operation resume` 完成了新鲜观察和剩余步骤。终态证据明确记录：未重放任何
Vagrant 命令、未自动回滚、所有集群身份仍绑定。此前的 `PARTIAL` Operation
`operation-e7b99f3742a67124ae46a0d8a722bf54b8b2b3d4bc3ae5553f9771a170beb1bb` 和中断
记录仍保留，未被覆盖。

## 4. 最终健康与交付证据

| 工件 | 结果 | SHA-256 |
| --- | --- | --- |
| `/root/upmctl-test/reports/release-gate-20260806-rc7/verify.json` | `VerificationResult`，`VERIFIED`，`complete=true`；7 VM、7 Node Ready | `f86e7e5bd4fae5502a8f3bcbbcb12e22907593ebd2858e17723eb94aec6379c5` |
| `/root/upmctl-test/reports/release-gate-20260806-rc7/report-generate.json` | `Report`，`complete=true` | `ca1fb0423dbfe97cc33d791e1fe60164c7485868a752afa5d06c6fe718af7df8` |
| `/root/upmctl-test/reports/release-gate-20260806-rc7/summary.json` | rc7 verify/report 汇总 | `cc2885e525bfff89e1f0fd720a1c2c4fdd54ce1ef3c97d0725dc0d409487a7c5` |

最终快照：7 台 VM 均 `running`，7 个 Kubernetes Node 均 `Ready`，VM UUID、Node UID、
内部 IP 和 boot ID 可关联；CNI、关键 DaemonSet、集群内部 DNS 均通过。

## 5. 测试环境维护记录与限制

CoreDNS 曾因节点 `/etc/resolv.conf` 包含自身 Service 地址而触发 loop。测试环境执行
了一次可逆、单独审计的 CoreDNS forward 配置修复，并完成 Deployment rollout、Pod
Ready 和 Service endpoints 恢复。另保留 Cilium/containerd 运行时修复日志。它们是
测试环境维护，不是 upmctl 功能证据：

```text
/root/upmctl-test/reports/release-gate-20260806-rc7/core-dns-remediation/
/root/upmctl-test/reports/release-gate-20260806-rc7/containerd-restart-remediation.log
```

CoreDNS 维护摘要 SHA-256 为 `87183fa72367e1b9a8281fc0daa15ed4cc34900a25d40bbf859eee8d121d24a9`；
运行时修复日志 SHA-256 为 `6ae97c4202d1a97b54e020e47e89e4bd499012e2051ed77b91b3e4f2dfc7bc1c`。
测试网段对外部 DNS 的查询仍可能超时；这不影响集群内部 DNS 健康门禁，但部署手册应
把它作为该测试网段限制说明。

`k8s-3`、`k8s-4`、`k8s-5` 在最终快照中是 `Ready` 但 `SchedulingDisabled`。这是此前
`vm.stop`/`vm.start` 语义留下的、有意保留的 cordon，不是健康检查失败；需要恢复调度
时应使用支持的 `vm.restart` 工作流，不得直接运行 `kubectl uncordon` 绕过 upmctl。

## 6. 本轮结论

- G4：`VERIFIED_REAL_E2E`。
- G5：`VERIFIED_REAL_E2E`，包括 stop/start/restart 独立成功闭环和安全恢复证据。
- G6：沿用 2026-08-03 的真实 add/remove 证据，`VERIFIED_REAL_E2E`。
- G0–G3、G7、G8：既有只读/边界证据保持有效。
- 本记录不包含任何密码、token、challenge 原文或 kubeconfig 内容。

## 7. Pipeline 24 只读 CD 验收

为验证交付制品而不是源码副本，GitLab Pipeline 24 在测试主机的专用 Shell
Runner 上完成了候选制品部署和只读 CD 门禁。Pipeline 23 的失败根因已确认是
CI 镜像中的过期 `admin.conf` 和快照中包含 Vagrant 初始化警告、Kubernetes
TLS 时间戳；本次修复只规范化比较字段，并在观察命令失败时 fail-closed。

| 项目 | 结果 |
| --- | --- |
| Pipeline / commit | `24` / `1f8d8a329422d7dc4a619694a78ea91ad8d3f26d` |
| deploy Job | `182`，`success` |
| CD Job | `183`，`success` |
| 候选版本 / 平台 | `0.1.0-ci.7` / `linux/amd64` |
| 测试主机制品 | `/var/lib/upmctl/ci/releases/1f8d8a329422d7dc4a619694a78ea91ad8d3f26d/24/upmctl` |
| 候选制品 SHA-256 | `2e710da03f404c1b0f91e84a12f13a106c4b3a96162f9512e942b734bddf952b` |
| CD 报告 | GitLab Job 183 artifact `cd-real-report-24/cd-report.md` |
| Validator | exit `0`，7/7 PASS，0 FAIL，0 BLOCKED |
| 前后快照 | `.upmctl`、Vagrant、libvirt、Kubernetes 均 `UNCHANGED` |
| 观察安全门禁 | `snapshotObservationFailure=0`，禁止命令未出现 |

本轮只读上下文维护在 CI 专用镜像完成：旧文件备份于
`/var/lib/upmctl/ci/maintenance/20260806-cd-preflight`（root-only），同步了当前
已验证的 Vagrant 元数据和绑定 kubeconfig；没有修改正式工作区、VM、Node 或
Kubernetes 对象。Runner 观察到 Vagrant 2.4.9、vagrant-libvirt 0.12.2、libvirt
`qemu:///system`，并成功读取 7 个 libvirt 域和 7 个 Kubernetes Node。

Pipeline 24 的 CD 结果解除首发前唯一的 CI/CD 阻塞；正式 tag 仍须从最终干净提交
重新构建并通过正式版本的三平台 release smoke。

该记录完成候选制品的真实功能发布门禁；正式 `upmctl-v0.1.0` 仍必须经过本地全量
质量门禁、干净提交、三平台正式制品 smoke、GitLab CI/CD 成功后才可创建和推送 tag。
