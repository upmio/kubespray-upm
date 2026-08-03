# upmctl 发布前真实环境执行记录（2026-07-24）

状态：`NOT_RELEASE_READY`（已验证只读门禁和固定拓扑 `cluster.deploy`；仍有变更组
需要独立维护窗口 E2E）。本记录不把未执行案例计为 PASS。

## 运行元数据

| 字段 | 值 |
| --- | --- |
| runId | `release-gate-20260724-rc2` |
| 测试主机 | `192.168.21.95` (`mg-95node`) |
| workspace | `/root/kubespray-upm-current/vagrant_setup_scripts/kubespray-upm` |
| binary | `/root/upmctl-test/bin/upmctl-linux-amd64` |
| version | `0.1.0-dev` |
| platform | `linux/amd64` |
| binary SHA-256 | `6b76ddf7344292c2f33f6c25b562455f7a1c2116fae2df713d8be5d88efd7769` |
| topology | `k8s-1` control-plane/etcd，`k8s-2` service worker，`k8s-3..k8s-5` ordinary workers |
| current Managed State | `ACTIVE`，5 machine bindings；`state.json` SHA-256 `6a8c21ac933d69623c55c4319ee8828ae59a3727a1a58017b7342a3396b3b27c` |
| 执行方式 | 只读串联由自动化运行；cluster.deploy 的 Approval 由管理员真实控制 TTY 完成 |

## 功能组结果

| 组 | 当前结果 | 证据和说明 |
| --- | --- | --- |
| G0 CLI/输出/日志 | `PASS` | 本地 test/contract 与远端整体只读串联通过；requestId、exitCode、Error envelope 可追溯 |
| G1 Context/config/adopt | `PASS`（只读） | Managed workspace 的 context/config/status 通过；本记录不重复执行 adopt |
| G2 VM/Node 观测 | `PASS` | 5/5 VM running/consistent/SSH reachable；5/5 Node Ready，UUID/UID/IP 可关联 |
| G3 Plan/Preflight/Approval/Operation | `PASS`（边界与 deploy 链路） | Plan/拒绝边界和 cluster.deploy 的真实 Claim/Operation journal 通过；未把历史过期工件当作当前 Approval |
| G4 VM lifecycle | `PENDING_AUTHORIZED_E2E` | 普通 Worker start/stop/restart 的真实 Apply 尚未在本次维护窗口执行 |
| G5 cluster lifecycle | `PARTIAL` | `cluster.deploy` 已真实通过；destroy/start/stop/restart 尚未分别完成真实 E2E |
| G6 node scale | `PENDING_AUTHORIZED_E2E` | node add/remove 需要可恢复拓扑和独立维护窗口，尚未执行 |
| G7 verify/report/delivery | `PASS` | verify `VERIFIED`；report `complete`；CNI、DNS、关键 DaemonSet、Nodes 均健康 |
| G8 fail-closed | `PASS` | 直接 VM mutation、Addon 和非法透传边界稳定拒绝，快照无变化 |

## A. 当前环境只读串联

执行器：

```text
/root/upmctl-test/overall-readonly-integration.sh
```

报告目录：

```text
/root/upmctl-test/reports/release-gate-readonly-20260724T153042Z
```

结果：`25 PASS / 0 FAIL`。

| 证据 | SHA-256 |
| --- | --- |
| `integration-report.md` | `23a627bd1b6caeb92c4684bd45f7ad8298333120ff71bb02c136e3b7d3b553a1` |
| `command-results.tsv` | `c2c2bb657eb9d28ea22b6287785ef38afb55941e6876a7e7031fe9b296dd52b9` |
| `runtime.jsonl` | `2d4d0afc68de805a854cd43b9dd2a91b63f6ac3dae41bf13474b6aeb5d23ae98` |
| `snapshot-comparison.tsv` | `3c9fecaec598ef6eeb5299c13cc8af25d9739badbf2b18aa8b66a84cd81e31c0` |
| `evidence-sha256.txt` | `8255eac09485c4620f411c1baace5556b2ba0f406b8e11977a3b91bf5c725165` |

快照结果：

```text
control     UNCHANGED
vagrant     UNCHANGED
libvirt     UNCHANGED
kubernetes  UNCHANGED
```

覆盖 version、capabilities、context/config、status、VM/Node 观察、control-plane
lifecycle BLOCKED/NOOP Plan、cluster deploy BLOCKED Plan、node tail 规则、verify、
report、非法 Operation、直接 VM 命令和 Addon 关闭边界。

另外执行 host-safe 全覆盖：

```text
/root/upmctl-test/reports/release-gate-host-safe-20260724T153820Z
```

结果：`60 PASS / 0 FAIL / 0 BLOCKED`（`results.tsv` 共 60 个案例），`.upmctl`、
Vagrant、libvirt 和 Kubernetes 四类 before/after 快照全部 identical。证据摘要：

| 证据 | SHA-256 |
| --- | --- |
| `results.tsv` | `6dca7174a63af3614e1a7a18069807308c1885e26bd7c8456e1a9a2ce2d808b7` |
| `runtime.jsonl` | `fa206355dba7f91af2b2ab71ce2c6dcb2e70717fffb0b3498a4140177d5492d0` |
| `before/after-control-state.sha256` | `6cc67868c87cb4cd38019ecbcc6c9c0f1a9dc0f063ac30977a99d99b8d810cfa` |
| `before/after-vagrant.txt` | `7b04cf51ffecbd9a5ae92b9545e338991aa96270b80b739171e53f173aa336dc` |
| `before/after-libvirt.txt` | `ff7298e1254781b477fd787040721af81217e85ff433a6a64727b68726f02151` |
| `before/after-kubernetes.txt` | `ecd08832640ed5f0de2d4e814c802efac6a3cd186e108d7239050a4d83190168` |

## B. cluster.deploy 真实变更闭环

该链路在本记录窗口前刚完成，作为 G5-001 的真实证据：

| 项目 | 值 |
| --- | --- |
| Plan | `plan-2baa19b327b19a92cacb63a8f1a4d987840ee372f4dd5a981b8e5d740511890e` |
| Approval | `approval-ab70429a4ea0c6f89e42f55556fedd0ae58caae6044abded073d28a165402f36` |
| Operation | `operation-3c5e6d511fac87ff8614342407d9cbd9dee9e583093eaca296ca415262e909fa` |
| Apply request | `rc2-fixed-deploy-apply-004` |
| Operation digest | `sha256:5e69931d2508432d1d2593063ef5b722f2fff61679ed79585823c1794d305ff8` |
| Journal | `VALID`，7 entries，head `sha256:d5c82de488e5f8cebe9506752701b832d2fba79fae96643d70b7e870e2dd68cb` |
| Terminal | `SUCCEEDED / ENVIRONMENT_WORKFLOW_SUCCEEDED` |
| 结果 | 5 台 VM、5 个 Node，Managed State `ACTIVE` |

Apply 之后的 CLI 验证均退出码 0：

```text
status          HEALTHY，5/5 Vagrant、libvirt、Kubernetes，findings=[]
vm list         5/5 RUNNING_HEALTHY、consistent、SSH reachable
node list       5/5 managed、Ready
verify          VERIFIED，CNI/DNS/criticalDaemonSets/nodes 全部 healthy
report generate complete，当前状态报告生成成功
```

直接 Kubernetes 观察：5 个节点均 `Ready`；Cilium DaemonSet `5/5`、Cilium Envoy
`5/5`，CoreDNS、metrics-server、cert-manager 均 Running。

## C. 尚未满足发布的案例

以下案例仍必须保持 `PENDING_AUTHORIZED_E2E`，不能用 A/B 的证据替代：

- G4-001 至 G4-003：普通 Worker `vm.start/stop/restart` 的真实 Apply、Operation、
  boot ID、cordon/drain 和恢复证据；
- G5-002：`cluster.destroy` 的真实 Apply 和 DESTROYED 状态证据；
- G5-003：`cluster.start/stop/restart` 的固定顺序、domain 状态和全集群 verify；
- G6-001/G6-002：尾部 Worker add/remove 的 Kubespray、拓扑和 Node 证据。

这些操作会改变测试环境，必须由管理员确认独立维护窗口后再执行。不得直接调用
Vagrant、virsh 或 kubectl 伪造 `upmctl` 的业务 E2E 结果。

## D. 本地质量和交付目录门禁

本次文档和代码修正后重新执行：

```text
go test -count=1 ./...                         PASS
go test -race -count=1 ./...                   PASS
go vet ./...                                   PASS
make test-contract                              PASS
make test-cli-audit                             54 PASS / 0 FAIL
make test-cd-scripts test-delivery-validation   PASS
make test-release-gate-docs                     9 groups / 36 cases valid
make release DIST_DIR=/tmp/upmctl-release-gate-* PASS
```

Release smoke 已确认四个 canonical release-gate 文件被打包到
`docs/upmctl/release-gate/`，并通过 manifest、checksum、安装和 archive path 检查。
`evaluate-release-gate.sh --require-complete` 按预期返回退出码 `3`，因为 G4、G5、
G6 仍没有完整的真实变更证据；这证明发布门禁不会把部分验证误判为可发布。

## 发布结论

本次可签发的范围是：G0、G1 只读、G2、G3 安全边界、G5-001、G7、G8。整体版本仍
不能标记为“所有变更功能已真实验收”，直到 C 节案例逐组有对应的 Plan → TTY
Approval → fresh Preflight → Apply → Operation → verify/report 证据。
